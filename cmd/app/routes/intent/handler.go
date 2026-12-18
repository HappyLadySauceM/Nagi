// Package intent exposes the recorded intent decisions and their reasons.
// Package intent 提供已记录的意图决策及其原因。
package intent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	"github.com/HappyLadySauceM/Nagi/cmd/app/types/common"
	v1 "github.com/HappyLadySauceM/Nagi/cmd/app/types/v1"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	mediacontracts "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	"go.opentelemetry.io/otel/trace"
)

// maxDecisionPageSize bounds one page of decisions.
// maxDecisionPageSize 限定单页返回的决策数量。
const maxDecisionPageSize = 100

// Handler serves the decision log endpoints.
// Handler 提供决策记录接口。
type Handler struct {
	svcCtx      *svc.ServiceContext
	liveSlots   chan struct{}
	shadowSlots chan struct{}
}

// NewHandler builds the intent handler.
// NewHandler 构建意图处理器。
func NewHandler(svcCtx *svc.ServiceContext) *Handler {
	return &Handler{svcCtx: svcCtx, liveSlots: make(chan struct{}, 12), shadowSlots: make(chan struct{}, 2)}
}

// Register wires routes using Go 1.22 method+path patterns.
// Register 以 Go 1.22 的方法+路径模式注册路由。
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/intent/inbound", h.Inbound)
	mux.HandleFunc("GET /api/v1/intent/inbound/{message_id}", h.Inbound)
	mux.HandleFunc("GET /api/v1/intent/inbound/{message_id}/attachments/{attachment_id}", h.DownloadAttachment)
	mux.HandleFunc("POST /api/v1/intent/inbound/{message_id}/attachments/backfill", h.BackfillAttachments)
	mux.HandleFunc("GET /api/v1/intent/shadow/next", h.nextShadow)
	mux.HandleFunc("GET /api/v1/intent/overview", h.Overview)
	mux.HandleFunc("GET /api/v1/intent/flow", h.Flow)
	mux.HandleFunc("GET /api/v1/live/snapshot", h.liveSnapshot)
	mux.HandleFunc("GET /api/v1/live/stream", h.liveStream)
	mux.HandleFunc("GET /api/v1/conversations/{id}/drafts/stream", h.draftStream)
	mux.HandleFunc("GET /api/v1/intent/decisions", h.List)
	mux.HandleFunc("GET /api/v1/intent/decisions/{id}", h.Get)
	mux.HandleFunc("POST /api/v1/intent/decisions/{id}/recalculate", h.Recalculate)
	mux.HandleFunc("POST /api/v1/intent/decisions/{id}/replay-model", h.ReplayModel)
	mux.HandleFunc("POST /api/v1/intent/decisions/{id}/replay-model/estimate", h.EstimateReplayModel)
	mux.HandleFunc("POST /api/v1/intent/decisions/{id}/replay-evaluations", h.CreateReplayEvaluation)
	mux.HandleFunc("GET /api/v1/intent/replay-evaluations", h.ListReplayEvaluations)
	mux.HandleFunc("GET /api/v1/intent/replay-evaluations/{id}", h.GetReplayEvaluation)
	mux.HandleFunc("GET /api/v1/intent/replay-evaluations/{id}/comparison", h.CompareReplayEvaluation)
	h.RegisterPrompts(mux)
}

// List returns the newest decisions of one account.
// List 返回某账号最新的决策记录。
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	botID, err := strconv.ParseInt(r.URL.Query().Get("bot_id"), 10, 64)
	if err != nil || botID <= 0 {
		common.WriteFailure(w, http.StatusBadRequest, "bot_id 必填且必须为正整数")
		return
	}
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 || parsed > maxDecisionPageSize {
			common.WriteFailure(w, http.StatusBadRequest, "limit 必须在 1 到 100 之间")
			return
		}
		limit = parsed
	}
	var beforeID int64
	if raw := r.URL.Query().Get("before_id"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			common.WriteFailure(w, http.StatusBadRequest, "before_id 必须为非负整数")
			return
		}
		beforeID = parsed
	}
	stamp, allowed := h.auditAccountStamp(r.Context(), botID)
	if !allowed {
		common.WriteFailure(w, http.StatusNotFound, "decision history unavailable")
		return
	}
	records, err := h.svcCtx.Decisions.List(r.Context(), intentcontracts.DecisionQuery{
		AuditVisibleOnly: stamp != "",
		BotID:            botID,
		ConversationID:   r.URL.Query().Get("conversation_id"),
		Limit:            limit,
		BeforeID:         beforeID,
		ReasonCode:       r.URL.Query().Get("reason_code"),
	})
	if err != nil {
		common.WriteFailure(w, http.StatusInternalServerError, "读取决策记录失败")
		return
	}
	if !h.auditStampCurrent(r.Context(), botID, stamp) {
		common.WriteFailure(w, http.StatusConflict, "decision history changed")
		return
	}
	items := make([]v1.DecisionInfo, 0, len(records))
	for _, record := range records {
		items = append(items, toInfo(record))
	}
	common.WriteSuccess(w, map[string]any{"Items": items, "Limit": limit})
}

// Get returns one decision with its explainable steps.
// Get 返回一条决策及其可解释步骤。
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		common.WriteFailure(w, http.StatusBadRequest, "决策 id 无效")
		return
	}
	record, err := h.svcCtx.Decisions.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, intentinfra.ErrDecisionNotFound) {
			common.WriteFailure(w, http.StatusNotFound, "决策记录不存在")
			return
		}
		common.WriteFailure(w, http.StatusInternalServerError, "读取决策详情失败")
		return
	}
	stamp, allowed := h.auditAccountStamp(r.Context(), record.BotID)
	visible, history := h.auditRecordAccess(r.Context(), record.BotID, record.ConversationID)
	if !allowed || !visible {
		common.WriteFailure(w, http.StatusNotFound, "决策记录不存在")
		return
	}
	if stamp != "" {
		record = projectDecisionSteps(record)
	}
	var participation *v1.GroupParticipationDetail
	if history {
		participation = h.attachSnapshotDetails(r.Context(), record)
		if record.FlowVersion == intentdomain.FlowVersion {
			for i := range record.Steps {
				dialogueStepRefs(record.Steps[i].Detail)
			}
		}
	} else {
		for i := range record.Steps {
			step := &record.Steps[i]
			if record.FlowVersion == intentdomain.FlowVersion {
				switch step.NodeID {
				case intentdomain.NodeDecision:
					detail := map[string]any{"Decision": record.Decision, "ReasonCode": record.ReasonCode}
					for _, key := range []string{"SemanticRequests", "SemanticUnknown", "SemanticLimit", "ImageRequests", "ImageUnknown"} {
						if value, ok := step.Detail[key]; ok {
							detail[key] = value
						}
					}
					step.Detail = detail
				case intentdomain.NodeContext:
					step.Detail = map[string]any{"ConversationKind": step.Detail["ConversationKind"], "HistoryAllowed": false}
				default:
					step.Detail = nil
				}
				step.Evidence = nil
				continue
			}
			if step.Phase != intentdomain.StepFinal {
				if step.Phase == intentdomain.StepRules && step.Detail["RuleEvents"] != nil {
					step.Detail = map[string]any{"RuleEvents": step.Detail["RuleEvents"]}
				} else {
					step.Detail = nil
				}
				step.Evidence, step.Summary = nil, ""
			}
		}
	}
	delivery, firstReceiptAt := h.deliveryFor(r.Context(), record.BotID, record.JobID)
	if !history {
		for i := range delivery.Items {
			delivery.Items[i].Text = ""
		}
	}
	detail := v1.DecisionDetail{
		DecisionInfo: toInfo(record), Scores: record.Scores, Run: intentapp.BuildRunFromRecord(record, delivery),
		GroupParticipation: participation,
	}
	if reader, ok := h.svcCtx.Decisions.(intentcontracts.InteractionChangeReader); history && ok {
		changes, err := reader.InteractionChanges(r.Context(), record.ID)
		if err != nil {
			common.WriteFailure(w, http.StatusInternalServerError, "读取交互变化失败")
			return
		}
		detail.InteractionChanges = changes
	}
	if h.svcCtx.Conversation != nil {
		ingress, err := h.svcCtx.Conversation.JobIngress(r.Context(), record.BotID, record.JobID)
		if err != nil {
			common.WriteFailure(w, http.StatusInternalServerError, "读取入站消息失败")
			return
		}
		if ingress != nil && history && h.auditSourceAllowed(r.Context(), record.BotID, record.ConversationID, ingress.Message.ID) {
			if ingress.AwaitingJobID > 0 {
				related, err := h.svcCtx.Conversation.JobIngress(r.Context(), record.BotID, ingress.AwaitingJobID)
				if err == nil && related != nil && related.Kind == ingress.Kind && related.TargetID == ingress.TargetID && h.auditSourceAllowed(r.Context(), record.BotID, record.ConversationID, related.Message.ID) {
					detail.AwaitingJobID = ingress.AwaitingJobID
				}
			}
			if ingress.ReceivedAt != nil && firstReceiptAt != nil && !firstReceiptAt.Before(*ingress.ReceivedAt) {
				elapsed := firstReceiptAt.Sub(*ingress.ReceivedAt).Milliseconds()
				detail.FirstQQReceiptMS = &elapsed
			}
			msg := ingress.Message
			var groupID int64
			if ingress.Kind == "group" {
				groupID = ingress.TargetID
			}
			text := msg.Text
			var segmentTypes []string
			if len(msg.Segments) > 0 {
				text = ob.PlainText(msg.Segments)
				for _, segment := range msg.Segments {
					if segment.Type != ob.SegText {
						segmentTypes = append(segmentTypes, string(segment.Type))
					}
				}
			}
			detail.Ingress = &v1.MessageIngress{
				MessageID: msg.ID, PlatformMessageID: msg.PlatformMessageID,
				SenderID: msg.SenderID, Text: h.mentionText(r.Context(), record.BotID, groupID, text, msg.Segments), SegmentTypes: segmentTypes,
				ReceivedAt: msg.CreatedAt, JobStatus: ingress.Status, JobError: ingress.ErrorCode,
			}
			if err := h.attachInboundMedia(r.Context(), detail.Ingress, record.BotID, record.ConversationID, []int64{record.ID}); err != nil {
				common.WriteFailure(w, http.StatusInternalServerError, "read inbound media failed")
				return
			}
			if archive := h.svcCtx.InboundArchive; archive != nil {
				attachments, err := archive.List(r.Context(), record.BotID, msg.ID)
				if err != nil && !errors.Is(err, mediacontracts.ErrAttachmentNotFound) {
					common.WriteFailure(w, http.StatusInternalServerError, "read attachments failed")
					return
				}
				detail.Ingress.Attachments = attachments
			}
			traceContext := observability.TraceContext{TraceParent: ingress.TraceParent}
			if traceContext.Valid() {
				detail.Ingress.TraceID = trace.SpanContextFromContext(traceContext.Restore(r.Context())).TraceID().String()
			}
		}
	}
	for _, step := range record.Steps {
		detail.Steps = append(detail.Steps, v1.StepInfo{
			Index: step.Index, Phase: step.Phase, ReasonCode: step.ReasonCode, Detail: step.Detail, CreatedAt: step.CreatedAt,
		})
	}
	if !h.auditStampCurrent(r.Context(), record.BotID, stamp) {
		common.WriteFailure(w, http.StatusNotFound, "决策记录不存在")
		return
	}
	common.WriteSuccess(w, detail)
}

// projectDecisionSteps removes source-linked fields before retained sources are attached.
// projectDecisionSteps 先移除来源关联字段，再补入仍留存且获准读取的证据。
func projectDecisionSteps(record intentcontracts.DecisionRecord) intentcontracts.DecisionRecord {
	for index := range record.Steps {
		step := &record.Steps[index]
		delete(step.Detail, "Messages")
		delete(step.Detail, "AwaitedRequestMessageID")
		delete(step.Detail, "TopicCandidates")
		delete(step.Detail, "Topic")
		delete(step.Detail, "CallAddressing")
		if step.Phase == intentdomain.StepContext {
			step.Evidence, step.Summary = nil, ""
		}
	}
	return record
}

// snapshotSource loads the immutable decision input when the reader supports it.
// snapshotSource 在读取器支持时加载不可变的决策输入。
type snapshotSource interface {
	Snapshot(context.Context, int64) (intentdomain.DecisionSnapshot, error)
}

// attachSnapshotDetails projects retained history and participation evidence from the saved decision.
// attachSnapshotDetails 从已保存决策中投影仍留存且获准读取的历史和参与证据。
func (h *Handler) attachSnapshotDetails(ctx context.Context, record intentcontracts.DecisionRecord) *v1.GroupParticipationDetail {
	source, ok := h.svcCtx.Decisions.(snapshotSource)
	if !ok {
		return nil
	}
	snapshot, err := source.Snapshot(ctx, record.ID)
	if err != nil {
		return nil
	}
	var groupID int64
	if snapshot.Input.Task.Kind == "group" {
		groupID = snapshot.Input.Task.TargetID
	}
	sourceAllowed := func(row int64) bool {
		return h.auditSourceAllowed(ctx, record.BotID, record.ConversationID, row)
	}
	filter := func(messages []map[string]any) []map[string]any {
		var allowed []map[string]any
		if record.FlowVersion == intentdomain.FlowVersion {
			for _, row := range messages {
				if id, ok := row["sourceRowID"].(int64); ok && id > 0 && sourceAllowed(id) {
					allowed = append(allowed, row)
				}
			}
		} else {
			allowed = h.allowedHistorySources(ctx, record, messages)
		}
		for _, row := range allowed {
			segments, _ := row["mentionSegments"].([]ob.Segment)
			text, _ := row["Text"].(string)
			row["Text"] = h.mentionText(ctx, record.BotID, groupID, text, segments)
			delete(row, "mentionSegments")
			if record.FlowVersion != intentdomain.FlowVersion {
				delete(row, "sourceRowID")
			}
		}
		return allowed
	}
	messages := filter(snapshotContextMessages(snapshot.Input))
	if record.FlowVersion == intentdomain.FlowVersion {
		attachDialogueEvidence(record, snapshot.Input, messages, sourceAllowed)
		if groupID > 0 && sourceAllowed(snapshot.Input.Task.Message.RowID) {
			h.attachSubjectLabels(ctx, record, snapshot, sourceAllowed)
		}
		return nil
	}
	for i := range record.Steps {
		step := &record.Steps[i]
		if snapshot.Input.GroupParticipation && step.Status != intentdomain.NodeStatusSkipped &&
			(step.NodeID == intentdomain.NodeClassify || step.Phase == intentdomain.StepClassify) {
			step.Summary = snapshot.Classification.SceneSummary()
			step.Detail = intentapp.GroupClassificationDetail(snapshot.Classification, step.Detail)
		}
		if step.NodeID != intentdomain.NodeContext && step.Phase != intentdomain.StepContext {
			continue
		}
		if step.Detail == nil {
			step.Detail = map[string]any{}
		}
		step.Detail["Messages"] = messages
	}
	participation := groupParticipationDetail(snapshot, filter)
	if participation != nil && snapshot.Classification.GroupParticipation != nil &&
		snapshot.Classification.GroupParticipation.DialogueVersion == intentdomain.DialogueVersion {
		participation.ReplyPlan = intentcontracts.ProjectReplyPlan(intentdomain.PlanReply(intentdomain.Decision(record.Decision), snapshot.Classification.GroupParticipation))
	}
	if participation != nil && participation.MatchedName != "" && !slices.ContainsFunc(messages, func(message map[string]any) bool {
		return message["Current"] == true
	}) {
		participation.MatchedName, participation.NamePosition = "", ""
	}
	return participation
}

// Limit the directory lookup to the sender, actual mentions and retained subject evidence.
// 只查询当前发言人、实际提及和仍可查看的主体证据，避免暴露整个上下文的成员映射。
func (h *Handler) attachSubjectLabels(ctx context.Context, record intentcontracts.DecisionRecord, snapshot intentdomain.DecisionSnapshot, allowed func(int64) bool) {
	task := snapshot.Input.Task
	sender := task.Message.SenderID
	ids := ob.MentionIDs(task.Segments, task.Message.Segments)
	users := map[string]int64{}
	if sender > 0 {
		users["speaker"] = sender
		ids = append(ids, sender)
	}
	if freeze := snapshot.Input.GroupParticipationFreeze; freeze != nil {
		for alias, id := range freeze.SubjectUsers {
			if strings.HasPrefix(alias, "member_") && slices.Contains(ids, id) {
				users[alias] = id
			}
		}
	}
	if result := snapshot.Classification.GroupParticipation; result != nil {
		for _, subject := range result.MemorySubjects {
			if subject.UserID <= 0 || subject.Alias == "" || users[subject.Alias] != 0 || !allowed(subject.EvidenceRowID) || (subject.EvidenceTriggerRowID != subject.EvidenceRowID && !allowed(subject.EvidenceTriggerRowID)) {
				continue
			}
			users[subject.Alias] = subject.UserID
			ids = append(ids, subject.UserID)
		}
	}
	var names map[int64]string
	if h.svcCtx.Directory != nil && len(ids) > 0 {
		names, _ = h.svcCtx.Directory.GroupMemberNames(ctx, record.BotID, task.TargetID, ids)
	}
	labels := make(map[string]string, len(users))
	for alias, id := range users {
		label := strconv.FormatInt(id, 10)
		if name := strings.TrimSpace(names[id]); name != "" && name != label {
			label = name + "（" + label + "）"
		}
		labels[alias] = label
	}
	for _, step := range record.Steps {
		if step.NodeID == intentdomain.NodeDecision && step.Detail != nil && len(labels) > 0 {
			step.Detail["SubjectLabels"] = labels
		}
	}
}

// attachDialogueEvidence resolves request-local aliases against the retained source policy.
// attachDialogueEvidence 按留存来源策略解析仅本次请求有效的证据别名。
func attachDialogueEvidence(record intentcontracts.DecisionRecord, in intentdomain.SnapshotInput, messages []map[string]any, sourceAllowed func(int64) bool) {
	visible := make(map[int64]string, len(messages))
	for _, message := range messages {
		row, _ := message["sourceRowID"].(int64)
		text, _ := message["Text"].(string)
		visible[row] = boundContextText(text)
		delete(message, "sourceRowID")
		if in.Task.Kind == "private" {
			delete(message, "SenderID")
			delete(message, "MessageID")
		}
	}
	type evidenceSource struct {
		row  int64
		text string
	}
	aliases := map[string]evidenceSource{}
	checked := map[int64]bool{}
	if in.Policy.AllowHistoryRead {
		for i, message := range dialogueEvidenceMessages(in.GroupParticipationFreeze) {
			row := in.GroupParticipationFreeze.Messages[i].RowID
			text := message.Text
			if retained, ok := visible[row]; ok {
				text = retained
				checked[row] = true
			}
			aliases[message.ID] = evidenceSource{row: row, text: boundContextText(text)}
		}
	}
	for i := range record.Steps {
		step := &record.Steps[i]
		if step.NodeID == intentdomain.NodeContext && step.Detail != nil {
			step.Detail["Messages"] = messages
		}
		refs := dialogueStepRefs(step.Detail)
		seen := make(map[string]bool, len(refs))
		for _, ref := range refs {
			source, exists := aliases[ref]
			if !exists || seen[ref] {
				continue
			}
			seen[ref] = true
			allowed, checkedAlready := checked[source.row]
			if !checkedAlready {
				allowed = sourceAllowed(source.row)
				checked[source.row] = allowed
			}
			if allowed {
				step.Evidence = append(step.Evidence, intentcontracts.EvidenceItem{Kind: ref, Text: source.text})
			}
		}
	}
}

// dialogueEvidenceMessages reads legacy message bindings for display without restoring a replayable window.
// dialogueEvidenceMessages 仅读取旧版消息绑定供展示，不恢复可回放的窗口。
func dialogueEvidenceMessages(freeze *intentdomain.GroupParticipationFreeze) []intentapp.RelationShadowMessage {
	if freeze == nil || freeze.Version != 4 {
		window, ok := intentapp.RestoreParticipationWindow(freeze)
		if !ok {
			return nil
		}
		return window.Messages
	}
	var window intentapp.RelationShadowInput
	if json.Unmarshal(freeze.Window, &window) != nil || len(window.Messages) != len(freeze.Messages) {
		return nil
	}
	aliases := make(map[string]bool, len(freeze.Messages))
	rows := make(map[int64]bool, len(freeze.Messages))
	for i, source := range freeze.Messages {
		if source.Alias == "" || source.Alias != window.Messages[i].ID || aliases[source.Alias] ||
			source.RowID <= 0 || rows[source.RowID] || source.SenderID <= 0 {
			return nil
		}
		aliases[source.Alias], rows[source.RowID] = true, true
	}
	if !aliases[window.TriggerID] {
		return nil
	}
	return window.Messages
}

func dialogueStepRefs(detail map[string]any) []string {
	var refs []string
	for _, field := range []string{"TurnRefs", "EvidenceRefs", "ObligationRefs"} {
		refs = append(refs, dialogueRefs(detail[field])...)
		delete(detail, field)
	}
	if judgment, ok := detail["Judgment"].(map[string]any); ok {
		refs = append(refs, dialogueRefs(judgment["refs"])...)
		delete(judgment, "refs")
		if evidence, ok := judgment["task_effect_evidence"].(string); ok && evidence != "" && evidence != "none" && !slices.Contains(refs, evidence) {
			refs = append(refs, evidence)
		}
		delete(judgment, "task_effect_evidence")
	}
	return refs
}

func dialogueRefs(value any) []string {
	switch refs := value.(type) {
	case []string:
		return refs
	case []any:
		out := make([]string, 0, len(refs))
		for _, entry := range refs {
			if ref, ok := entry.(string); ok {
				out = append(out, ref)
			}
		}
		return out
	}
	return nil
}

func groupParticipationDetail(snapshot intentdomain.DecisionSnapshot, filter func([]map[string]any) []map[string]any) *v1.GroupParticipationDetail {
	result := snapshot.Classification.GroupParticipation
	if !snapshot.Input.GroupParticipation && (result == nil || result.ShadowDecision == "") {
		return nil
	}
	if result == nil {
		return &v1.GroupParticipationDetail{Status: "unavailable"}
	}
	out := &v1.GroupParticipationDetail{
		DialogueAction:     intentcontracts.ProjectDialogueAction(result),
		ExpiredCandidateID: result.ExpiredCandidateID,
		Addressee:          result.Addressee,
		ModelAddressee:     result.ModelAddressee,
		MatchedName:        result.MatchedName,
		NamePosition:       result.NamePosition,
		AddressReason:      result.AddressReason,
		BotName:            participationBotName(snapshot.Input),
		ResponseNeed:       result.ResponseNeed,
		SemanticRelation:   result.SemanticRelation,
		ReplyPath:          string(result.ReplyPath),
		Control:            string(result.SemanticControl),

		Status: result.Status, Relation: result.Relation,
		ShadowDecision: result.ShadowDecision, ShadowReason: result.ShadowReason,
	}
	if result.CandidateBound {
		out.CandidateID = result.CandidateID
	}
	if len(result.Refs) == 0 || len(result.Refs) != len(result.EvidenceMessageIDs) {
		return out
	}
	trigger := snapshot.Input.Task.Message
	if len(trigger.Segments) == 0 {
		trigger.Segments = snapshot.Input.Task.Segments
	}
	messages := map[int64]intentdomain.Message{trigger.MessageID: trigger}
	duplicate := map[int64]bool{}
	history := slices.Concat(snapshot.Input.Recent, snapshot.Input.GroupParticipationEvidence)
	for _, message := range history {
		if prior, exists := messages[message.MessageID]; exists && prior.RowID != message.RowID {
			duplicate[message.MessageID] = true
		} else if !exists {
			messages[message.MessageID] = message
		}
	}
	evidence := make([]map[string]any, 0, len(result.Refs))
	for i, id := range result.EvidenceMessageIDs {
		if id != 0 && !duplicate[id] {
			message := messages[id]
			message.MessageID = id
			row := contextMessageView(message, false)
			row["Ref"] = result.Refs[i]
			evidence = append(evidence, row)
		}
	}
	for _, item := range filter(evidence) {
		out.Evidence = append(out.Evidence, v1.GroupParticipationEvidence{Ref: item["Ref"].(string), Text: boundContextText(item["Text"].(string))})
	}
	return out
}

// participationBotName is the name frozen with this decision: the group card,
// the configured call name, the QQ nickname, then the role name.
// participationBotName 是随这条决策冻结的机器人名称：群名片、配置的呼叫名、
// QQ 昵称，然后是角色名。
func participationBotName(in intentdomain.SnapshotInput) string {
	var group, call, nick string
	if id := in.CallIdentity; id != nil && id.BotID == in.Task.BotID {
		if in.Task.Kind == "group" {
			group = strings.TrimSpace(id.GroupNickname)
		}
		call = strings.TrimSpace(id.CallName)
		nick = strings.TrimSpace(id.QQNickname)
	}
	for _, name := range []string{group, call, nick, strings.TrimSpace(in.BotName)} {
		if name != "" {
			return name
		}
	}
	return ""
}

// snapshotContextMessages returns the authorized history and marks the message
// under decision. Text is bounded so one long message cannot dominate the detail.
// snapshotContextMessages 返回已授权历史，并标出正在判定的那一条。
// 正文有长度上限，避免单条超长消息占满详情。
func snapshotContextMessages(in intentdomain.SnapshotInput) []map[string]any {
	trigger := in.Task.Message
	if len(trigger.Segments) == 0 {
		trigger.Segments = in.Task.Segments
	}
	currentID := trigger.MessageID
	out := make([]map[string]any, 0, len(in.Recent)+1)
	seenCurrent := false
	for _, message := range in.Recent {
		current := currentID != 0 && message.MessageID == currentID
		if current {
			seenCurrent = true
			if len(message.MentionSegments) == 0 && len(message.Segments) == 0 {
				message.Segments = trigger.Segments
			}
		}
		out = append(out, contextMessageView(message, current))
	}
	if !seenCurrent {
		out = append(out, contextMessageView(trigger, true))
	}
	return out
}

func contextMessageView(message intentdomain.Message, current bool) map[string]any {
	segments := message.MentionSegments
	if len(segments) == 0 {
		segments = message.Segments
	}
	return map[string]any{
		"mentionSegments": segments,
		"sourceRowID":     message.RowID,
		"MessageID":       message.MessageID,
		"SenderID":        message.SenderID,
		"IsBot":           message.IsBot,
		"Text":            message.Text,
		"Current":         current,
	}
}

func boundContextText(text string) string {
	const limit = 800
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-1]) + "…"
}

func toInfo(record intentcontracts.DecisionRecord) v1.DecisionInfo {
	return v1.DecisionInfo{
		ID:             record.ID,
		JobID:          record.JobID,
		BotID:          record.BotID,
		ConversationID: record.ConversationID,
		Decision:       record.Decision,
		ReasonCode:     record.ReasonCode,
		Provider:       record.Provider,
		Model:          record.Model,
		RulesetVersion: record.RulesetVersion,
		RunID:          record.RunID,
		FlowVersion:    record.FlowVersion,
		SnapshotStatus: record.SnapshotStatus,
		MissingFields:  record.MissingFields,
		LatencyMS:      record.LatencyMS,
		CreatedAt:      record.CreatedAt,
	}
}

// Flow returns the fixed read-only execution flow definition.
// Flow 返回固定的只读执行流程定义。
func (h *Handler) Flow(w http.ResponseWriter, r *http.Request) {
	common.WriteSuccess(w, intentdomain.FixedFlow())
}

// deliveryFor reads the outbound outcome and earliest confirmed receipt when all receipt times are known.
// deliveryFor 读取出站结果，并在所有确认回执的时间均已知时返回最早的回执时间。
func (h *Handler) deliveryFor(ctx context.Context, botID, jobID int64) (intentcontracts.Delivery, *time.Time) {
	out := intentcontracts.Delivery{Items: []intentcontracts.DeliveryItem{}}
	rows, summary, err := h.svcCtx.DecisionDelivery(ctx, botID, jobID)
	if err != nil {
		out.Outcome = "query_failed"
		if errors.Is(err, svc.ErrDecisionDeliveryJob) {
			out.Outcome = "restricted"
		}
		return out, nil
	}
	out.Outcome, out.Reason, out.Denied = summary.Outcome, summary.Reason, summary.Denied
	var firstReceiptAt *time.Time
	receiptTimesKnown := summary.Outcome != "restricted"
	for _, row := range rows {
		if row.Status == outbounddomain.StatusSent {
			if row.PlatformMessageID == 0 || row.PlatformReceiptAt == nil {
				receiptTimesKnown = false
			} else if firstReceiptAt == nil || row.PlatformReceiptAt.Before(*firstReceiptAt) {
				firstReceiptAt = row.PlatformReceiptAt
			}
		}
		out.Items = append(out.Items, intentcontracts.DeliveryItem{
			ID: row.ID, Sequence: row.Sequence, Status: string(row.Status), Text: row.Text,
			PlatformMessageID: row.PlatformMessageID, ErrorCode: row.ErrorCode,
		})
	}
	if !receiptTimesKnown {
		firstReceiptAt = nil
	}
	return out, firstReceiptAt
}

// Recalculate re-runs policy and rules from a stored snapshot without model calls.
// Recalculate 使用已保存快照重跑策略与规则，不调用模型。
func (h *Handler) Recalculate(w http.ResponseWriter, r *http.Request) {
	h.replay(w, r, false)
}

// ReplayModel calls the current semantic model with a stored input snapshot.
// ReplayModel 使用已保存输入快照调用当前语义模型。
func (h *Handler) ReplayModel(w http.ResponseWriter, r *http.Request) {
	h.replay(w, r, true)
}

func (h *Handler) replay(w http.ResponseWriter, r *http.Request, model bool) {
	w.Header().Set("Cache-Control", "no-store")
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		common.WriteFailure(w, http.StatusBadRequest, "决策 id 无效")
		return
	}
	if h.svcCtx.IntentReplayer == nil {
		common.WriteFailure(w, http.StatusServiceUnavailable, "决策回放不可用")
		return
	}
	if !h.auditReplayAllowed(r.Context(), id) {
		common.WriteFailure(w, http.StatusNotFound, "决策记录不存在")
		return
	}
	if model {
		var body struct {
			ConfirmationToken string
			Name              string
			Note              string
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			common.WriteFailure(w, http.StatusBadRequest, "请求体不合法")
			return
		}
		evaluation, err := h.svcCtx.IntentReplayer.ReplayModelConfirmed(r.Context(), id, body.ConfirmationToken, body.Name, body.Note)
		if err != nil {
			h.replayEvaluationError(w, err)
			return
		}
		common.WriteSuccess(w, map[string]any{
			"Run": evaluation.After, "Cost": evaluation.Cost, "CostEstimate": evaluation.Cost.Text,
			"EvaluationID": evaluation.ID, "Evaluation": evaluation,
		})
		return
	}
	before, after, changed, err := h.svcCtx.IntentReplayer.Recalculate(r.Context(), id)
	if err != nil {
		h.replayError(w, err)
		return
	}
	common.WriteSuccess(w, map[string]any{"Before": before, "After": after, "Changed": changed})
}

func (h *Handler) replayError(w http.ResponseWriter, err error) {
	if errors.Is(err, intentapp.ErrSnapshotMissing) {
		common.WriteFailure(w, http.StatusConflict, "snapshot_missing")
		return
	}
	common.WriteFailure(w, http.StatusInternalServerError, "决策回放失败")
}

func (h *Handler) Overview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	botID, err := strconv.ParseInt(r.URL.Query().Get("bot_id"), 10, 64)
	if err != nil || botID <= 0 {
		common.WriteFailure(w, 400, "invalid bot_id")
		return
	}
	hours := 24
	if raw := r.URL.Query().Get("hours"); raw != "" {
		hours, err = strconv.Atoi(raw)
		if err != nil || hours < 1 || hours > 720 {
			common.WriteFailure(w, 400, "invalid time range")
			return
		}
	}
	stamp, allowed := h.svcCtx.DecisionAuditStamp(r.Context(), botID)
	if !allowed {
		common.WriteFailure(w, 404, "decision statistics unavailable")
		return
	}
	reader, ok := h.svcCtx.Decisions.(intentcontracts.DecisionStatsReader)
	if !ok {
		common.WriteFailure(w, 503, "decision statistics unavailable")
		return
	}
	stats, err := reader.Stats(r.Context(), botID, time.Now().Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		common.WriteFailure(w, 500, "read decision statistics failed")
		return
	}
	if !h.auditStampCurrent(r.Context(), botID, stamp) {
		common.WriteFailure(w, http.StatusConflict, "decision statistics changed")
		return
	}
	common.WriteSuccess(w, stats)
}
