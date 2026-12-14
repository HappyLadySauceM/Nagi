package application

import (
	"slices"
	"strings"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

const (
	DialogueConflictAddress        = "address_conflict"
	DialogueConflictCandidate      = "candidate_ambiguous"
	DialogueConflictAwaiting       = "awaiting_input_conflict"
	DialogueConflictTaskEffect     = "task_effect_conflict"
	DialogueConflictHistoryPath    = "history_reply_path"
	DialogueConflictHumanRecipient = "human_recipient_conflict"
	DialogueConflictSubject        = "subject_conflict"
)

type ParticipationReview struct {
	Window                 RelationShadowInput
	Reasons                []string
	HumanRecipientEvidence string
}

func (review ParticipationReview) unresolvedRecipient() bool {
	return slices.ContainsFunc(review.Reasons, func(reason string) bool {
		return reason == DialogueConflictAddress || reason == DialogueConflictCandidate || reason == DialogueConflictHumanRecipient
	})
}

func (review ParticipationReview) Request() contracts.GroupParticipationRequest {
	req := GroupParticipationRequest(review.Window)
	req.ReviewReasons = review.Reasons
	req.ReviewHumanEvidence = review.HumanRecipientEvidence
	if slices.Contains(review.Reasons, DialogueConflictAddress) {
		const addressReview = "\n复核时检验改向是否真的发生。请定位明确叫住另一个人的结构，或找出当前发言具体承接的真人原话。如果同一发言者延续与机器人的问答，且 @ / 引用出现在描述某个人的分句里，应保留机器人为收话人。仅靠出现真人别名不够。"
		req.SubjectInstructions += addressReview
		req.Instructions += addressReview
	}
	req.Instructions += "\n只复核当前发言与窗口内的竞争解释。找出当前最后一个实际需要行动的分句。核对发言是在回答待补内容、明确结束或转交、另起问题，还是短暂和其他群友说话。若去掉先前的事实无法可靠回答，在同一次判断中选择所需资料。没有唯一依据时选择 uncertain。"
	return req
}

// PlanParticipationReview selects one small evidence window when the disagreement can affect participation or state.
// PlanParticipationReview 仅为会改变接话或状态的冲突选取一个小证据窗口。
func PlanParticipationReview(in RelationShadowInput, first GroupParticipationWire) ParticipationReview {
	var plan ParticipationReview
	index := participationTrigger(in)
	if index < 0 || first.Control != "none" {
		return plan
	}
	address := verifiedParticipationAddress(in, index, first)
	_, id, _ := strings.Cut(first.Action, "@")
	effect := first.PreviousTaskEffect
	candidates := participationCandidates(in)
	bound := participationCandidateByID(candidates, id)
	humanRef := first.HumanRecipientEvidence
	humanEvidence := slices.Contains(humanRecipientCandidates(in, index, candidates), humanRef)
	concreteOther := first.Action == "to_other" && (address.other || humanEvidence ||
		!address.self && !address.group && hasRecentHumanAddress(in, index, candidates))
	if first.Addressee == "bot" && humanEvidence && !address.self && !address.other && !address.group {
		plan.Reasons = append(plan.Reasons, DialogueConflictHumanRecipient)
		plan.HumanRecipientEvidence = humanRef
	}
	unprovenRedirect := first.Action == "to_other" && !concreteOther && !address.group && recentParticipation(candidates)
	if dialogueSubjectsConflict(in, index, first, bound) {
		plan.Reasons = append(plan.Reasons, DialogueConflictSubject)
	}
	if unprovenRedirect || (address.other || address.foreignUnknown && !address.self) && first.Addressee == "bot" || address.self && (first.Action == "to_other" || first.Action == "to_group" || first.Action == "uncertain") ||
		bound != nil && address.quote != "" && !address.other && bound.ReplyID != address.quote && bound.SourceID != address.quote {
		plan.Reasons = append(plan.Reasons, DialogueConflictAddress)
	}
	if effect.Effect != "keep" && (id != "" && effect.CandidateID == id || participationTaskEffect(in, first, candidates) == nil) {
		plan.Reasons = append(plan.Reasons, DialogueConflictTaskEffect)
	}
	progress, progressID, _ := strings.Cut(first.PreviousTaskProgress, "@")
	if !address.other && !address.group && !concreteOther && effect.Effect == "keep" &&
		(first.Action == "ack" || first.Action == "uncertain" || first.Action == "to_other" || first.Action == "new_to_bot") {
		awaiting := slices.ContainsFunc(candidates, func(candidate participationCandidate) bool {
			return candidate.current && (candidate.ID == progressID && progress == "awaiting_input" ||
				(first.Action == "ack" || first.Action == "uncertain") && (candidate.State == "awaiting_input" || candidate.State == "generating" ||
					candidate.Kind == "clarification" || candidate.Kind == "confirmation" || candidate.Kind == "material" || candidate.Kind == "invitation"))
		})
		if awaiting {
			plan.Reasons = append(plan.Reasons, DialogueConflictAwaiting)
		}
	}
	if !concreteOther && first.MemoryAction == "recall" && (first.Addressee == "bot" || address.self || recentParticipation(candidates)) &&
		!slices.ContainsFunc(first.InformationNeeds, func(need string) bool {
			return need == "history" || need == "personal_memory" || need == "group_memory"
		}) {
		plan.Reasons = append(plan.Reasons, DialogueConflictHistoryPath)
	}
	if !address.other && !address.group && effect.Effect == "keep" && first.Action == "uncertain" && len(candidates) > 1 {
		plan.Reasons = append(plan.Reasons, DialogueConflictCandidate)
	}
	if len(plan.Reasons) == 0 {
		return plan
	}
	keep := map[string]bool{in.TriggerID: true}
	if humanEvidence {
		keep[humanRef] = true
		message := participationMessageByID(in.Messages[:index], humanRef)
		for _, ref := range message.QQ.Replies {
			keep[ref] = true
		}
	}
	for _, item := range dialogueSubjectCandidates(in, index) {
		keep[item.Evidence] = true
	}
	for _, id := range in.Messages[index].QQ.Replies {
		keep[id] = true
	}
	for _, ref := range first.Refs {
		keep[ref] = true
	}
	var replies []int
	for _, candidate := range candidates {
		keep[candidate.SourceID], keep[candidate.ReplyID] = true, true
		if reply := slices.IndexFunc(in.Messages[:index], func(message RelationShadowMessage) bool { return message.ID == candidate.ReplyID }); reply >= 0 {
			replies = append(replies, reply)
		}
	}
	start := max(0, index-4)
	if len(replies) > 0 {
		start = max(start, slices.Min(replies)+1)
	}
	for i := start; i < index; i++ {
		keep[in.Messages[i].ID] = true
		for _, ref := range in.Messages[i].QQ.Replies {
			keep[ref] = true
		}
	}
	for _, reply := range replies {
		if reply+1 < index {
			keep[in.Messages[reply+1].ID] = true
		}
	}
	plan.Window = in
	plan.Window.Messages = slices.DeleteFunc(slices.Clone(in.Messages[:index+1]), func(message RelationShadowMessage) bool { return !keep[message.ID] })
	return plan
}

// hasRecentHumanAddress validates the speaker's latest explicit QQ address after a verified bot turn.
// hasRecentHumanAddress 核对已验证机器人回合之后，同一发言者最近一次明确的 QQ 寻址。
func hasRecentHumanAddress(in RelationShadowInput, index int, candidates []participationCandidate) bool {
	trigger := in.Messages[index]
	if in.ConversationKind != "group" || !in.HistoryAllowed || in.HistoryGap || trigger.QQ.Incomplete || trigger.TextTruncated {
		return false
	}
	lastBotReply := -1
	for i, message := range slices.Backward(in.Messages[:index]) {
		if slices.ContainsFunc(candidates, func(candidate participationCandidate) bool {
			return candidate.recent && candidate.ReplyID == message.ID
		}) {
			lastBotReply = i
			break
		}
	}
	if lastBotReply < 0 {
		return false
	}
	for i := index - 1; i > lastBotReply; i-- {
		message := in.Messages[i]
		if message.Sender != trigger.Sender {
			continue
		}
		if message.PlatformMessageID == 0 || message.TextTruncated || message.QQ.Incomplete ||
			inspectParticipationName(message.Text, in.SelfNames, true).Reason == domain.AddressDirectName {
			return false
		}
		if len(message.QQ.Replies)+len(message.QQ.Mentions) == 0 {
			continue
		}
		in.TriggerID = message.ID
		observed := observeProtocolAddressee(in)
		if observed == nil || observed.Recipient == in.SelfSender {
			return false
		}
		if observed.Source == "reply" {
			return participationMessageByID(in.Messages[:i], observed.Refs[1]).PlatformMessageID != 0
		}
		return strings.TrimSpace(message.Text) == observed.Recipient
	}
	return false
}
