package domain

import (
	"time"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

// FocusTurn is the confirmed outbound turn selected for this sender and topic.
// FocusTurn 是已确认发给当前发送者、关联当前话题的一轮回复。
type FocusTurn struct {
	// InvitationSourceAt is set by a live receipt lookup only for a verified cross-topic invitation.
	// InvitationSourceAt 仅由实时回执查询为已核验的跨话题邀请设置。
	InvitationSourceAt time.Time `json:"-"`
	InteractionKind    string    `json:",omitempty"`
	ExpectedSlots      []string  `json:",omitempty"`
	ExpiresAt          time.Time `json:",omitzero"`
	HardDeadline       time.Time `json:",omitzero"`
	OutboundID         string    `json:",omitempty"`
	SourceMessageID    int64     `json:",omitempty"`
	OwnerSenderID      int64     `json:",omitempty"`
	TopicID            int64     `json:",omitempty"`
	SourceText         string    `json:",omitempty"`
	Text               string
	SentAt             time.Time
	MessageID          int64
}

// FocusCandidateID names a turn by its original position in the frozen request.
// FocusCandidateID 按冻结请求中的原始位置命名候选回合。
func FocusCandidateID(i int) string { return "f" + itoa(int64(i+1)) }

// BindV3Focus selects only an eligible receipt whose references were verified on this call.
// BindV3Focus 只绑定本次推断已核实引用且仍有效的回执。
func (in *Input) BindV3Focus(cls Classification) {
	if !in.SemanticV3 {
		return
	}
	in.Focus = nil
	r := cls.effectiveV3()
	if !cls.Available || r == nil || !r.FocusEvidenceBound || len(in.FocusCandidates) > 3 {
		return
	}
	for i := range in.FocusCandidates {
		f := &in.FocusCandidates[i]
		if FocusCandidateID(i) == r.Prediction.FocusCandidateID && f.OwnerSenderID > 0 && f.OwnerSenderID == in.Task.Message.SenderID && f.OutboundID != "" {
			in.Focus = f
			if !in.ActiveFocus() {
				in.Focus = nil
			}
			return
		}
	}
}

const (
	ReasonFocusConfirmation = "focus_confirmation_answer"
	ReasonFocusChoice       = "focus_choice_answer"
	ReasonFocusMaterial     = "focus_requested_material"
	ReasonFocusQuestion     = "focus_invited_question"
	ReasonFocusFollowup     = "focus_followup"
	ReasonFocusClosed       = "focus_closed"
	ReasonFocusOther        = "focus_other_recipient"
	ReasonTargetOther       = "target_other_recipient"
)

// ActiveFocus reports whether the turn may be disclosed and used for this decision.
// ActiveFocus 检查本次决策是否获准披露并使用这条焦点回复。
func (in Input) ActiveFocus() bool {
	return in.Policy.Enabled && in.Policy.StoreMessages && in.Policy.AllowHistoryRead && in.Policy.ReplyMode != scopedomain.ModeObserveOnly && in.Policy.ReplyMode != scopedomain.ModeMentionOnly && in.focusActiveAtDecision()
}

func (in Input) focusActiveAtDecision() bool {
	if in.Focus != nil && !in.Focus.HardDeadline.IsZero() {
		return in.focusWithin(10 * time.Minute)
	}
	return in.focusWithin(5 * time.Minute)
}

func (in Input) focusWithin(limit time.Duration) bool {
	if in.Task.Kind != "group" || in.Focus == nil || in.Focus.SentAt.IsZero() {
		return false
	}
	sent, arrived := in.Focus.SentAt, in.Task.Message.CreatedAt
	if (!in.Focus.ExpiresAt.IsZero() && !in.Now.Before(in.Focus.ExpiresAt)) || (!in.Focus.HardDeadline.IsZero() && !in.Now.Before(in.Focus.HardDeadline)) {
		return false
	}
	return !arrived.Before(sent) && !in.Now.Before(arrived) && in.Now.Sub(sent) <= limit
}

func focusBlock(in Input, cls Classification) string {
	if in.Task.Kind != "group" {
		return ""
	}
	active := in.ActiveFocus()
	for _, seg := range in.Task.Segments {
		if seg.Type == ob.SegAt && seg.Data["qq"] != itoa(in.Task.BotID) && (seg.Data["qq"] != "all" || active) {
			return ReasonFocusOther
		}
		if seg.Type == ob.SegReply && !in.verifiedBotQuote(seg.Data["id"]) {
			return ReasonFocusOther
		}
	}
	if active && cls.Available {
		switch cls.FocusRelation {
		case FocusRelationClosure:
			return ReasonFocusClosed
		case FocusRelationOther:
			return ReasonFocusOther
		}
	}
	return ""
}

func (in Input) verifiedBotQuote(id string) bool {
	own := in.ActiveFocus() && in.Focus.MessageID != 0 && id == itoa(in.Focus.MessageID)
	for _, m := range in.Recent {
		if m.MessageID == 0 || itoa(m.MessageID) != id {
			continue
		}
		if !m.IsSelf(in.Task.BotID) {
			return false
		}
		own = true
	}
	return own
}

// FocusContinuation returns the eligible semantic evidence for an implicit reply.
// FocusContinuation 返回满足目标和时效要求的语义接续证据。
func FocusContinuation(in Input, cls Classification) string {
	if !cls.Available || (cls.Target != TargetSelfAgent && cls.Target != TargetGroup) || !in.ActiveFocus() || focusBlock(in, cls) != "" {
		return ""
	}
	switch cls.FocusRelation {
	case FocusRelationConfirmation:
		return ReasonFocusConfirmation
	case FocusRelationChoiceAnswer:
		return ReasonFocusChoice
	case FocusRelationMaterial:
		return ReasonFocusMaterial
	case FocusRelationInvitedQuestion:
		return ReasonFocusQuestion
	case FocusRelationFollowup:
		if cls.Target == TargetSelfAgent && in.focusWithin(90*time.Second) {
			return ReasonFocusFollowup
		}
	}
	return ""
}
