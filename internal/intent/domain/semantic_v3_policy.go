package domain

import (
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

const v3ParticipationVersion = "participation-v3.2"

func usesV3Participation(in Input, cls Classification) bool {
	return in.Task.Kind == "group" && (in.SemanticV3 || cls.SemanticV3 != nil)
}

// v3Address checks every protocol recipient. An unverified quote cannot establish a direct obligation.
// v3Address 核对全部协议收件人，未核实归属的引用不能构成直接回应义务。
func v3Address(in Input) (direct, foreign bool) {
	return protocolAddress(in, false)
}

func protocolAddress(in Input, foreignMentionsAreReferents bool) (direct, foreign bool) {
	for _, s := range in.Task.Segments {
		switch s.Type {
		case ob.SegAt:
			if s.Data["qq"] == "all" {
				if in.MentionsBot() {
					return false, true
				}
				continue
			}
			if in.Task.BotID <= 0 || s.Data["qq"] != itoa(in.Task.BotID) {
				if foreignMentionsAreReferents {
					continue
				}
				return false, true
			}
			direct = true
		case ob.SegReply:
			id := s.Data["id"]
			own := in.ActiveFocus() && in.Focus.OutboundID != "" && in.Focus.MessageID != 0 && id == itoa(in.Focus.MessageID)
			if in.Policy.AllowHistoryRead {
				for _, m := range in.Recent {
					if m.MessageID != 0 && id == itoa(m.MessageID) && in.Task.BotID > 0 && m.SenderID == in.Task.BotID {
						own = true
						break
					}
				}
			}
			if !own {
				return false, true
			}
			direct = true
		}
	}
	return direct, false
}

func v3FocusReason(in Input, r *SemanticV3Result) string {
	p := r.Prediction
	if !r.FocusEvidenceBound || p.FocusCandidateID == "" || !in.ActiveFocus() || in.Focus.OutboundID == "" ||
		in.Focus.OwnerSenderID <= 0 || in.Focus.OwnerSenderID != in.Task.Message.SenderID {
		return ""
	}
	if p.ResponseNeed != "required" || (p.TopicRelation != "same_topic" && p.TopicRelation != "new_topic_same_addressee") {
		return ""
	}
	if p.Target != TargetSelfAgent && !(p.Target == TargetGroup && p.PrimaryScene == "B01") {
		return ""
	}
	switch p.FocusRelation {
	case FocusRelationChoiceAnswer:
		if p.SpeechAct == "answer" {
			return ReasonFocusChoice
		}
	case FocusRelationConfirmation:
		if p.SpeechAct == "confirmation" || p.SpeechAct == "answer" {
			return ReasonFocusConfirmation
		}
	case FocusRelationMaterial:
		if p.SpeechAct == "material" || p.SpeechAct == "answer" {
			return ReasonFocusMaterial
		}
	case FocusRelationInvitedQuestion:
		if p.SpeechAct == "question" || p.SpeechAct == "request" {
			return ReasonFocusQuestion
		}
	case FocusRelationFollowup:
		if p.SpeechAct == "question" || p.SpeechAct == "request" || p.SpeechAct == "correction" {
			return ReasonFocusFollowup
		}
	}
	return ""
}

func v3Participation(in Input, cls Classification, meta MetadataSignals) HardRule {
	silent := func(reason string) HardRule {
		return HardRule{RuleID: "R13", Action: DecisionSilent, ReasonCode: reason}
	}
	direct, foreign := v3Address(in)
	if foreign {
		return silent(ReasonFocusOther)
	}
	if meta.Silenced {
		return silent(ReasonSilenced)
	}
	if in.Policy.ReplyMode == scope.ModeMentionOnly && !direct {
		return silent(ReasonNotAddressed)
	}
	r := cls.effectiveV3()
	if r == nil || r.Status != "complete" && r.Status != "partial" {
		if direct {
			return HardRule{RuleID: "R08", Action: DecisionReply, ReasonCode: ReasonExplicitMention}
		}
		return silent(ReasonClassifierDown)
	}
	p := r.Prediction
	request := p.SpeechAct == "question" || p.SpeechAct == "request"
	if p.Target == TargetNone || !direct && p.Target == TargetHuman {
		return silent(ReasonNotAddressed)
	}
	if p.Control != "" && p.Control != ControlNone || p.SpeechAct == "control" ||
		p.ResponseNeed == "none" || p.SpeechAct == "social_ack" ||
		p.Resolution == "resolved" || p.IncrementalValue == "redundant" ||
		p.FocusRelation == FocusRelationClosure && !request {
		return silent(ReasonNoResponseNeeded)
	}
	if p.FocusRelation == FocusRelationOther {
		return silent(ReasonFocusOther)
	}
	focusReason := v3FocusReason(in, r)
	reason, rule := "", "R08"
	switch {
	case direct:
		reason = ReasonExplicitMention
	case !in.Policy.StoreMessages:
		return silent(ReasonNotAddressed)
	case focusReason != "":
		reason, rule = focusReason, "R09"
	case r.Status == "complete" && cls.Available && r.TriggerEvidenceBound && p.Target == TargetSelfAgent && p.ResponseNeed == "required" && request &&
		p.MessageState == MessageStateComplete && p.FocusRelation == FocusRelationNone && p.FocusCandidateID == "" && p.Control == ControlNone &&
		(p.Resolution == "unresolved" || p.Resolution == "partial"):
		reason = ReasonSceneDirected
	case p.Target == TargetSelfAgent && p.ResponseNeed == "required" && request && (cls.Class() == SceneClassA || p.FocusRelation == FocusRelationClosure) && len(p.EvidenceMessageIDs) > 0:
		reason = ReasonSceneDirected
	}
	if reason != "" {
		if p.MessageState == MessageStateIncomplete || p.MessageState == "" {
			return HardRule{RuleID: "R13", Action: DecisionDefer, ReasonCode: ReasonWaitMerge}
		}
		return HardRule{RuleID: rule, Action: DecisionReply, ReasonCode: reason}
	}
	if !in.Engine.AllowProactive {
		return silent(ReasonProactiveDisabled)
	}
	openNeed := request || cls.Class() == SceneClassF && p.SpeechAct == "correction"
	if r.Status != "complete" || !cls.Available || !cls.Proactive() || p.Target != TargetGroup || p.FocusRelation != FocusRelationNone ||
		!openNeed || p.MessageState != MessageStateComplete || (p.ResponseNeed != "required" && p.ResponseNeed != "optional") ||
		(p.Resolution != "unresolved" && p.Resolution != "partial") || p.IncrementalValue != "useful" || len(p.EvidenceMessageIDs) == 0 {
		return silent(ReasonNoResponseNeeded)
	}
	return HardRule{RuleID: "R13", Action: DecisionSilent}
}

// scoreV3Proactive maps eligible open needs to the configured thresholds after semantic adjustments.
// scoreV3Proactive 用结构化语义调整合格开放需求的分项，再应用配置阈值。
func scoreV3Proactive(in Input, cls Classification) (ScoreBreakdown, Decision, string) {
	scene, _ := SceneByID(cls.PrimaryScene)
	p := cls.SemanticV3.Prediction
	b := ScoreBreakdown{PolicyVersion: v3ParticipationVersion, Addressing: scene.A, Intent: scene.I, Context: scene.C, Value: scene.V, Penalty: scene.P}
	if p.ResponseNeed == "required" {
		b.Intent += 5
		b.Reasons = append(b.Reasons, "required_need")
	}
	if p.Resolution == "partial" {
		b.Value -= 5
		b.Reasons = append(b.Reasons, "partially_resolved")
	}
	if p.IncrementalValue == "useful" {
		b.Value += 5
		b.Reasons = append(b.Reasons, "incremental_value")
	}
	if recentProactivePenalty(in) {
		b.Penalty += 15
		b.Reasons = append(b.Reasons, ScenePenaltyRate)
	}
	b.Addressing = min(40, max(0, b.Addressing))
	b.Intent = min(25, max(0, b.Intent))
	b.Context = min(15, max(0, b.Context))
	b.Value = min(20, max(0, b.Value))
	b.Penalty = clampScore(b.Penalty)
	b.Total = clampScore(b.Addressing + b.Intent + b.Context + b.Value - b.Penalty)
	decision, reason := mapScoreToDecision(in, cls, MetadataSignals{}, false, b)
	if decision == DecisionReply && (p.Confidence == nil || *p.Confidence < 0.5) {
		b.Reasons = append(b.Reasons, "low_scene_confidence")
		return b, DecisionDefer, ReasonWaitLowConfidence
	}
	return b, decision, reason
}
