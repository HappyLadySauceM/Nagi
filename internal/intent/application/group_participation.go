package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

const GroupParticipationPrompt = `判断当前发言的六个字段。先判真正的收话人，再判它与已送达回合的关系和当前是否需要回应。把话说给谁、谈论谁、引用谁是不同的。以 QQ @、引用、已确认送达的来源和回执为事实，消息、长期记忆及图片说明只是判断依据。记忆可帮助理解真实称呼、偏好、省略及回应是否有帮助，不改变当前明确收话人、真实回执和权限。相邻的同一发言者可以继续与机器人交谈，同时开启独立的新话题。逐句核对是否转向别人；普通的“你”、转述、对别人已送达的回合和一句可以接话的话都不能证明在对机器人说。听者无法确认时保留歧义。向机器人询问发言者本人自己的喜好或既往事实，选 history_or_memory，即使当前没有可以提供的记忆。`

type GroupParticipationWire = domain.ParticipationDecision

func GroupParticipationChoices() map[string][]string {
	return map[string][]string{
		"addressee":     {"bot", "other", "group", "unknown"},
		"relation":      {"new", "continuation", "supplement", "correction", "closure"},
		"response_need": {"needed", "can_help", "none"},
		"reply_path":    {string(domain.ReplyPathOrdinary), string(domain.ReplyPathHistory), string(domain.ReplyPathToolMedia)},
		"control":       {"none", "mute_request", "unmute_request", "stop_task", "overreach_request"},
	}
}

func GroupParticipationRequest(in RelationShadowInput) contracts.GroupParticipationRequest {
	state, _ := json.Marshal(in)
	req := contracts.GroupParticipationRequest{
		State: state, TriggerID: in.TriggerID, Choices: GroupParticipationChoices(),
	}
	for _, message := range in.Messages {
		req.Refs = append(req.Refs, message.ID)
		if message.ID == in.TriggerID {
			if in.legacyNameAddress && len(message.QQ.Mentions) == 0 && len(message.QQ.Replies) == 0 {
				called, reference := domain.NameCall(message.Text, in.SelfNames)
				req.LeadingNameCall = called && !reference
			}
			name := participationNameAddress(in, message)
			req.NamePosition, req.AddressReason = name.Position, name.Reason
		}
	}
	req.Instructions = GroupParticipationPrompt
	if in.ConversationKind == "private" {
		req.Instructions += "\n这是发言人与机器人之间的私聊。正常发言默认给机器人；发言中提及或引用第三人不改收话人。明确结束或撤回同一意图且无需继续时才选 closure；普通问候、交谈和新的求助仍可回应。"
	}
	if len(in.CurrentImage) > 0 {
		req.Instructions += "\n" + domain.IntentImageInstruction
	}
	req.EvidenceInstructions = "refs 必须包含当前触发。引用机器人作答必须包含该被引用的消息；自然接续、补充、改口和收尾需引用同一发言者自己已送达回合的来源和回复。收尾只选择当前回合。只引用真正支持判断的消息。"
	if in.PendingRequestID != "" {
		req.Instructions += "\n服务端的 pending_request_id 是当前发言者仍在生成、尚未发答复的原请求。可比较本条和原请求，无须已送达答复。补充同一任务的材料或条件选 supplement；明确改动原要求或把同一个请求转给别人选 correction；明确撤回同一个请求选 closure；另起需求或闲聊选 new。提供原问题所需材料时，若没有改向，沿用原收话人和回应需求。"
		req.EvidenceInstructions = "refs 必须含当前触发。补足、订正、改向或撤回待答原请求时，也必须引用 pending_request_id。无关材料、独立需求或者另找人聊其他事不得引用它。"
	}
	req.Turns = make(map[string]string)
	for _, candidate := range slices.Concat(in.Interactions, in.RecentExpired) {
		for _, turn := range candidate.Turns {
			req.Turns[turn.ReplyID] = turn.SourceID
		}
	}
	return req
}

func participationNameAddress(in RelationShadowInput, trigger RelationShadowMessage) domain.GroupNameAddress {
	if trigger.TextTruncated {
		return domain.GroupNameAddress{}
	}
	if in.NameAddress != nil {
		return *in.NameAddress
	}
	if in.legacyNameAddress || trigger.QQ.Incomplete {
		called, reference := domain.NameCall(trigger.Text, in.SelfNames)
		return domain.GroupNameAddress{Weak: !reference && (called || trailingNameCall(trigger.Text, in.SelfNames))}
	}
	return inspectParticipationName(trigger.Text, in.SelfNames, in.ConversationKind != "private")
}

// DecodeGroupParticipation checks the model fields and request-local references.
// DecodeGroupParticipation 校验模型字段与本次请求内的消息引用。
func DecodeGroupParticipation(in RelationShadowInput, raw []byte) (GroupParticipationWire, bool) {
	var wire GroupParticipationWire
	decoder := json.NewDecoder(bytes.NewReader(raw))
	choices := GroupParticipationChoices()
	seen := make(map[string]bool, len(choices)+1)
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return wire, false
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return wire, false
		}
		seen[key] = true
		if key == "refs" {
			if decoder.Decode(&wire.Refs) != nil || len(wire.Refs) > 4 ||
				!relationShadowModelRefsValid(in, RelationShadowModelCandidate{RelationShadowSelection: RelationShadowSelection{Refs: wire.Refs}}) {
				return wire, false
			}
			continue
		}
		var value string
		if decoder.Decode(&value) != nil || !slices.Contains(choices[key], value) {
			return wire, false
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || len(seen) != len(choices)+1 || !seen["refs"] {
		return wire, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return wire, false
	}
	return wire, json.Unmarshal(raw, &wire) == nil
}

func ParseGroupParticipation(in RelationShadowInput, raw []byte) domain.Classification {
	wire, valid := DecodeGroupParticipation(in, raw)
	if !valid {
		return invalidParticipationAnswer()
	}
	return applyParticipationDecision(in, wire)
}

func invalidParticipationAnswer() domain.Classification {
	out := domain.Unavailable("participation_invalid_answer", 0, 0)
	out.GroupParticipation = &domain.GroupParticipationResult{Status: "unavailable"}
	return out
}

func applyParticipationDecision(in RelationShadowInput, wire GroupParticipationWire) domain.Classification {
	index := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if index < 0 {
		return invalidParticipationAnswer()
	}
	var out domain.Classification
	trigger := in.Messages[index]
	groupAt := slices.Contains(trigger.QQ.Mentions, "all")
	foreignAt := slices.ContainsFunc(trigger.QQ.Mentions, func(alias string) bool {
		return alias != in.SelfSender && alias != "all"
	})
	name := participationNameAddress(in, trigger)
	meaningfulName := name.Weak && name.Reason != domain.AddressReference && name.Reason != domain.AddressRedirect
	directName := !groupAt && !trigger.QQ.Incomplete && name.Reason == domain.AddressDirectName
	ownMention := slices.Contains(trigger.QQ.Mentions, in.SelfSender) && !groupAt && !foreignAt
	legacyReferents := foreignAt && !groupAt && meaningfulName && wire.Addressee == "bot"
	protocol := in
	if legacyReferents || foreignAt && directName {
		protocol = withoutParticipationReferentMentions(protocol, index)
	}
	address := observeProtocolAddressee(protocol)
	self := address != nil && address.Recipient == in.SelfSender
	quote := len(trigger.QQ.Replies) > 0
	quotedEvidence := self && address.Source == "reply" && slices.Contains(wire.Refs, address.Refs[1])
	foreign := foreignAt && !legacyReferents || address != nil && !self
	binding, expired := participationBinding(protocol, index, wire.Refs)

	p := &domain.GroupParticipationResult{
		Status: "complete", Relation: domain.GroupRelationNoResponse, Refs: wire.Refs,
		ReplyPath: wire.ReplyPath, Addressee: wire.Addressee, ResponseNeed: wire.ResponseNeed,
		SemanticRelation: wire.Relation, SemanticControl: domain.ControlIntent(wire.Control),
		MessageState: domain.MessageStateComplete, ForeignMentionsAreReferents: legacyReferents || foreignAt && directName,
		NamePosition: name.Position, AddressReason: name.Reason, MatchedName: name.Name,
		TaskScope: "same_request",
	}
	if name.Reason != "" || !in.legacyNameAddress {
		p.ModelAddressee = wire.Addressee
	}
	if !groupAt {
		switch {
		case name.Reason == domain.AddressRedirect:
			p.Addressee = "other"
		case directName:
			p.Addressee = "bot"
		case foreign:
			p.Addressee = "other"
			if p.AddressReason == "" && p.Addressee != wire.Addressee {
				p.AddressReason = "mention"
				if address != nil && address.Source == "reply" {
					p.AddressReason = "quote"
				}
			}
		case ownMention && self && name.Reason != domain.AddressReference:
			p.Addressee = "bot"
			if p.AddressReason == "" {
				p.AddressReason = "mention"
			}
		case name.Reason == domain.AddressReference && wire.Addressee == "bot" && !ownMention && !quotedEvidence && binding == nil:
			p.Addressee = "unknown"
			if name.GroupQuestion {
				p.Addressee = "group"
			}
		}
	}
	if in.ConversationKind == "private" && p.AddressReason != domain.AddressRedirect {
		p.Addressee = "bot"
	}
	p.PendingRequestBound = in.PendingRequestID != "" && slices.Contains(wire.Refs, in.PendingRequestID) &&
		slices.ContainsFunc(in.Messages[:index], func(message RelationShadowMessage) bool {
			return message.ID == in.PendingRequestID && message.Sender == trigger.Sender && message.PlatformMessageID != 0
		})
	if wire.Relation == "new" {
		p.TaskScope = "new_request"
	}
	out.Available, out.FailureCode, out.GroupParticipation = true, "", p
	out.MessageState, out.Control = p.MessageState, domain.ControlNone
	controlText := quotedAddressText.ReplaceAllString(trigger.Text, " ")
	if wire.Addressee == "bot" && p.Addressee == "bot" && !foreign && !groupAt && name.Reason != domain.AddressReference &&
		strings.IndexFunc(controlText, unicode.IsLetter) >= 0 &&
		(in.ConversationKind == "private" || ownMention || meaningfulName || quotedEvidence || binding != nil && !expired) {
		out.Control = domain.ControlIntent(wire.Control)
	}
	for _, ref := range wire.Refs {
		for _, m := range in.Messages {
			if m.ID == ref && m.PlatformMessageID != 0 {
				p.EvidenceMessageIDs = append(p.EvidenceMessageIDs, m.PlatformMessageID)
				if binding != nil && ref == binding.SourceID {
					p.BoundSourceMessageID = m.PlatformMessageID
				}
				if binding != nil && ref == binding.ReplyID {
					p.BoundReplyMessageID = m.PlatformMessageID
				}
			}
		}
	}

	switch {
	case p.Addressee == "other":
		p.Relation = domain.GroupRelationOther
	case wire.Relation == "closure":
		if wire.Addressee == "bot" && wire.ResponseNeed == "none" && out.Control == domain.ControlNone &&
			binding != nil && !expired && len(wire.Refs) == 3 && !trigger.QQ.Incomplete && !groupAt {
			p.Closure = participationClosureTarget(in, *binding)
			if p.Closure != nil {
				p.CandidateBound, p.CandidateID = true, binding.InteractionID
			}
		}
	case out.Control != domain.ControlNone || directName && wire.Control != string(domain.ControlNone):
	case p.Addressee == "bot" && !groupAt:
		switch {
		case wire.ResponseNeed != "needed":
		case in.ConversationKind == "private":
			p.Relation = domain.GroupRelationDirected
			if binding != nil && !expired && wire.Relation != "new" {
				p.Relation, p.CandidateBound, p.CandidateID = domain.GroupRelationContinuation, true, binding.InteractionID
			}
		case trigger.QQ.Incomplete && !ownMention && !meaningfulName:
			out.FailureCode = domain.ReasonParticipationUncertain
		case !ownMention && quote && !quotedEvidence && !directName:
			out.FailureCode = domain.ReasonParticipationUncertain
		case !ownMention && !quotedEvidence && !directName && !meaningfulName && binding == nil:
			out.FailureCode = domain.ReasonParticipationUncertain
		default:
			p.Relation = domain.GroupRelationDirected
			if trigger.QQ.Incomplete {
				p.MessageState, out.MessageState = domain.MessageStateIncomplete, domain.MessageStateIncomplete
			}
			switch {
			case binding != nil && !expired && wire.Relation != "new":
				p.Relation, p.CandidateBound, p.CandidateID = domain.GroupRelationContinuation, true, binding.InteractionID
			case binding != nil && expired:
				p.ExpiredCandidateID, p.HistoricalReplyID = binding.InteractionID, p.BoundReplyMessageID
				p.BoundReplyMessageID, p.BoundSourceMessageID = 0, 0
			}
		}
	case p.Addressee == "group" && !ownMention && !quote && (wire.ResponseNeed == "can_help" || wire.ResponseNeed == "needed"):
		p.Relation, p.Resolution, p.IncrementalValue = domain.GroupRelationOpen, "unresolved", "useful"
		if trigger.QQ.Incomplete {
			p.MessageState, out.MessageState = domain.MessageStateIncomplete, domain.MessageStateIncomplete
		}
	default:
		if wire.ResponseNeed != "none" {
			out.FailureCode = domain.ReasonParticipationUncertain
		}
	}
	return out
}

func trailingNameCall(text string, names map[string]string) bool {
	text = strings.ToLower(strings.TrimRightFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) }))
	for _, name := range names {
		name = strings.ToLower(strings.TrimSpace(name))
		before, matched := strings.CutSuffix(text, name)
		if !matched || name == "" || before == "" || !nameBoundaries(text, len(before), len(text)) {
			continue
		}
		before = strings.TrimRightFunc(before, unicode.IsSpace)
		if strings.TrimRightFunc(before, unicode.IsPunct) != before {
			return true
		}
	}
	return false
}

func participationBinding(in RelationShadowInput, triggerIndex int, refs []string) (*RelationShadowTurnBinding, bool) {
	if in.ConversationKind == "" && in.HistoryGap || in.ConversationKind != "" && !in.HistoryAllowed {
		return nil, false
	}
	all := in
	all.Interactions = slices.Concat(in.Interactions, in.RecentExpired)
	var binding *RelationShadowTurnBinding
	for _, candidate := range all.Interactions {
		for _, turn := range candidate.Turns {
			implicit := !slices.Contains(in.Messages[triggerIndex].QQ.Replies, turn.ReplyID)
			if turn.EvidenceIncomplete || candidate.EvidenceIncomplete || implicit && (candidate.ConversationSuperseded || candidate.ConversationExpired) ||
				!slices.Contains(refs, turn.SourceID) || !slices.Contains(refs, turn.ReplyID) {
				continue
			}
			source := slices.IndexFunc(in.Messages[:triggerIndex], func(m RelationShadowMessage) bool { return m.ID == turn.SourceID })
			reply := slices.IndexFunc(in.Messages[:triggerIndex], func(m RelationShadowMessage) bool { return m.ID == turn.ReplyID })
			if source < 0 || reply <= source || in.Messages[source].PlatformMessageID == 0 || in.Messages[reply].PlatformMessageID == 0 {
				continue
			}
			_, current := resolveRelationShadow(all, RelationShadowSelection{Relation: "continue", InteractionID: candidate.ID, Refs: refs})
			if current == nil {
				continue
			}
			if binding != nil {
				return nil, false
			}
			binding = current
		}
	}
	return binding, binding != nil && slices.ContainsFunc(in.RecentExpired, func(c RelationShadowInteraction) bool {
		return c.ID == binding.InteractionID
	})
}

func participationClosureTarget(in RelationShadowInput, binding RelationShadowTurnBinding) *domain.GroupTurnClosure {
	for _, candidate := range in.Interactions {
		if candidate.ID != binding.InteractionID || candidate.interactionID == "" || candidate.version <= 0 {
			continue
		}
		for _, turn := range candidate.Turns {
			if turn.Current && turn.SourceID == binding.SourceID && turn.ReplyID == binding.ReplyID {
				return &domain.GroupTurnClosure{InteractionID: candidate.interactionID, Version: candidate.version,
					SourceRowID: turn.sourceRowID, ReplyRowID: turn.replyRowID}
			}
		}
	}
	return nil
}

const (
	DialogueConflictAddressee  = "unredirected_active_turn"
	DialogueConflictInvitation = "unanswered_invitation"
	DialogueConflictQuote      = "confirmed_bot_quote"
	DialogueConflictPreference = "speaker_preference_path"
)

var speakerPreferenceQuestion = regexp.MustCompile(`(?:我(?:自己|平时|通常|最|更)?(?:喜欢|爱|偏好)|(?i:\bi\s+(?:like|prefer)\b|\bmy\s+favou?rite\b))`)
var dialogueRequestClause = regexp.MustCompile(`^(?:(?:那|那就|现在)?(?:你|您)?(?:请|帮我|能帮|麻烦你|给我)|(?i:(?:please|can you|could you)\b))`)

type ParticipationReview struct {
	Window  RelationShadowInput
	Reasons []string

	turn  *RelationShadowTurnBinding
	quote string
}

func (review ParticipationReview) Request() contracts.GroupParticipationRequest {
	req := GroupParticipationRequest(review.Window)
	req.ReviewReasons = review.Reasons
	req.Instructions += "\n独立核对这些局部证据。只看当前发言与提供的真实来源和已经送达的回复。先判断当前发言是否承接同一交谈、是否开启新请求、是否真正转向其他人。共同话题不意味着是同一任务，收话人延续也不意味着继承旧材料。明确的他人呼语、转述和无需回应的发言按原文处理。只引用支持你自己的判断的消息。"
	for _, reason := range review.Reasons {
		switch reason {
		case DialogueConflictInvitation:
			req.Instructions += "\n核对已送达回复的邀请或待补内容，判断当前是否接受邀请、继续询问或提交所需材料。"
		case DialogueConflictQuote:
			req.Instructions += "\n核对 QQ 所引的实际回复和当前是否沿用该收话人。"
		case DialogueConflictPreference:
			req.Instructions += "\n区分用通用知识回答与查询发言者本人的喜好或此前聊天所需的历史、记忆路径。"
		}
	}
	return req
}

// PlanParticipationReview derives the conflicts and their evidence without forwarding the first answer.
// PlanParticipationReview 导出冲突和相关证据，复核请求不携带首判答案。
func PlanParticipationReview(in RelationShadowInput, first GroupParticipationWire) ParticipationReview {
	review := ParticipationReview{}
	triggerIndex := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if triggerIndex < 0 || first.Control != string(domain.ControlNone) || first.Relation == "closure" {
		return review
	}
	trigger := in.Messages[triggerIndex]
	name := participationNameAddress(in, trigger)
	triggerText := strings.TrimSpace(quotedAddressText.ReplaceAllString(trigger.Text, " "))
	if trigger.QQ.Incomplete || trigger.TextTruncated || name.Reason == domain.AddressRedirect || name.Reason == domain.AddressReference {
		return review
	}
	question := strings.ContainsAny(triggerText, "?？") || nameQuestion.MatchString(triggerText) || strings.HasSuffix(triggerText, "嘛")
	request := question || dialogueRequestClause.MatchString(triggerText)
	protocol := observeProtocolAddressee(in)
	directName := name.Reason == domain.AddressDirectName
	if slices.Contains(trigger.QQ.Mentions, "all") ||
		in.ConversationKind != "private" && (!directName && (slices.ContainsFunc(trigger.QQ.Mentions, func(a string) bool { return a != in.SelfSender }) ||
			len(trigger.QQ.Replies) > 0 && (protocol == nil || protocol.Recipient != in.SelfSender)) ||
			groupNameQuestion.MatchString(triggerText)) {
		return review
	}
	review.turn = dialogueCurrentTurn(in, triggerIndex)
	needsEvidence := request || first.ResponseNeed == "needed" && triggerText != "" && !quotedAddressText.MatchString(trigger.Text)
	invitedMaterial := review.turn != nil && len(review.turn.ExpectedSlots) > 0 && in.CurrentImage["status"] == domain.IntentImageDescribed
	if (needsEvidence || invitedMaterial) && review.turn != nil && isUnaddressedDialogueMessage(trigger, name) && first.Addressee == "other" {
		review.Reasons = append(review.Reasons, DialogueConflictAddressee)
	}
	if review.turn != nil && first.ResponseNeed == "none" &&
		(request && (review.turn.Kind == "invitation" || review.turn.Kind == "clarification") || invitedMaterial) {
		review.Reasons = append(review.Reasons, DialogueConflictInvitation)
	}
	if protocol != nil && protocol.Source == "reply" && protocol.Recipient == in.SelfSender {
		review.quote = protocol.Refs[1]
		if first.Addressee == "unknown" && (question || first.ResponseNeed != "none") &&
			slices.ContainsFunc(in.Messages[:triggerIndex], func(m RelationShadowMessage) bool { return m.ID == review.quote && m.PlatformMessageID != 0 }) {
			review.Reasons = append(review.Reasons, DialogueConflictQuote)
		}
	}
	if question && first.ReplyPath == domain.ReplyPathOrdinary && speakerPreferenceQuestion.MatchString(triggerText) &&
		(in.ConversationKind == "private" || directName || protocol != nil && protocol.Recipient == in.SelfSender || review.turn != nil) {
		review.Reasons = append(review.Reasons, DialogueConflictPreference)
	}
	if len(review.Reasons) == 0 {
		return ParticipationReview{}
	}
	focused := in
	focused.PendingRequestID = ""
	focused.RecentExpired = nil
	focused.Interactions = nil
	focused.Messages = nil
	keep := map[string]bool{in.TriggerID: true}
	if review.quote != "" {
		keep[review.quote] = true
	}
	if review.turn != nil {
		keep[review.turn.SourceID], keep[review.turn.ReplyID] = true, true
		if review.turn.Interrupted {
			reply := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == review.turn.ReplyID })
			for _, message := range in.Messages[reply+1 : triggerIndex] {
				keep[message.ID] = true
			}
		}
		for _, candidate := range in.Interactions {
			if candidate.ID == review.turn.InteractionID {
				candidate.Turns = []RelationShadowTurn{review.turn.RelationShadowTurn}
				focused.Interactions = append(focused.Interactions, candidate)
			}
		}
	}
	for _, message := range in.Messages {
		if keep[message.ID] {
			focused.Messages = append(focused.Messages, message)
		}
	}
	review.Window = focused
	return review
}

func isUnaddressedDialogueMessage(trigger RelationShadowMessage, name domain.GroupNameAddress) bool {
	return len(trigger.QQ.Replies) == 0 && len(trigger.QQ.Mentions) == 0 && name.Reason == ""
}

func dialogueCurrentTurn(in RelationShadowInput, index int) *RelationShadowTurnBinding {
	if !in.HistoryAllowed {
		return nil
	}
	trigger := in.Messages[index]
	heads := slices.DeleteFunc(slices.Clone(in.Interactions), func(value RelationShadowInteraction) bool {
		return value.ConversationSuperseded || value.ConversationExpired
	})
	if len(heads) != 1 || heads[0].EvidenceIncomplete {
		return nil
	}
	var binding *RelationShadowTurnBinding
	latestReply := -1
	for _, turn := range heads[0].Turns {
		if !turn.Current || turn.EvidenceIncomplete || turn.InterruptionOmitted {
			continue
		}
		source := slices.IndexFunc(in.Messages[:index], func(m RelationShadowMessage) bool { return m.ID == turn.SourceID })
		reply := slices.IndexFunc(in.Messages[:index], func(m RelationShadowMessage) bool { return m.ID == turn.ReplyID })
		if source < 0 || reply <= source || in.Messages[source].Sender != trigger.Sender ||
			in.Messages[reply].Sender != in.SelfSender || in.Messages[source].PlatformMessageID == 0 || in.Messages[reply].PlatformMessageID == 0 {
			continue
		}
		if binding != nil {
			if binding.SourceID != turn.SourceID {
				return nil
			}
			if binding.Kind != "general" && turn.Kind != "general" &&
				(binding.Kind != turn.Kind || !slices.Equal(binding.ExpectedSlots, turn.ExpectedSlots) || binding.TopicSwitchAllowed != turn.TopicSwitchAllowed) {
				return nil
			}
			if binding.Kind != "general" && turn.Kind == "general" || binding.Kind == turn.Kind && reply < latestReply {
				continue
			}
		}
		binding = &RelationShadowTurnBinding{InteractionID: heads[0].ID, RelationShadowTurn: turn}
		latestReply = reply
	}
	return binding
}

// RunDialogueParticipation makes at most two semantic calls and applies the selected answer to the authorized evidence.
// RunDialogueParticipation 最多调用两次语义模型，选定结果后以已授权证据校验。
func RunDialogueParticipation(in RelationShadowInput, first func() ([]byte, error), review func(ParticipationReview) ([]byte, error)) (domain.Classification, domain.DialogueAudit, error) {
	audit := domain.DialogueAudit{ReviewStatus: "not_needed", FinalStage: "first", SemanticLimit: 1}
	index := slices.IndexFunc(in.Messages, func(message RelationShadowMessage) bool { return message.ID == in.TriggerID })
	audit.ConversationState = "no_verified_turn"
	switch {
	case !in.HistoryAllowed:
		audit.ConversationState = "history_denied"
	case index >= 0:
		if turn := dialogueCurrentTurn(in, index); turn != nil {
			audit.ConversationState = "active"
			audit.TurnKind = turn.Kind
			audit.TurnRefs = []string{turn.SourceID, turn.ReplyID}
			audit.Interrupted = turn.Interrupted
			audit.TopicSwitchAllowed = turn.TopicSwitchAllowed
		} else if slices.ContainsFunc(in.Interactions, func(candidate RelationShadowInteraction) bool {
			return !candidate.ConversationExpired && !candidate.ConversationSuperseded
		}) {
			audit.ConversationState = "evidence_incomplete"
		}
	}
	if review != nil {
		audit.SemanticLimit = 2
	}
	started := time.Now()
	raw, err := first()
	audit.FirstLatencyMS = time.Since(started).Milliseconds()
	if err != nil {
		audit.ReviewStatus, audit.FinalStage = "first_unavailable", "none"
		if errors.Is(err, contracts.ErrParticipationInvalidAnswer) {
			answer := invalidParticipationAnswer()
			markConversationExit(in, &answer)
			return answer, audit, nil
		}
		answer := domain.Unavailable("participation_semantic_unavailable", 0, 0)
		markConversationExit(in, &answer)
		return answer, audit, err
	}
	initial, valid := DecodeGroupParticipation(in, raw)
	if !valid {
		audit.ReviewStatus, audit.FinalStage = "first_unavailable", "none"
		answer := invalidParticipationAnswer()
		markConversationExit(in, &answer)
		return answer, audit, nil
	}
	audit.First = &initial
	answer := applyDialogueDecision(in, initial, ParticipationReview{})
	audit.Final = appliedDialogueAnswer(initial, answer)
	plan := PlanParticipationReview(in, initial)
	if len(plan.Reasons) == 0 {
		return answer, audit, nil
	}
	audit.ConflictReasons = plan.Reasons
	for _, message := range plan.Window.Messages {
		audit.EvidenceRefs = append(audit.EvidenceRefs, message.ID)
	}
	if review == nil {
		audit.ReviewStatus = "not_supported"
		return answer, audit, nil
	}
	started = time.Now()
	raw, err = review(plan)
	audit.ReviewLatencyMS = time.Since(started).Milliseconds()
	if err != nil {
		audit.ReviewStatus = "unavailable"
		if errors.Is(err, context.DeadlineExceeded) {
			audit.ReviewStatus = "timeout"
		}
		if errors.Is(err, contracts.ErrParticipationInvalidAnswer) {
			audit.ReviewStatus = "invalid_answer"
		}
		if errors.Is(err, ErrIntentBackgroundDenied) || errors.Is(err, context.Canceled) {
			return answer, audit, err
		}
		return answer, audit, nil
	}
	reviewed, valid := DecodeGroupParticipation(plan.Window, raw)
	if !valid || reviewed.Control != string(domain.ControlNone) || reviewed.Relation == "closure" {
		audit.ReviewStatus = "invalid_answer"
		return answer, audit, nil
	}
	audit.Reviewed = &reviewed
	audit.ReviewStatus, audit.FinalStage = "applied", "review"
	answer = applyDialogueDecision(in, reviewed, plan)
	audit.Final = appliedDialogueAnswer(reviewed, answer)
	return answer, audit, nil
}

func appliedDialogueAnswer(wire GroupParticipationWire, answer domain.Classification) *domain.ParticipationDecision {
	if p := answer.GroupParticipation; answer.Available && p != nil {
		wire.Addressee, wire.ReplyPath, wire.Control, wire.Refs = p.Addressee, p.ReplyPath, string(answer.Control), p.Refs
		return &wire
	}
	return nil
}

func applyDialogueDecision(in RelationShadowInput, wire GroupParticipationWire, review ParticipationReview) domain.Classification {
	index := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if index < 0 {
		return invalidParticipationAnswer()
	}
	effective := wire
	trigger := in.Messages[index]
	turn := review.turn
	if turn == nil {
		turn = dialogueCurrentTurn(in, index)
	}
	inferredAddress := wire.Addressee == "bot" && wire.ResponseNeed == "needed" && wire.Control == string(domain.ControlNone) &&
		wire.Relation != "closure" && turn != nil && isUnaddressedDialogueMessage(trigger, participationNameAddress(in, trigger))
	if inferredAddress && (!turn.Interrupted || len(review.Reasons) > 0) &&
		!slices.Contains(wire.Refs, turn.SourceID) && !slices.Contains(wire.Refs, turn.ReplyID) &&
		len(wire.Refs) <= 2 {
		effective.Refs = append(slices.Clone(wire.Refs), turn.SourceID, turn.ReplyID)
	}
	if review.quote != "" && wire.Addressee == "bot" && wire.Control == string(domain.ControlNone) &&
		!slices.Contains(effective.Refs, review.quote) && len(effective.Refs) < 4 {
		effective.Refs = append(slices.Clone(effective.Refs), review.quote)
	}
	answer := applyParticipationDecision(in, effective)
	p := answer.GroupParticipation
	p.DialogueVersion = domain.DialogueVersion
	if !answer.Available {
		return answer
	}
	bindingWindow := in
	if p.ForeignMentionsAreReferents {
		bindingWindow = withoutParticipationReferentMentions(in, index)
	}
	binding, expired := participationBinding(bindingWindow, index, effective.Refs)
	if binding != nil && !expired {
		switch {
		case p.CandidateBound && p.Closure == nil && p.TaskScope == "same_request":
			p.Binding = participationClosureTarget(in, *binding)
		case inferredAddress && p.Relation == domain.GroupRelationDirected && p.TaskScope == "new_request":
			p.ConversationBinding = participationClosureTarget(in, *binding)
		}
	}
	if p.TaskScope == "new_request" && p.Relation == domain.GroupRelationDirected && turn != nil {
		address := observeProtocolAddressee(in)
		explicit := p.AddressReason == domain.AddressDirectName ||
			address != nil && address.Source == "at" && address.Recipient == in.SelfSender
		if explicit {
			p.ConversationBinding = participationClosureTarget(in, *turn)
			p.ConversationRestart = p.ConversationBinding != nil
		}
	}
	if p.TaskScope == "new_request" {
		p.BoundReplyMessageID, p.BoundSourceMessageID = 0, 0
		if inferredAddress || p.ConversationRestart {
			for _, message := range in.Messages {
				if message.ID == turn.SourceID || message.ID == turn.ReplyID {
					p.EvidenceMessageIDs = slices.DeleteFunc(p.EvidenceMessageIDs, func(id int64) bool { return id == message.PlatformMessageID })
				}
			}
		}
	}
	markConversationExit(in, &answer)
	return answer
}

func markConversationExit(in RelationShadowInput, answer *domain.Classification) {
	index := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	p := answer.GroupParticipation
	if index < 0 || p != nil && p.Closure != nil {
		return
	}
	trigger := in.Messages[index]
	var departing bool
	switch in.ConversationKind {
	case "private":
		departing = !questionEvidence(trigger.Text) && (domain.EndsPrivateConversation(domain.Task{Message: domain.Message{Text: trigger.Text}}) ||
			p != nil && p.SemanticRelation == "closure" && p.ResponseNeed == "none")
	case "group":
		if !answer.Available || p == nil || p.Addressee != "other" || p.AddressReason == domain.AddressReference {
			return
		}
		address := observeProtocolAddressee(in)
		text := strings.TrimSpace(strings.ToLower(quotedAddressText.ReplaceAllString(trigger.Text, " ")))
		foreignAt := address != nil && address.Source == "at" && address.Recipient != in.SelfSender &&
			(strings.HasPrefix(text, address.Recipient) || strings.HasSuffix(text, address.Recipient))
		departing = p.AddressReason == domain.AddressRedirect || foreignAt
	}
	if !departing {
		return
	}
	if turn := dialogueCurrentTurn(in, index); turn != nil {
		if p == nil {
			p = &domain.GroupParticipationResult{Status: "unavailable", DialogueVersion: domain.DialogueVersion}
			answer.GroupParticipation = p
		}
		p.ConversationExit = participationClosureTarget(in, *turn)
	}
}
