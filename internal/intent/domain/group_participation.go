package domain

import (
	"slices"
	"strings"
	"time"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

const (
	GroupParticipationVersion   = "participation-group.3"
	GroupParticipationFreshness = 90 * time.Second

	GroupRelationContinuation = "same_speaker_continuation"
	GroupRelationDirected     = "directed_to_nagi"
	GroupRelationOther        = "directed_to_other"
	GroupRelationOpen         = "open_group"
	GroupRelationNoResponse   = "no_response"

	ReasonTurnClosed                = "group_turn_closed"
	ReasonOpenGroupReply            = "open_group_reply"
	ReasonWaitHumanAnswer           = "observe_human_answer"
	ReasonWaitUnanswered            = "wait_unanswered"
	ReasonParticipationUncertain    = "participation_ambiguous"
	ReasonParticipationTriggerStale = "participation_trigger_stale"
)

type ReplyPath string

const (
	ReplyPathOrdinary  ReplyPath = "ordinary"
	ReplyPathHistory   ReplyPath = "history_or_memory"
	ReplyPathToolMedia ReplyPath = "tool_or_media"
)

type GroupTurnClosure struct {
	InteractionID                    string
	Version, SourceRowID, ReplyRowID int64
}

type GroupParticipationResult struct {
	Closure              *GroupTurnClosure `json:"closure,omitempty"`
	ReplyPath            ReplyPath         `json:"reply_path,omitempty"`
	Status               string            `json:"status"`
	Relation             string            `json:"relation,omitempty"`
	InitialRelation      string            `json:"initial_relation,omitempty"`
	Correction           string            `json:"correction,omitempty"`
	ExpiredCandidateID   string            `json:"expired_candidate_id,omitempty"`
	ReviewReason         string            `json:"review_reason,omitempty"`
	ReviewOutcome        string            `json:"review_outcome,omitempty"`
	HistoricalReplyID    int64             `json:"historical_reply_id,omitempty"`
	CandidateBound       bool              `json:"candidate_bound,omitempty"`
	CandidateID          string            `json:"candidate_id,omitempty"`
	Refs                 []string          `json:"refs,omitempty"`
	AmbiguityPreference  string            `json:"ambiguity_preference,omitempty"`
	EvidenceMessageIDs   []int64           `json:"evidence_message_ids,omitempty"`
	BoundSourceMessageID int64             `json:"bound_source_message_id,omitempty"`
	BoundReplyMessageID  int64             `json:"bound_reply_message_id,omitempty"`
	ShadowControl        ControlIntent     `json:"-"`
	ShadowDecision       string            `json:"shadow_decision,omitempty"`
	ShadowReason         string            `json:"shadow_reason,omitempty"`
	MessageState         string            `json:"message_state,omitempty"`
	Resolution           string            `json:"resolution,omitempty"`
	IncrementalValue     string            `json:"incremental_value,omitempty"`

	ForeignMentionsAreReferents bool   `json:"foreign_mentions_are_referents,omitempty"`
	Addressee                   string `json:"addressee,omitempty"`
	ResponseNeed                string `json:"response_need,omitempty"`
	RecipientEvidence           string `json:"recipient_evidence,omitempty"`
	CurrentAddress              string `json:"current_address,omitempty"`
	QuoteRole                   string `json:"quote_role,omitempty"`
	RedirectRef                 string `json:"redirect_ref,omitempty"`
	TaskScope                   string `json:"task_scope,omitempty"`
	ProposedCandidateID         string `json:"proposed_candidate_id,omitempty"`
	SameRequestEvidence         bool   `json:"same_request_evidence,omitempty"`
}

// selfAddressed reports whether the stored addressee is this bot.
// The category "nagi" means the bot; a configured call name means the same bot.
// selfAddressed 判断已存储的收话人是不是这台机器人。
// 类别 nagi 表示机器人本人，配置的呼叫名也同样表示。
func selfAddressed(addressee string, in Input) bool {
	if addressee == "nagi" {
		return true
	}
	addressee = strings.TrimSpace(addressee)
	if addressee == "" {
		return false
	}
	if in.BotName != "" && strings.EqualFold(strings.TrimSpace(in.BotName), addressee) {
		return true
	}
	for _, name := range in.CallNames() {
		if strings.EqualFold(strings.TrimSpace(name), addressee) {
			return true
		}
	}
	return false
}

// nativeMentionObligation keeps a reply for a QQ @ of this bot when the model
// already named this bot as the addressee. Task value and a stored no_response
// label do not remove it. Quotes, redirects, and other addressees do not qualify.
// nativeMentionObligation 在模型已把收话人标成这台机器人时，保留对本机器人的 QQ @ 的回应。
// 任务价值和已经记下的无需参与不能取消它。引用、转向和其他收话人不算。
func nativeMentionObligation(in Input, p *GroupParticipationResult) bool {
	if p == nil || !selfAddressed(p.Addressee, in) || p.Closure != nil || p.RedirectRef != "" || p.Relation != GroupRelationNoResponse {
		return false
	}
	if _, foreign := protocolAddress(in, p.ForeignMentionsAreReferents); foreign {
		return false
	}
	mentioned := false
	for _, segment := range in.Task.Segments {
		switch segment.Type {
		case ob.SegAt:
			if segment.Data["qq"] == "all" {
				return false
			}
			if in.Task.BotID > 0 && segment.Data["qq"] == itoa(in.Task.BotID) {
				mentioned = true
			}
		}
	}
	return mentioned
}

func groupParticipation(in Input, cls Classification, meta MetadataSignals) HardRule {
	silent := func(reason string) HardRule {
		return HardRule{RuleID: "R13", Action: DecisionSilent, ReasonCode: reason}
	}
	if cls.FailureCode == ReasonParticipationTriggerStale {
		return silent(ReasonNoResponseNeeded)
	}
	if in.Policy.AllowHistoryRead && len(cls.GroupParticipationHistory) > 0 {
		in.Recent = slices.Concat(in.Recent, cls.GroupParticipationHistory)
	}
	p := cls.GroupParticipation
	referents := cls.Available && p != nil && p.Status == "complete" && p.ForeignMentionsAreReferents &&
		(p.Relation == GroupRelationDirected || p.Relation == GroupRelationContinuation && p.CandidateBound)
	direct, foreign := protocolAddress(in, referents)
	switch {
	case foreign:
		return silent(ReasonFocusOther)
	case meta.Silenced:
		return silent(ReasonSilenced)
	case in.Policy.ReplyMode == scope.ModeMentionOnly && !direct:
		return silent(ReasonNotAddressed)
	}
	if in.Policy.AllowHistoryRead && in.Request != nil && in.Request.OriginJobID == in.Task.JobID {
		fragmentInput := in
		for _, batch := range [][]Message{in.Request.Accumulated, in.Request.Delta} {
			for _, fragment := range batch {
				if fragment.SenderID != in.Task.Message.SenderID {
					continue
				}
				fragmentInput.Task.Segments = fragment.Segments
				if _, foreign := v3Address(fragmentInput); foreign {
					return silent(ReasonFocusOther)
				}
			}
		}
	}
	if !cls.Available || p == nil || p.Status != "complete" {
		if direct && (in.Request == nil || in.Request.OriginJobID != in.Task.JobID || in.Request.ParticipationRelation == "") {
			return HardRule{RuleID: "R08", Action: DecisionReply, ReasonCode: ReasonExplicitMention}
		}
		if cls.FailureCode == ReasonParticipationUncertain {
			return silent(ReasonParticipationUncertain)
		}
		return silent(ReasonClassifierDown)
	}
	// Incremental value and a model "resolved" label only withhold an unsolicited
	// group reply. A waiting request that already received its answer still closes.
	// 增量价值和模型给出的「已解决」只拦住主动插话。
	// 正在等待、且新消息已经给出答案的请求仍然结束。
	resolutionApplies := p.Relation == GroupRelationOpen
	programAnswered := p.Resolution == "resolved" && in.Request != nil && in.Request.OriginJobID == in.Task.JobID && len(in.Request.Delta) > 0
	switch {
	case p.Closure != nil && in.Policy.StoreMessages && in.Policy.AllowHistoryRead:
		return silent(ReasonTurnClosed)
	case p.Relation == GroupRelationOther:
		return silent(ReasonFocusOther)
	case cls.FailureCode == ReasonParticipationUncertain:
		return silent(ReasonParticipationUncertain)
	case programAnswered:
		return silent(RequestReasonResolved)
	case resolutionApplies && (p.Resolution == "resolved" || p.IncrementalValue == "redundant"),
		p.Relation == GroupRelationNoResponse && !nativeMentionObligation(in, p),
		cls.Control != "" && cls.Control != ControlNone:
		return silent(ReasonNoResponseNeeded)
	}
	rule, reason := "R08", ""
	switch {
	case direct:
		reason = ReasonExplicitMention
	case p.Relation == GroupRelationContinuation && p.CandidateBound && p.CandidateID != "" && in.Policy.StoreMessages && in.Policy.AllowHistoryRead:
		rule, reason = "R09", ReasonFocusFollowup
	case p.Relation == GroupRelationDirected:
		if p.Correction == "active_turn_address" && (!in.Policy.StoreMessages || !in.Policy.AllowHistoryRead) {
			return silent(ReasonNoResponseNeeded)
		}
		reason = ReasonSceneDirected
	case p.Relation == GroupRelationOpen:
		switch {
		case !in.Engine.AllowProactive:
			return silent(ReasonProactiveDisabled)
		case proactiveRateExceeded(in):
			return silent(ReasonRateLimited)
		case p.MessageState == MessageStateIncomplete:
			return HardRule{RuleID: "R13", Action: DecisionDefer, ReasonCode: ReasonWaitMerge}
		case p.MessageState == MessageStateComplete && p.IncrementalValue == "useful" && (p.Resolution == "unresolved" || p.Resolution == "partial"):
			if !in.Policy.StoreMessages || !in.Policy.AllowHistoryRead || !in.Policy.PermissionGranted("qq.reply.current") {
				return silent(ReasonNoResponseNeeded)
			}
			if in.Request != nil && in.Request.OriginJobID == in.Task.JobID && in.Request.WaitReason == WaitObserveHumanAnswer {
				return HardRule{RuleID: "R13", Action: DecisionReply, ReasonCode: ReasonWaitUnanswered}
			}
			return HardRule{RuleID: "R13", Action: DecisionDefer, ReasonCode: ReasonWaitHumanAnswer}
		}
	}
	switch {
	case reason == "":
		return silent(ReasonNoResponseNeeded)
	case p.MessageState == MessageStateIncomplete:
		return HardRule{RuleID: "R13", Action: DecisionDefer, ReasonCode: ReasonWaitMerge}
	case p.MessageState == MessageStateComplete:
		return HardRule{RuleID: rule, Action: DecisionReply, ReasonCode: reason}
	default:
		return silent(ReasonNoResponseNeeded)
	}
}
