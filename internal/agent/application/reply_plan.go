package application

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	outboundcontracts "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func plannedHistory(task intentdomain.Task, history []intentdomain.Message) []intentdomain.Message {
	p := task.ReplyPlan
	if p == nil {
		return history
	}
	var selected []intentdomain.Message
	for _, m := range history {
		if m.MessageID != 0 && m.MessageID == task.Message.MessageID || m.RowID != 0 && m.RowID == task.Message.RowID {
			continue
		}
		if plannedMaterial(p, m) != "" || slices.ContainsFunc(p.HistoryMaterials, func(material intentdomain.ReplyMaterial) bool {
			return matchesPlanMaterial(material, m) && (p.NeedsInformation("history") || material.Role == "quoted_message" && task.QuotesMessage(m.MessageID))
		}) {
			selected = append(selected, m)
		}
	}
	return selected
}

func plannedMaterial(p *intentdomain.ReplyPlan, m intentdomain.Message) string {
	for _, materials := range [][]intentdomain.ReplyMaterial{p.TaskMaterials, p.Supplements} {
		if i := slices.IndexFunc(materials, func(material intentdomain.ReplyMaterial) bool { return matchesPlanMaterial(material, m) }); i >= 0 {
			return materials[i].Role
		}
	}
	return ""
}

func matchesPlanMaterial(material intentdomain.ReplyMaterial, m intentdomain.Message) bool {
	return (material.RowID > 0 || material.MessageID != 0) &&
		(material.RowID == 0 || m.RowID == material.RowID) &&
		(material.MessageID == 0 || m.MessageID == material.MessageID) &&
		m.SenderID == material.SenderID
}

func planTools(p *intentdomain.ReplyPlan) bool {
	return !p.SocialTurn() && (p.NeedsCapability("tool") || p.NeedsCapability("media"))
}

func writeReplyPlan(w *strings.Builder, p *intentdomain.ReplyPlan) {
	w.WriteString("当前发言人的明确要求和更正优先。只有收到确认写入成功的结果时，才能说已保存记忆。\n")

	switch p.ReplyStyle {
	case intentdomain.ReplyStyleCompleteTask:
		w.WriteString("接着完成本轮绑定的原请求，保留仍适用的条件和待完成事项。能够完成时直接交付成果。\n")
	case intentdomain.ReplyStyleAdmitUnknown:
		w.WriteString("目前资料不足，简洁说明无法确认的部分。\n")
	case intentdomain.ReplyStyleClarify:
		w.WriteString("只问完成当前任务最关键的一项信息。\n")
	case intentdomain.ReplyStyleAcknowledge:
		w.WriteString("简短接住这句话。\n")
	case intentdomain.ReplyStyleListen:
		w.WriteString("简短表达正在听，把话留给当前发言人。省略建议、分析和追问。\n")
	case intentdomain.ReplyStyleEmpathize:
		w.WriteString("以简短回应表达理解，遵守当前发言人提出的交流边界。\n")
	case intentdomain.ReplyStyleCasualChat:
		w.WriteString("按当前对话轻松回应。\n")
	}
	if p.SocialTurn() {
		w.WriteString("一两句接住当前情绪，允许自然结束。社交答复无需附赠方案或例行追问。只承诺可以在线上实际完成的行为，线下邀约礼貌接话，保持线上助手身份。\n")
		if p.SocialIntent == "celebrate" || p.Action == "social_return" {
			w.WriteString("报喜时先接住好消息；用了已送达的邀请时，只沿用邀请相关的来由。\n")
		}
	}
	if p.Participation == intentdomain.ParticipationOptional {
		w.WriteString("用一条简短回复提供这场群聊确实缺少的帮助或自然接话，避开真人已经讲清楚的内容。只补能可靠提供的部分。\n")
	}
	if len(p.TaskMaterials) == 0 {
		w.WriteString("以当前请求为本轮任务，只有与当前问题直接相关的证据可用。\n")
	}
	if p.Action == "revise" {
		w.WriteString("以当前发言人明确纠正的原话为准，旧答复和记忆与之冲突时采用最新更正。没有确认写入时不要声称已经保存。\n")
	}
	if p.NeedsInformation("history") || p.NeedsInformation("personal_memory") || p.NeedsInformation("group_memory") {
		w.WriteString("仅凭现有证据回答额外事实。个人事实必须属于当前发言人，区分本人自述、观察和推断。证据缺失、主体不明或事实无法核实时，简洁说明这一点。\n")
	}
	if planTools(p) {
		w.WriteString("只有当前模型实际获得并成功调用的能力及已提供的媒体资料可以支持结论。能力不可用或调用失败时，如实说明。\n")
	}
}

func markPlanMessage(task intentdomain.Task, message intentdomain.Message, text string) string {
	if task.ReplyPlan == nil {
		return text
	}
	switch plannedMaterial(task.ReplyPlan, message) {
	case "original_request":
		return "[绑定原请求] " + text
	case "delivered_reply":
		return "[绑定已送达答复] " + text
	case "delivered_invitation":
		return "[已送达的社交邀请] " + text
	case "invitation_context":
		return "[社交邀请的来由] " + text
	case "partial_answer":
		return "[群友已经提供的部分答案] " + text
	case "supplement", "correction":
		return "[已绑定补充或更正] " + text
	default:
		return text
	}
}

type replyMemoryEvidence struct {
	Need        string   `json:"need"`
	SubjectType string   `json:"subject_type,omitempty"`
	Allowed     bool     `json:"allowed"`
	Queried     bool     `json:"queried"`
	Hits        int      `json:"hits"`
	SubjectHits int      `json:"subject_hits"`
	Usable      int      `json:"usable"`
	Strength    []string `json:"evidence_strength,omitempty"`
	Outcome     string   `json:"outcome"`
	subjectID   string
}

func (r *Replier) recallPlannedMemories(ctx context.Context, task intentdomain.Task, policy scopedomain.Policy, history []intentdomain.Message, merged bool) ([]memorycontracts.RecallItem, []replyMemoryEvidence) {
	var memories []memorycontracts.RecallItem
	var audits []replyMemoryEvidence
	for _, need := range []string{"personal_memory", "group_memory"} {
		if !task.ReplyPlan.NeedsInformation(need) {
			continue
		}
		items, audit := r.recallPlannedMemory(ctx, task, policy, history, need, merged)
		memories = append(memories, items...)
		audits = append(audits, audit)
	}
	return memories, audits
}

func (r *Replier) recallPlannedMemory(ctx context.Context, task intentdomain.Task, policy scopedomain.Policy, history []intentdomain.Message, need string, merged bool) ([]memorycontracts.RecallItem, replyMemoryEvidence) {
	audit := replyMemoryEvidence{Need: need, Allowed: policy.AllowMemoryRead, Outcome: "authorization_denied"}
	if !audit.Allowed {
		return nil, audit
	}
	if _, ok := r.memory.(memorycontracts.DetailReader); !ok {
		audit.Outcome = "unavailable"
		return nil, audit
	}
	req := recallRequest(task, history)
	req.LocalOnly = merged
	switch need {
	case "personal_memory":
		if task.Message.SenderID <= 0 || task.Message.SenderID == task.BotID || req.SubjectAmbiguous ||
			req.SubjectType == "user" && req.SubjectID != req.SpeakerID {
			audit.Outcome = "subject_unresolved"
			return nil, audit
		}
		req.SubjectType, req.SubjectID, req.SubjectSource, req.SubjectEvidence = "user", req.SpeakerID, "self", "self"
	case "group_memory":
		if task.Kind != "group" || task.TargetID <= 0 {
			audit.Outcome = "subject_unresolved"
			return nil, audit
		}
		req.SubjectType, req.SubjectID, req.SubjectSource, req.SubjectEvidence = "group", strconv.FormatInt(task.TargetID, 10), "explicit_group", ""
		req.SubjectAmbiguous = false
	}
	audit.SubjectType, audit.subjectID, audit.Queried = req.SubjectType, req.SubjectID, true
	lookupCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	result, err := r.memory.Recall(lookupCtx, req)
	if err != nil || lookupCtx.Err() != nil {
		audit.Outcome = "lookup_failed"
		return nil, audit
	}
	audit.Hits, audit.Outcome = len(result.Items), "no_usable_evidence"
	var items []memorycontracts.RecallItem
	for _, item := range result.Items {
		if item.SubjectType != req.SubjectType || item.SubjectID != req.SubjectID {
			continue
		}
		audit.SubjectHits++
		if item.MemoryID == "" || item.UpdatedAt.IsZero() || req.LocalOnly && item.ConsentIdentity != "" {
			continue
		}
		items = append(items, item)
	}
	if len(items) > 0 {
		audit.Outcome = "matched"
	}
	return items, audit
}

func replyInteractionFocus(plan *intentdomain.ReplyPlan, suggestion, text string) (outboundcontracts.InteractionFocus, bool) {
	focus, valid := outboundcontracts.ParseInteractionFocus([]byte(suggestion), text)
	if !valid || plan == nil {
		return focus, valid
	}
	if plan.Participation == intentdomain.ParticipationOptional || plan.ReplyStyle == intentdomain.ReplyStyleListen {
		return outboundcontracts.InteractionFocus{}, false
	}
	if focus.Kind == "invitation" {
		return focus, plan.SocialTurn() || focus.TopicSwitchAllowed && plan.Action == "new_to_bot" &&
			plan.Binding == nil && len(plan.TaskMaterials) == 0
	}
	return focus, !plan.SocialTurn()
}
