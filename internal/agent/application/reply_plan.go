package application

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	agentcontracts "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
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
	return p.SubjectResolution != intentdomain.SubjectAmbiguous && !p.SocialTurn() && (p.NeedsCapability("tool") || p.NeedsCapability("media"))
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
		w.WriteString("仅凭现有证据回答额外事实。个人事实必须与当前询问的主体对应，区分本人自述、观察和推断。证据缺失、主体不明或事实无法核实时，简洁说明这一点。\n")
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

func (r *Replier) recallPlannedMemories(ctx context.Context, task intentdomain.Task, policy scopedomain.Policy, history []intentdomain.Message, merged bool) (agentcontracts.ReplyMaterials, []memorycontracts.RecallItem, []memorycontracts.ProfileItem) {
	materials, sharedRequest := agentcontracts.PlanReplyMaterials(task)
	if len(materials.Subjects) == 0 || materials.Subjects[0].Source == "unresolved" {
		return materials, nil, nil
	}

	var memories []memorycontracts.RecallItem
	var profile []memorycontracts.ProfileItem
	for i := range materials.Subjects {
		subject := &materials.Subjects[i]
		if !policy.AllowMemoryRead {
			subject.Outcome = agentcontracts.MaterialDenied
			continue
		}
		switch subject.Source {
		case agentcontracts.MaterialSpeaker, agentcontracts.MaterialGroup:
			items, personal := r.recallOwnOrGroup(ctx, task, history, merged || len(sharedRequest.Subjects) > 0, subject)
			memories = append(memories, items...)
			profile = append(profile, personal...)
		}
	}
	if shared, ok := r.memory.(memorycontracts.SharedPreferenceReader); ok && policy.AllowMemoryRead && len(sharedRequest.Subjects) > 0 {
		lookup, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		result, err := shared.SharedPreferences(lookup, sharedRequest)
		cancel()
		if err != nil {
			for i := range materials.Subjects {
				subject := &materials.Subjects[i]
				if subject.Source == agentcontracts.MaterialSameGroup {
					subject.Queried, subject.Outcome = true, agentcontracts.MaterialError
				}
			}
		} else {
			slices.SortStableFunc(result.Items, func(a, b memorycontracts.SharedPreference) int {
				query := strings.ToLower(task.Message.Text)
				relevantA := strings.Contains(query, strings.ToLower(a.Value))
				relevantB := strings.Contains(query, strings.ToLower(b.Value))
				if relevantA == relevantB {
					return 0
				}
				if relevantA {
					return -1
				}
				return 1
			})
			adopted := materials.ApplySharedPreferences(result)
			memorycontracts.TrackSharedPreferences(ctx, shared, sharedRequest, adopted)
		}
	}
	return materials, memories, profile
}

func (r *Replier) recallOwnOrGroup(ctx context.Context, task intentdomain.Task, history []intentdomain.Message, localOnly bool, subject *agentcontracts.ReplySubjectMaterials) ([]memorycontracts.RecallItem, []memorycontracts.ProfileItem) {
	req := recallRequest(task, history)
	req.LocalOnly, req.SubjectAmbiguous = localOnly, false
	if subject.Source == agentcontracts.MaterialSpeaker {
		req.SubjectType, req.SubjectID, req.SubjectSource, req.SubjectEvidence = "user", req.SpeakerID, "self", "self"
	} else {
		req.SubjectType, req.SubjectID, req.SubjectSource, req.SubjectEvidence = "group", strconv.FormatInt(task.TargetID, 10), "explicit_group", ""
	}

	var items []memorycontracts.RecallItem
	if _, ok := r.memory.(memorycontracts.DetailReader); ok {
		subject.Queried = true
		lookup, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		result, err := r.memory.Recall(lookup, req)
		cancel()
		subject.Outcome = agentcontracts.MaterialNoMatch
		if err != nil {
			subject.Outcome = agentcontracts.MaterialError
		}
		for _, item := range result.Items {
			if err != nil || item.SubjectType != req.SubjectType || item.SubjectID != req.SubjectID ||
				item.MemoryID == "" || item.UpdatedAt.IsZero() || req.LocalOnly && item.ConsentIdentity != "" {
				continue
			}
			if matchesMaterialCategory(subject.Category, item.Memory.Category) {
				items = append(items, item)
			}
		}
	}
	items = boundMemories(items)
	for _, item := range items {
		subject.Values = append(subject.Values, agentcontracts.ReplyMaterialValue{
			Category: item.Memory.Category, Value: item.Content, EvidenceKind: string(item.Memory.EvidenceKind),
		})
	}

	var profile []memorycontracts.ProfileItem
	if subject.Source == agentcontracts.MaterialSpeaker && len(subject.Values) < maxMemoryEntries {
		if reader, ok := r.memory.(memorycontracts.ProfileReader); ok {
			subject.Queried = true
			request := memorycontracts.ProfileRequest{BotID: task.BotID, Kind: task.Kind, TargetID: task.TargetID,
				ConversationID: task.ConversationID, UserID: task.Message.SenderID}
			lookup, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			current, err := reader.PersonalProfile(lookup, request)
			cancel()
			if err != nil {
				subject.Outcome = agentcontracts.MaterialError
			} else {
				if subject.Outcome == agentcontracts.MaterialNotQueried {
					subject.Outcome = agentcontracts.MaterialNoMatch
				}
				for _, item := range current {
					if len(subject.Values) >= maxMemoryEntries {
						break
					}
					if localOnly && item.Portable || strings.TrimSpace(item.Value) == "" ||
						!matchesMaterialCategory(subject.Category, item.Predicate) {
						continue
					}
					profile = append(profile, item)
					subject.Values = append(subject.Values, agentcontracts.ReplyMaterialValue{
						Category: item.Predicate, Value: item.Value, EvidenceKind: item.EvidenceKind,
					})
				}
				memorycontracts.TrackSelectedProfile(ctx, reader, request, profile)
			}
		}
	}
	if len(subject.Values) > 0 {
		subject.Outcome = agentcontracts.MaterialMatched
	}
	return items, profile
}

func matchesMaterialCategory(category, predicate string) bool {
	predicate = strings.ToLower(strings.TrimSpace(predicate))
	if category == "" || category == "general" || category == predicate {
		return true
	}
	var markers []string
	switch category {
	case "game":
		markers = []string{"game", "游戏", "电玩", "桌游", "电竞"}
	case "hobby":
		markers = []string{"hobby", "hobbies", "爱好", "业余", "兴趣"}
	case "food":
		markers = []string{"food", "cuisine", "餐", "食", "菜", "点心", "吃"}
	case "drink":
		markers = []string{"drink", "beverage", "饮", "酒", "茶", "咖啡", "喝"}
	}
	return slices.ContainsFunc(markers, func(marker string) bool { return strings.Contains(predicate, marker) })
}

func restrictedSubjectReply(task intentdomain.Task) bool {
	plan := task.ReplyPlan
	if plan == nil {
		return false
	}
	if plan.SubjectResolution == intentdomain.SubjectAmbiguous {
		return true
	}
	return plan.NeedsInformation("personal_memory") && (plan.SubjectResolution != intentdomain.SubjectResolved ||
		len(plan.MemorySubjects) != 1 || plan.MemorySubjects[0].UserID != task.Message.SenderID)
}

func replySpeakerLabel(task intentdomain.Task, userID int64) string {
	if alias := subjectAlias(task, userID); alias != "" {
		return alias
	}
	if restrictedSubjectReply(task) && userID == task.Message.SenderID {
		return "[当前发言人]"
	}
	return fmt.Sprintf("[用户%d]", userID)
}

func subjectAlias(task intentdomain.Task, userID int64) string {
	if task.ReplyPlan != nil {
		for _, subject := range task.ReplyPlan.MemorySubjects {
			if subject.UserID == userID {
				return fmt.Sprintf("〔主体 %s〕", subject.Alias)
			}
		}
	}
	return ""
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

func subjectMentionText(task intentdomain.Task, segments []obdomain.Segment, text string, names map[int64]string) string {
	if task.ReplyPlan == nil || len(task.ReplyPlan.MemorySubjects) == 0 {
		return obdomain.MentionText(segments, text, names)
	}
	tagged := slices.Clone(segments)
	for i, segment := range tagged {
		if segment.Type != obdomain.SegAt {
			continue
		}
		userID, err := strconv.ParseInt(segment.Data["qq"], 10, 64)
		if alias := subjectAlias(task, userID); err == nil && alias != "" {
			label := "提及" + alias
			if name := names[userID]; name != "" {
				label += "（@" + name + "）"
			}
			tagged[i] = obdomain.Text(label)
		}
	}
	literal := obdomain.PlainText(segments)
	if suffix, ok := strings.CutPrefix(text, literal); ok {
		return obdomain.MentionText(tagged, obdomain.PlainText(tagged), names) + suffix
	}
	// The original text can be transformed by ingress. Keep it and list only
	// subjects actually present in its verified at segments.
	// 入站可能转换正文。保留正文，仅列出真实提及中的主体。
	var references strings.Builder
	for i, segment := range segments {
		if segment.Type == obdomain.SegAt && tagged[i].Type == obdomain.SegText {
			references.WriteString(tagged[i].Data["text"])
		}
	}
	return obdomain.MentionText(segments, text, names) + references.String()
}
