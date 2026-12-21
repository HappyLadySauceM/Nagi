// Run projection shared by the decision detail and simulation endpoints.
// 决策详情与模拟接口共享的运行投影。
package application

import (
	"maps"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

// BuildRunFromRecord converts a persisted decision into the fixed-flow run contract.
// BuildRunFromRecord 将持久化决策转换为固定流程运行契约。
func BuildRunFromRecord(record contracts.DecisionRecord, delivery contracts.Delivery) contracts.Run {
	status := record.SnapshotStatus
	if status == "" {
		status = domain.SnapshotStatusLegacy
	}
	missing := append([]string(nil), record.MissingFields...)
	if status == domain.SnapshotStatusLegacy && len(missing) == 0 {
		missing = []string{"snapshot"}
	}
	run := contracts.Run{
		DecisionID: record.ID, JobID: record.JobID, RunID: record.RunID,
		FlowVersion: firstFlowVersion(record.FlowVersion), Provider: record.Provider, Model: record.Model,
		RulesetVersion: record.RulesetVersion, SnapshotStatus: status, MissingFields: missing,
		Summary:  contracts.RunSummary{Decision: record.Decision, ReasonCode: record.ReasonCode, ReasonText: domain.ReasonText(record.ReasonCode)},
		Delivery: delivery, Scores: record.Scores, LatencyMS: int64(record.LatencyMS), CreatedAt: record.CreatedAt,
	}
	if run.FlowVersion != domain.FlowVersion {
		run.Prompt = record.Prompt
		run.Prompt.Content = nil
		run.Prompt.TargetID, run.Prompt.ConversationID = 0, ""
		run.Prompt.Layers = nil
	}
	for _, step := range record.Steps {
		node := contracts.RunNode{
			NodeID: step.NodeID, Version: step.NodeVersion, Status: step.Status, Branch: step.Branch, ReasonCode: step.ReasonCode,
			Summary: step.Summary, Detail: step.Detail, Evidence: step.Evidence,
			DurationMS: step.DurationMS,
		}
		if node.Status == "" {
			node.Status = domain.NodeStatusUnknown
		}
		if node.NodeID == "" {
			node.NodeID = step.Phase
		}
		// Older interrupted reviews retained the default unsupported branch.
		// 旧记录中，背景核验中断会留下未提供复核的默认分支。
		if node.NodeID == domain.NodeReview && node.Branch == "not_supported" && node.DurationMS > 0 && record.ReasonCode == "background_impression_changed" {
			node.Branch, node.Status, node.Summary = "blocked", domain.NodeStatusFailed, blockedReviewSummary(record.ReasonCode)
		}
		run.Nodes = append(run.Nodes, node)
	}
	run.Edges = deriveEdges(run.FlowVersion, run.Nodes)
	return run
}

// BuildRunFromDecision converts a live/simulated decision into the same run contract.
// BuildRunFromDecision 将实时或模拟决策转换为同一运行契约。
func BuildRunFromDecision(final domain.FinalDecision, delivery contracts.Delivery) contracts.Run {
	run := contracts.Run{
		DecisionID: 0, JobID: 0, RunID: final.RunID,
		FlowVersion: firstFlowVersion(final.FlowVersion), Provider: final.Provider, Model: final.Model,
		SnapshotStatus: domain.SnapshotStatusMissing,
		MissingFields:  []string{"not_persisted"},
		Summary:        contracts.RunSummary{Decision: string(final.Decision), ReasonCode: final.ReasonCode, ReasonText: domain.ReasonText(final.ReasonCode)},
		Delivery:       delivery, Scores: final.Scores, LatencyMS: final.LatencyMS, CreatedAt: time.Now(),
	}
	if final.Snapshot != nil && run.FlowVersion != domain.FlowVersion {
		run.Prompt = promptInfoFromDomain(final.Snapshot.Prompt)
	}
	for _, step := range final.Steps {
		detail := step.Detail
		if run.FlowVersion == domain.FlowVersion {
			detail = maps.Clone(detail)
			for _, key := range []string{"TurnRefs", "EvidenceRefs", "ObligationRefs"} {
				delete(detail, key)
			}
			if judgment, ok := detail["Judgment"].(*domain.ParticipationDecision); ok && judgment != nil {
				judgment := *judgment
				judgment.Refs = nil
				judgment.TaskEffectEvidence = ""
				detail["Judgment"] = &judgment
			}
		}
		run.Nodes = append(run.Nodes, contracts.RunNode{
			NodeID: step.NodeID, Version: step.NodeVersion, Status: firstStatus(step.Status), Branch: step.Branch, ReasonCode: step.ReasonCode,
			Summary: step.Summary, Detail: detail, Evidence: evidenceToContract(step.Evidence), DurationMS: step.DurationMS,
		})
	}
	run.Edges = deriveEdges(run.FlowVersion, run.Nodes)
	return run
}

// GroupClassificationDetail projects the group semantics held in the decision snapshot.
// GroupClassificationDetail 投影决策快照中的群聊语义。
func GroupClassificationDetail(cls domain.Classification, stored map[string]any) map[string]any {
	detail := make(map[string]any, len(stored))
	maps.Copy(detail, stored)
	detail["GroupParticipation"] = true
	for _, key := range []string{"Scene", "Target", "AlreadyResolved", "Confidence", "MessageState", "Control"} {
		delete(detail, key)
	}
	if p := cls.GroupParticipation; p != nil {
		for key, value := range map[string]string{
			"ParticipationStatus": p.Status, "ParticipationRelation": p.Relation,
			"Addressee": p.Addressee, "ResponseNeed": p.ResponseNeed, "SemanticRelation": p.SemanticRelation,
			"MessageState": p.MessageState, "Control": string(cls.Control),
		} {
			if value != "" {
				detail[key] = value
			}
		}
	}
	return detail
}

func firstFlowVersion(version string) string {
	if version == "" {
		return domain.SceneFlowVersion
	}
	return version
}

func edgeIf(condition bool, value string) string {
	if condition {
		return value
	}
	return domain.EdgeStatusUnknown
}

func firstStatus(status string) string {
	if status == "" {
		return domain.NodeStatusUnknown
	}
	return status
}

func evidenceToContract(items []domain.Evidence) []contracts.EvidenceItem {
	out := make([]contracts.EvidenceItem, 0, len(items))
	for _, item := range items {
		out = append(out, contracts.EvidenceItem{Kind: item.Kind, Text: item.Text})
	}
	return out
}

// deriveEdges computes edge statuses from the fixed flow and actual node results.
// It never invents a branch that the node results cannot support.
// deriveEdges 用固定流程与实际节点结果计算边状态，不凭空创造节点结果无法支撑的分支。
func deriveEdges(version string, nodes []contracts.RunNode) []contracts.RunEdge {
	status := make(map[string]string, len(nodes))
	for _, node := range nodes {
		status[node.NodeID] = node.Status
	}
	if version == domain.FlowVersion {
		return dialogueEdges(status)
	}
	edges := domain.SceneFlow().Edges
	out := make([]contracts.RunEdge, 0, len(edges))
	for _, edge := range edges {
		edgeStatus := domain.EdgeStatusUnknown
		from, to := status[edge.FromNodeID], status[edge.ToNodeID]
		if from == "" {
			out = append(out, contracts.RunEdge{EdgeID: edge.EdgeID, Status: edgeStatus})
			continue
		}
		_, hasScore := status[domain.NodeScore]
		switch edge.EdgeID {
		case "e_preprocess_context", "e_classify_rules":
			edgeStatus = domain.EdgeStatusTaken
		case "e_rules_score":
			edgeStatus = edgeIf(hasScore, domain.EdgeStatusTaken)
			if !hasScore {
				edgeStatus = domain.EdgeStatusNotTaken
			}
		case "e_rules_decision":
			edgeStatus = edgeIf(!hasScore, domain.EdgeStatusTaken)
			if hasScore {
				edgeStatus = domain.EdgeStatusNotTaken
			}
		case "e_score_decision":
			edgeStatus = edgeIf(hasScore, domain.EdgeStatusTaken)
		case "e_context_classify", "e_context_decision":
			// Exactly one of the two branches is taken; the node result decides.
			// 两条分支必取其一；由节点结果决定。
			edgeStatus = domain.EdgeStatusNotTaken
			if to != "" && to != domain.NodeStatusSkipped {
				edgeStatus = domain.EdgeStatusTaken
			}
		}
		out = append(out, contracts.RunEdge{EdgeID: edge.EdgeID, Status: edgeStatus})
	}
	return out
}

func dialogueEdges(status map[string]string) []contracts.RunEdge {
	flow := domain.FixedFlow()
	out := make([]contracts.RunEdge, 0, len(flow.Edges))
	active := func(node string) bool {
		return status[node] != "" && status[node] != domain.NodeStatusSkipped && status[node] != domain.NodeStatusUnknown
	}
	for _, edge := range flow.Edges {
		taken := active(edge.FromNodeID) && active(edge.ToNodeID)
		switch edge.EdgeID {
		case "e_preprocess_decision":
			taken = taken && !active(domain.NodeContext)
		case "e_context_rules":
			taken = taken && !active(domain.NodeClassify)
		case "e_classify_rules":
			taken = taken && !active(domain.NodeReview)
		}
		edgeStatus := domain.EdgeStatusNotTaken
		if len(status) == 0 {
			edgeStatus = domain.EdgeStatusUnknown
		} else if taken {
			edgeStatus = domain.EdgeStatusTaken
		}
		out = append(out, contracts.RunEdge{EdgeID: edge.EdgeID, Status: edgeStatus})
	}
	return out
}

func blockedReviewSummary(reason string) string {
	if reason == "background_impression_changed" {
		return "复核中断，交流印象依据已变化，首判未采用"
	}
	return "复核中断，未取得复核结论"
}

// dialogueSteps records the six stages of the dialogue pipeline.
// dialogueSteps 记录交谈流水线的六个阶段。
func dialogueSteps(in domain.Input, cls domain.Classification, meta domain.MetadataSignals,
	hard domain.HardRule, decision domain.FinalDecision, asked bool,
) []domain.Step {
	steps := []domain.Step{
		{Index: 0, Phase: domain.StepPreprocess, NodeID: domain.NodePreprocess, NodeVersion: 1,
			Status: domain.NodeStatusExecuted, Branch: "accepted", Summary: "事件有效",
			Detail: map[string]any{"Explicit": meta.Explicit, "SelfMessage": meta.SelfMessage, "Silenced": meta.Silenced, "Duplicate": meta.Duplicate}},
		{Index: 1, Phase: domain.StepContext, NodeID: domain.NodeContext, NodeVersion: 2,
			Status: domain.NodeStatusExecuted, Branch: contextBranch(in), Summary: "交谈上下文已装配",
			Detail: map[string]any{"ConversationKind": in.Task.Kind, "HistoryAllowed": in.Policy.AllowHistoryRead, "ActivityKnown": in.Activity.Known}},
		{Index: 2, Phase: domain.StepClassify, NodeID: domain.NodeClassify, NodeVersion: 2,
			Status: domain.NodeStatusSkipped, Branch: "skipped", ReasonCode: in.ClassificationSkip, Summary: "跳过语义首判"},
		{Index: 3, Phase: domain.NodeReview, NodeID: domain.NodeReview, NodeVersion: 1,
			Status: domain.NodeStatusSkipped, Branch: "first_skipped", Summary: "未执行首判，跳过复核"},
		{Index: 4, Phase: domain.StepRules, NodeID: domain.NodeRules, NodeVersion: 2,
			Status: domain.NodeStatusExecuted, Branch: string(hard.Action), ReasonCode: hard.ReasonCode,
			Summary: domain.ReasonText(hard.ReasonCode), Detail: map[string]any{"RuleID": hard.RuleID, "TaskAction": hard.TaskAction}},
		{Index: 5, Phase: domain.StepFinal, NodeID: domain.NodeDecision, NodeVersion: 2,
			Status: domain.NodeStatusExecuted, Branch: string(decision.Decision), ReasonCode: decision.ReasonCode,
			Summary: domain.ReasonText(decision.ReasonCode), Detail: map[string]any{"Decision": string(decision.Decision), "ReasonCode": decision.ReasonCode, "ControlTask": decision.ControlTask, "RuleID": hard.RuleID}},
	}
	first, review, final := &steps[2], &steps[3], &steps[5]
	final.Detail["SemanticRequests"], final.Detail["SemanticUnknown"] = cls.ExternalRequests, cls.UnknownRequests
	if in.GroupParticipation && in.Task.Kind == "group" {
		steps[1].Detail["AddressKind"] = meta.AddressKind()
	}
	if meta.AddressSource != "" {
		steps[1].Detail["AddressSource"] = meta.AddressSource
		steps[1].Detail["NamePosition"] = meta.Address.Position
		steps[1].Detail["AddressReason"] = meta.Address.Reason
	}
	if !asked {
		if meta.LocalReason != "" && meta.LocalReason == in.ClassificationSkip {
			first.Summary = "本地收话人判断已完成，跳过语义首判"
			first.Detail = map[string]any{"DecisionSource": "local_address"}
		}
		final.Detail["SemanticLimit"] = 0
		return steps
	}
	if cls.IntentImage != nil {
		final.Detail["ImageRequests"], final.Detail["ImageUnknown"] = cls.IntentImage.Requests, cls.IntentImage.UnknownRequests
	}
	if cls.BackgroundFailure != "" {
		final.Detail["FailureReason"] = cls.BackgroundFailure
	}
	first.Status, first.Branch, first.ReasonCode, first.Summary = domain.NodeStatusDegraded, "degraded", cls.FailureCode, "首判未得到可用结论"
	first.Detail = map[string]any{"Available": cls.Available}
	if cls.Available {
		first.Status, first.Branch, first.Summary = domain.NodeStatusExecuted, "executed", "语义首判完成"
	}
	review.Status, review.Branch, review.Summary = domain.NodeStatusUnknown, "unrecorded", "未记录复核信息"
	freeze := cls.ParticipationFreeze
	if freeze == nil || freeze.Dialogue == nil {
		return steps
	}
	audit := freeze.Dialogue
	context := steps[1].Detail
	if window, ok := RestoreParticipationWindow(freeze); ok && window.HistoryAllowed {
		context["DialogueHistoryCount"] = len(window.Messages) - 1
	}
	context["ConversationState"], context["TurnKind"], context["TurnRefs"] = audit.ConversationState, audit.TurnKind, audit.TurnRefs
	if audit.ConversationState == "active" {
		context["Interrupted"], context["TopicSwitchAllowed"] = audit.Interrupted, audit.TopicSwitchAllowed
	}
	first.Detail["Judgment"] = audit.First
	first.DurationMS = audit.FirstLatencyMS
	first.Detail["InputUsed"], first.Detail["InputLimit"] = audit.InputUsed[0], audit.InputLimit[0]
	if audit.First != nil {
		first.Status, first.Branch, first.ReasonCode, first.Summary = domain.NodeStatusExecuted, "executed", "", "语义首判完成"
	}
	if audit.FailureReason != "" && audit.First == nil {
		first.ReasonCode = audit.FailureReason
	}
	review.Status, review.Branch, review.DurationMS = domain.NodeStatusSkipped, audit.ReviewStatus, audit.ReviewLatencyMS
	review.Detail = map[string]any{"InputUsed": audit.InputUsed[1], "InputLimit": audit.InputLimit[1], "Judgment": audit.Reviewed, "ConflictReasons": audit.ConflictReasons, "EvidenceRefs": audit.EvidenceRefs}
	if freeze.First.QuestionCount > 0 {
		first.Detail["QuestionCount"], first.Detail["OptionCount"] = freeze.First.QuestionCount, freeze.First.OptionCount
	}
	if call := freeze.Review; call != nil && call.QuestionCount > 0 {
		review.Detail["QuestionCount"], review.Detail["OptionCount"] = call.QuestionCount, call.OptionCount
	}
	switch audit.ReviewStatus {
	case "applied":
		review.Status, review.Summary = domain.NodeStatusExecuted, "复核通过，采用复核结论"
		if audit.DecisionSource == "evidence" {
			review.Summary = "复核已返回，服务端依据证据裁决"
		}
	case "rejected":
		review.Status, review.Summary = domain.NodeStatusExecuted, "复核结论未通过一致性校验"
	case "unavailable", "timeout", "invalid_answer":
		review.Status, review.Summary = domain.NodeStatusFailed, "复核异常，沿用首判"
		if audit.DecisionSource == "evidence" {
			review.Summary = "复核异常，服务端依据证据裁决"
		}
	case "not_needed":
		review.Summary = "未发现需要复核的冲突"
	case "blocked":
		review.Status, review.Summary = domain.NodeStatusFailed, blockedReviewSummary(audit.FailureReason)
	case "not_supported":
		review.Summary = "存在冲突，当前模型通道未提供复核"
	case "first_unavailable":
		review.Summary = "首判不可用，跳过复核"
	default:
		review.Summary = "未执行复核"
	}
	final.Detail["Judgment"], final.Detail["FinalStage"], final.Detail["FailureReason"] = audit.Final, audit.FinalStage, audit.FailureReason
	if audit.DecisionSource != "" {
		review.Detail["ConsistencyChecked"] = audit.First != nil
		review.Detail["ReviewVeto"] = audit.ReviewVeto
		final.Detail["ConsistencyChecked"] = audit.First != nil
		final.Detail["DecisionSource"] = audit.DecisionSource
		final.Detail["ResponseObligation"] = audit.ResponseObligation
		final.Detail["ObligationBlock"] = audit.ObligationBlock
		final.Detail["ObligationRefs"] = audit.ObligationRefs
	}
	final.Detail["SemanticRequests"], final.Detail["SemanticUnknown"], final.Detail["SemanticLimit"] = audit.SemanticRequests, audit.SemanticUnknown, audit.SemanticLimit
	final.Detail["ImageRequests"], final.Detail["ImageUnknown"] = audit.ImageRequests, audit.ImageUnknown
	if p := cls.GroupParticipation; p != nil && audit.Final != nil {
		final.Detail["TaskScope"], final.Detail["AddressReason"] = p.TaskScope, p.AddressReason
		final.Detail["ParticipationRelation"] = p.Relation
		if p.SubjectResolution == domain.SubjectResolved && len(p.MemorySubjects) > 0 {
			sources := make(map[string]map[string]string, len(p.MemorySubjects))
			for _, subject := range p.MemorySubjects {
				source := map[string]string{"kind": string(subject.EvidenceKind), "category": subject.Category}
				if subject.EvidenceKind == domain.SubjectContinuation {
					source["original_kind"] = string(subject.OriginalEvidenceKind)
				}
				sources[subject.Alias] = source
			}
			final.Detail["SubjectSources"] = sources
		}
		if action := contracts.ProjectDialogueAction(p); action != nil {
			final.Detail["DialogueAction"] = action
			final.Detail["ReplyPlan"] = contracts.ProjectReplyPlan(domain.PlanReply(decision.Decision, p))
		}
	}
	return steps
}
