package domain

import (
	"slices"
	"time"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

const (
	GroupParticipationVersion   = "dialogue.7"
	GroupParticipationFreshness = 90 * time.Second
	DialogueVersion             = 7
	verifiedAddressVersion      = 6

	GroupRelationContinuation = "same_speaker_continuation"
	GroupRelationDirected     = "directed_to_nagi"
	GroupRelationOther        = "directed_to_other"
	GroupRelationOpen         = "open_group"
	GroupRelationNoResponse   = "no_response"

	ReasonTurnClosed                = "group_turn_closed"
	ReasonOpenGroupReply            = "open_group_reply"
	ReasonParticipationUncertain    = "participation_ambiguous"
	ReasonParticipationTriggerStale = "participation_trigger_stale"

	AddressDirectName = "direct_name"
	AddressReference  = "reference"
	AddressRedirect   = "redirect"
)

type ReplyPath string

const (
	ReplyPathOrdinary  ReplyPath = "ordinary"
	ReplyPathHistory   ReplyPath = "history_or_memory"
	ReplyPathToolMedia ReplyPath = "tool_or_media"
)

type GroupTurnBinding struct {
	InteractionID                    string
	Version, SourceRowID, ReplyRowID int64
}

type GroupTurnClosure = GroupTurnBinding

type GroupNameAddress struct {
	Name          string `json:"name,omitempty"`
	Position      string `json:"position,omitempty"`
	Reason        string `json:"reason,omitempty"`
	GroupQuestion bool   `json:"group_question,omitempty"`
	Weak          bool   `json:"weak,omitempty"`
}

const (
	ParticipationRequired = "required"
	ParticipationOptional = "optional"
	ParticipationSilent   = "silent"
	SocialListening       = "listen"
)

type GroupParticipationResult struct {
	VerifiedDirectAddress bool                   `json:"verified_direct_address,omitempty"`
	SubjectResolution     SubjectResolution      `json:"subject_resolution,omitempty"`
	MemorySubjects        []MemorySubject        `json:"memory_subjects,omitempty"`
	MentionRoles          map[string]MentionRole `json:"mention_roles,omitempty"`
	Action                string                 `json:"action,omitempty"`
	PreviousTaskEffect    PreviousTaskEffect     `json:"previous_task_effect,omitzero"`
	TaskMaterials         []ReplyMaterial        `json:"task_materials,omitempty"`
	TaskEffectTarget      *GroupTurnBinding      `json:"task_effect_target,omitempty"`
	InformationNeeds      []string               `json:"information_needs,omitempty"`
	CapabilityNeeds       []string               `json:"capability_needs,omitempty"`
	SocialIntent          string                 `json:"social_intent,omitempty"`
	MemoryAction          string                 `json:"memory_action,omitempty"`
	Participation         string                 `json:"participation,omitempty"`

	Closure              *GroupTurnBinding `json:"closure,omitempty"`
	Binding              *GroupTurnBinding `json:"binding,omitempty"`
	ConversationBinding  *GroupTurnBinding `json:"conversation_binding,omitempty"`
	ConversationExit     *GroupTurnBinding `json:"conversation_exit,omitempty"`
	ConversationRestart  bool              `json:"conversation_restart,omitempty"`
	DialogueVersion      int               `json:"dialogue_version,omitempty"`
	ReplyPath            ReplyPath         `json:"reply_path,omitempty"`
	Status               string            `json:"status"`
	Relation             string            `json:"relation,omitempty"`
	ExpiredCandidateID   string            `json:"expired_candidate_id,omitempty"`
	HistoricalReplyID    int64             `json:"historical_reply_id,omitempty"`
	CandidateBound       bool              `json:"candidate_bound,omitempty"`
	PendingRequestBound  bool              `json:"pending_request_bound,omitempty"`
	CandidateID          string            `json:"candidate_id,omitempty"`
	Refs                 []string          `json:"refs,omitempty"`
	EvidenceMessageIDs   []int64           `json:"evidence_message_ids,omitempty"`
	BoundSourceMessageID int64             `json:"bound_source_message_id,omitempty"`
	BoundReplyMessageID  int64             `json:"bound_reply_message_id,omitempty"`
	ShadowControl        ControlIntent     `json:"-"`
	ShadowDecision       string            `json:"shadow_decision,omitempty"`
	ShadowReason         string            `json:"shadow_reason,omitempty"`
	MessageState         string            `json:"message_state,omitempty"`
	Resolution           string            `json:"resolution,omitempty"`
	IncrementalValue     string            `json:"incremental_value,omitempty"`

	ForeignMentionsAreReferents bool          `json:"foreign_mentions_are_referents,omitempty"`
	Addressee                   string        `json:"addressee,omitempty"`
	ModelAddressee              string        `json:"model_addressee,omitempty"`
	NamePosition                string        `json:"name_position,omitempty"`
	AddressReason               string        `json:"address_reason,omitempty"`
	MatchedName                 string        `json:"matched_name,omitempty"`
	ResponseNeed                string        `json:"response_need,omitempty"`
	SemanticRelation            string        `json:"semantic_relation,omitempty"`
	SemanticControl             ControlIntent `json:"semantic_control,omitempty"`
	TaskScope                   string        `json:"task_scope,omitempty"`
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
	referents := in.Policy.ReplyMode == scope.ModeIntentBased && cls.Available && p != nil && p.Status == "complete" && p.ForeignMentionsAreReferents &&
		(p.Relation == GroupRelationDirected || p.Relation == GroupRelationContinuation && p.CandidateBound)
	direct, foreign := protocolAddress(in, referents)
	if !cls.Available && cls.FailureCode != ReasonParticipationUncertain && in.Policy.ReplyMode == scope.ModeIntentBased {
		if meta.UnsafeAddressFallback || slices.ContainsFunc(in.Task.Segments, func(s ob.Segment) bool { return s.Type == ob.SegAt && s.Data["qq"] == "all" }) {
			return silent(ReasonFocusOther)
		}
	}
	if cls.Available && p != nil && p.Status == "complete" &&
		(p.VerifiedDirectAddress || p.AddressReason == AddressDirectName && p.DialogueVersion < verifiedAddressVersion) &&
		p.Addressee == "bot" && in.Policy.ReplyMode == scope.ModeIntentBased &&
		!slices.ContainsFunc(in.Task.Segments, func(s ob.Segment) bool { return s.Type == ob.SegAt && s.Data["qq"] == "all" }) {
		foreign = false
	}
	switch {
	case foreign:
		if cls.Available && p != nil && p.Status == "complete" && (p.Action == "uncertain" || cls.FailureCode == ReasonParticipationUncertain) {
			return silent(ReasonParticipationUncertain)
		}
		return silent(ReasonFocusOther)
	case meta.Silenced:
		return silent(ReasonSilenced)
	case in.Policy.ReplyMode == scope.ModeMentionOnly && !direct:
		return silent(ReasonNotAddressed)
	}
	if !cls.Available || p == nil || p.Status != "complete" {
		if direct {
			return HardRule{RuleID: "R08", Action: DecisionReply, ReasonCode: ReasonExplicitMention}
		}
		if cls.FailureCode == ReasonParticipationUncertain {
			return silent(ReasonParticipationUncertain)
		}
		return silent(ReasonClassifierDown)
	}
	switch {
	case p.Closure != nil && p.Participation == ParticipationSilent && in.Policy.StoreMessages && in.Policy.AllowHistoryRead:
		return silent(ReasonTurnClosed)
	case p.Relation == GroupRelationOther:
		return silent(ReasonFocusOther)
	case p.SubjectResolution == SubjectAmbiguous && p.Addressee != "bot":
		return silent(ReasonNoResponseNeeded)
	case cls.FailureCode == ReasonParticipationUncertain:
		return silent(ReasonParticipationUncertain)
	case p.Relation == GroupRelationOpen && (p.Resolution == "resolved" || p.IncrementalValue == "redundant"),
		p.Relation == GroupRelationNoResponse,
		cls.Control != "" && cls.Control != ControlNone:
		return silent(ReasonNoResponseNeeded)
	}
	rule, reason := "R08", ""
	switch {
	case direct && (p.Relation == GroupRelationDirected || p.Relation == GroupRelationContinuation):
		reason = ReasonExplicitMention
	case p.Relation == GroupRelationContinuation && p.CandidateBound && p.CandidateID != "" && in.Policy.StoreMessages && in.Policy.AllowHistoryRead:
		rule, reason = "R09", ReasonFocusFollowup
	case p.Relation == GroupRelationDirected:
		reason = ReasonSceneDirected
		if meta.LocalReason == ReasonDirectNameCall && p.VerifiedDirectAddress {
			reason = ReasonDirectNameCall
		}

	case p.Relation == GroupRelationOpen:
		switch {
		case !in.Engine.AllowProactive || !in.Policy.AllowProactive:
			return silent(ReasonProactiveDisabled)
		case !in.Activity.Known || proactiveRateExceeded(in):
			return silent(ReasonRateLimited)
		case !in.Policy.StoreMessages || !in.Policy.AllowHistoryRead || !in.Policy.PermissionGranted("qq.reply.current"):
			return silent(ReasonNoResponseNeeded)
		case p.DialogueVersion >= verifiedAddressVersion && !proactiveRequestAllowed(in, p):
			return silent(ReasonNoResponseNeeded)
		case p.MessageState == MessageStateComplete && p.IncrementalValue == "useful" && (p.Resolution == "unresolved" || p.Resolution == "partial"):
			return HardRule{RuleID: "R13", Action: DecisionReply, ReasonCode: ReasonOpenGroupReply}
		}
	}
	if reason == "" {
		return silent(ReasonNoResponseNeeded)
	}
	return HardRule{RuleID: rule, Action: DecisionReply, ReasonCode: reason}
}

func proactiveRequestAllowed(in Input, p *GroupParticipationResult) bool {
	if p.Participation != ParticipationOptional || p.MemoryAction == "remember" || p.MemoryAction == "correct" {
		return false
	}
	plan := PlanReply(DecisionReply, p)
	if !plan.ProactiveReadsAllowed(in.Policy, in.Task.TargetID, in.Task.Message.SenderID) {
		return false
	}
	segments := in.Task.Segments
	if len(segments) == 0 {
		segments = in.Task.Message.Segments
	}
	count := 0
	for _, segment := range segments {
		switch segment.Type {
		case ob.SegImage, ob.SegRecord:
			count++
		case ob.SegAt, ob.SegReply, ob.SegText:
		default:
			return false
		}
	}
	if count > 0 && (len(plan.InformationNeeds) > 0 || in.IntentImage != nil && (in.IntentImage.Requests > 0 || in.IntentImage.UnknownRequests > 0) && plan.NeedsCapability("tool")) {
		return false
	}
	return count == 0 && !plan.NeedsCapability("media") || count == 1 && p.SocialIntent != "playful" && in.Policy.AllowsProactiveRead(in.Task.TargetID, "media")
}
