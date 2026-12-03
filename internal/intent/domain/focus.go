package domain

import (
	"time"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

// FocusTurn is the confirmed outbound turn selected for this sender and topic.
// FocusTurn 是已确认发给当前发送者、关联当前话题的一轮回复。
type FocusTurn struct {
	SourceText string `json:",omitempty"`
	Text       string
	SentAt     time.Time
	MessageID  int64
}

const (
	ReasonFocusConfirmation = "focus_confirmation_answer"
	ReasonFocusChoice       = "focus_choice_answer"
	ReasonFocusMaterial     = "focus_requested_material"
	ReasonFocusQuestion     = "focus_invited_question"
	ReasonFocusFollowup     = "focus_followup"
	ReasonFocusClosed       = "focus_closed"
	ReasonFocusOther        = "focus_other_recipient"
)

// ActiveFocus reports whether the turn may be disclosed and used for this decision.
// ActiveFocus 检查本次决策是否获准披露并使用这条焦点回复。
func (in Input) ActiveFocus() bool {
	return in.Policy.Enabled && in.Policy.StoreMessages && in.Policy.AllowHistoryRead && in.Policy.ReplyMode != scopedomain.ModeObserveOnly && in.Policy.ReplyMode != scopedomain.ModeMentionOnly && in.focusWithin(5*time.Minute)
}

func (in Input) focusWithin(limit time.Duration) bool {
	if in.Task.Kind != "group" || in.Focus == nil || in.Focus.SentAt.IsZero() {
		return false
	}
	sent, arrived := in.Focus.SentAt, in.Task.Message.CreatedAt
	return !arrived.Before(sent) && !in.Now.Before(arrived) && in.Now.Sub(sent) <= limit
}

func focusBlock(in Input, cls Classification) string {
	if in.Task.Kind != "group" {
		return ""
	}
	active := in.ActiveFocus()
	for _, seg := range in.Task.Segments {
		if active && seg.Type == ob.SegAt && seg.Data["qq"] == "all" {
			return ReasonFocusOther
		}
		other := seg.Type == ob.SegAt && seg.Data["qq"] != "all" && seg.Data["qq"] != itoa(in.Task.BotID) && !(cls.Available && cls.PrimaryScene == "J02" && cls.Target == TargetSelfAgent && in.MentionsBot())
		if seg.Type == ob.SegReply && !(active && in.Focus.MessageID != 0 && seg.Data["id"] == itoa(in.Focus.MessageID)) {
			other = active && !in.RepliesToBot()
			for _, msg := range in.Recent {
				if !msg.IsBot && msg.MessageID != 0 && itoa(msg.MessageID) == seg.Data["id"] {
					other = true
					break
				}
			}
		}
		if other {
			if !active && cls.Class() == SceneClassD {
				return ReasonNoResponseNeeded
			}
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
