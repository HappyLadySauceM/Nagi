package application

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"unicode"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

const GroupParticipationPrompt = `一次判断当前发言。先判真正的收话人，再判它与已送达回合的关系和当前是否值得回应。把话说给谁、谈论谁、引用谁是不同的。以 QQ @、引用、已确认送达的来源和回执为事实，消息、长期记忆及图片说明只是判断依据。记忆可帮助理解真实称呼、偏好、省略及回应是否有帮助，不改变当前明确收话人、真实回执和权限。同一发言者在别人插话后仍可能继续问机器人。逐句核对是否转向别人；普通的“你”、转述、对别人已送达的回合和一句可以接话的话都不能证明在对机器人说。听者无法确认时保留歧义。`

type GroupParticipationWire struct {
	Addressee    string           `json:"addressee"`
	Relation     string           `json:"relation"`
	ResponseNeed string           `json:"response_need"`
	ReplyPath    domain.ReplyPath `json:"reply_path"`
	Control      string           `json:"control"`
	Refs         []string         `json:"refs"`
}

func GroupParticipationChoices(in RelationShadowInput) map[string][]string {
	if in.WaitingRelation != "" {
		return map[string][]string{
			"material":   {"delivered", "awaiting", "unrelated", "unknown"},
			"resolution": {"unresolved", "resolved", "unknown"},
		}
	}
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
		State: state, TriggerID: in.TriggerID, Choices: GroupParticipationChoices(in),
	}
	for _, message := range in.Messages {
		req.Refs = append(req.Refs, message.ID)
		if message.ID == in.TriggerID && len(message.QQ.Mentions) == 0 && len(message.QQ.Replies) == 0 {
			called, reference := domain.NameCall(message.Text, in.SelfNames)
			req.LeadingNameCall = called && !reference
		}
	}
	if in.WaitingRelation != "" {
		req.WaitingForMaterial = true
		req.LeadingNameCall = false
		req.FollowupIDs = in.FollowupIDs
		req.Instructions = "原消息处于分条等待。核对同人补充是否已提供原请求明确缺少的具体材料，以及群友是否已解决原请求。"
		req.EvidenceInstructions = "引用触发、交付材料的同人后续消息或实际解决该请求的群友消息。"
		return req
	}
	req.Instructions = GroupParticipationPrompt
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

// DecodeGroupParticipation checks the model fields and request-local references.
// DecodeGroupParticipation 校验模型字段与本次请求内的消息引用。
func DecodeGroupParticipation(in RelationShadowInput, raw []byte) (GroupParticipationWire, bool) {
	var wire GroupParticipationWire
	decoder := json.NewDecoder(bytes.NewReader(raw))
	choices := GroupParticipationChoices(in)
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
	out := domain.Unavailable("participation_invalid_answer", 0, 0)
	out.GroupParticipation = &domain.GroupParticipationResult{Status: "unavailable"}
	wire, valid := DecodeGroupParticipation(in, raw)
	if !valid {
		return out
	}
	if in.WaitingRelation != "" {
		return parseParticipationMaterial(in, raw, out)
	}
	index := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if index < 0 {
		return out
	}
	trigger := in.Messages[index]
	groupAt := slices.Contains(trigger.QQ.Mentions, "all")
	foreignAt := slices.ContainsFunc(trigger.QQ.Mentions, func(alias string) bool {
		return alias != in.SelfSender && alias != "all"
	})
	nameCall, referenceOnly := domain.NameCall(trigger.Text, in.SelfNames)
	meaningfulName := !referenceOnly && (nameCall || trailingNameCall(trigger.Text, in.SelfNames))
	ownMention := slices.Contains(trigger.QQ.Mentions, in.SelfSender) && !groupAt && !foreignAt
	referents := foreignAt && !groupAt && meaningfulName && wire.Addressee == "bot"
	if referents {
		in = withoutParticipationReferentMentions(in, index)
	}
	address := observeProtocolAddressee(in)
	self := address != nil && address.Recipient == in.SelfSender
	quote := len(trigger.QQ.Replies) > 0
	quotedEvidence := self && address.Source == "reply" && slices.Contains(wire.Refs, address.Refs[1])
	foreign := foreignAt && !referents || address != nil && !self
	binding, expired := participationBinding(in, index, wire.Refs)

	p := &domain.GroupParticipationResult{
		Status: "complete", Relation: domain.GroupRelationNoResponse, Refs: wire.Refs,
		ReplyPath: wire.ReplyPath, Addressee: wire.Addressee, ResponseNeed: wire.ResponseNeed,
		SemanticRelation: wire.Relation, SemanticControl: domain.ControlIntent(wire.Control),
		MessageState: domain.MessageStateComplete, ForeignMentionsAreReferents: referents,
		TaskScope: "same_request",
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
	if wire.Addressee == "bot" && !foreign && !groupAt && (ownMention || meaningfulName || quotedEvidence || binding != nil) && !in.ObservingHumanAnswer {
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

	humanAnswer := in.ObservingHumanAnswer && slices.ContainsFunc(in.Messages[index+1:], func(m RelationShadowMessage) bool {
		return m.Sender != trigger.Sender && m.Sender != in.SelfSender && m.PlatformMessageID != 0 && slices.Contains(wire.Refs, m.ID)
	})
	switch {
	case foreign || wire.Addressee == "other":
		p.Relation = domain.GroupRelationOther
	case wire.Relation == "closure":
		if wire.Addressee == "bot" && wire.ResponseNeed == "none" && out.Control == domain.ControlNone &&
			binding != nil && !expired && len(wire.Refs) == 3 && !trigger.QQ.Incomplete && !groupAt && !in.ObservingHumanAnswer {
			p.Closure = participationClosureTarget(in, *binding)
			if p.Closure != nil {
				p.CandidateBound, p.CandidateID = true, binding.InteractionID
			}
		}
	case out.Control != domain.ControlNone:
	case (wire.Addressee == "bot" || wire.Addressee == "unknown" && ownMention) && !groupAt && !in.ObservingHumanAnswer:
		switch {
		case wire.ResponseNeed != "needed":
		case trigger.QQ.Incomplete && !ownMention && !meaningfulName:
			out.FailureCode = domain.ReasonParticipationUncertain
		case !ownMention && quote && !quotedEvidence:
			out.FailureCode = domain.ReasonParticipationUncertain
		case !ownMention && !quotedEvidence && !meaningfulName && binding == nil:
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
	case wire.Addressee == "group" && !ownMention && !quote && wire.ResponseNeed == "can_help":
		p.Relation, p.Resolution, p.IncrementalValue = domain.GroupRelationOpen, "unresolved", "useful"
		if humanAnswer {
			p.Resolution = "partial"
		}
		if trigger.QQ.Incomplete {
			p.MessageState, out.MessageState = domain.MessageStateIncomplete, domain.MessageStateIncomplete
		}
	case wire.ResponseNeed == "none" && humanAnswer:
		p.Resolution, out.AlreadyResolved = "resolved", 1
	default:
		if wire.ResponseNeed != "none" {
			out.FailureCode = domain.ReasonParticipationUncertain
		}
	}
	return out
}

func trailingNameCall(text string, names map[string]string) bool {
	text = strings.TrimRightFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) })
	for _, name := range names {
		name = strings.TrimSpace(name)
		before, matched := strings.CutSuffix(strings.ToLower(text), strings.ToLower(name))
		if !matched || name == "" || before == "" {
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
	if in.HistoryGap {
		return nil, false
	}
	all := in
	all.Interactions = slices.Concat(in.Interactions, in.RecentExpired)
	var binding *RelationShadowTurnBinding
	for _, candidate := range all.Interactions {
		for _, turn := range candidate.Turns {
			if !slices.Contains(refs, turn.SourceID) || !slices.Contains(refs, turn.ReplyID) {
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

func parseParticipationMaterial(in RelationShadowInput, raw []byte, out domain.Classification) domain.Classification {
	var wire struct {
		Material   string   `json:"material"`
		Resolution string   `json:"resolution"`
		Refs       []string `json:"refs"`
	}
	if json.Unmarshal(raw, &wire) != nil || len(wire.Refs) > 4 || !relationShadowModelRefsValid(in, RelationShadowModelCandidate{RelationShadowSelection: RelationShadowSelection{Refs: wire.Refs}}) {
		return out
	}
	out.FailureCode = domain.ReasonParticipationUncertain
	if in.WaitingRelation != domain.GroupRelationDirected && in.WaitingRelation != domain.GroupRelationOpen {
		return out
	}
	trigger := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
	if trigger < 0 {
		return out
	}
	delivered, answered := false, false
	var boundSource string
	p := &domain.GroupParticipationResult{Status: "complete", Relation: in.WaitingRelation, Refs: wire.Refs, ForeignMentionsAreReferents: in.waitingForeignMentionsAreReferents}
	for i, m := range in.Messages {
		if !slices.Contains(wire.Refs, m.ID) {
			continue
		}
		if i > trigger {
			delivered = delivered || slices.Contains(in.FollowupIDs, m.ID)
			answered = answered || m.Sender != in.Messages[trigger].Sender && m.Sender != in.SelfSender
		}
	}
	switch {
	case wire.Resolution == "resolved" && answered:
		p.MessageState, p.Resolution = domain.MessageStateComplete, "resolved"
		out.AlreadyResolved = 1
	case wire.Resolution == "resolved", wire.Material == "unknown":
		return out
	case wire.Material == "unrelated", wire.Material == "awaiting":
		p.MessageState = domain.MessageStateIncomplete
	case wire.Material == "delivered" && delivered && wire.Resolution == "unresolved":
		p.MessageState, p.Resolution, p.IncrementalValue = domain.MessageStateComplete, "unresolved", "useful"
		if in.waitingReplyID != 0 {
			turn := participationWaitTurn(in)
			if turn == nil {
				return out
			}
			p.Relation, p.CandidateBound, p.CandidateID = domain.GroupRelationContinuation, true, turn.InteractionID
			p.BoundReplyMessageID = in.waitingReplyID
			boundSource = turn.SourceID
			for _, ref := range []string{turn.SourceID, turn.ReplyID} {
				if !slices.Contains(p.Refs, ref) {
					p.Refs = append(p.Refs, ref)
				}
			}
		}
	default:
		return out
	}
	for _, ref := range p.Refs {
		for _, m := range in.Messages {
			if m.ID == ref && m.PlatformMessageID != 0 {
				p.EvidenceMessageIDs = append(p.EvidenceMessageIDs, m.PlatformMessageID)
				if ref == boundSource {
					p.BoundSourceMessageID = m.PlatformMessageID
				}
				break
			}
		}
	}
	out.Available, out.FailureCode, out.Control = true, "", domain.ControlNone
	out.GroupParticipation, out.MessageState = p, p.MessageState
	return out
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

func participationWaitTurn(in RelationShadowInput) *RelationShadowTurnBinding {
	if in.waitingForeignMentionsAreReferents {
		trigger := slices.IndexFunc(in.Messages, func(m RelationShadowMessage) bool { return m.ID == in.TriggerID })
		if trigger < 0 || in.Messages[trigger].QQ.Incomplete || slices.Contains(in.Messages[trigger].QQ.Mentions, "all") {
			return nil
		}
		in = withoutParticipationReferentMentions(in, trigger)
	}
	for _, m := range in.Messages {
		if m.PlatformMessageID != in.waitingReplyID {
			continue
		}
		for _, candidate := range in.Interactions {
			for _, turn := range candidate.Turns {
				if turn.ReplyID == m.ID {
					_, binding := resolveRelationShadow(in, RelationShadowSelection{Relation: "continue", InteractionID: candidate.ID,
						Refs: []string{in.TriggerID, turn.SourceID, turn.ReplyID}})
					return binding
				}
			}
		}
	}
	return nil
}

// RunGroupParticipation verifies the only semantic result against the authorized input.
// RunGroupParticipation 用已授权的输入验证唯一一次语义判断的输出。
func RunGroupParticipation(in RelationShadowInput, call func() ([]byte, error)) (domain.Classification, error) {
	raw, err := call()
	if err != nil {
		return domain.Unavailable("participation_semantic_unavailable", 0, 0), err
	}
	return ParseGroupParticipation(in, raw), nil
}
