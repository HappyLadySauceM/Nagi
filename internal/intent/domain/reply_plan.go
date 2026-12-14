package domain

import (
	"slices"
	"strings"
)

const (
	ReplyStyleCompleteTask   = "complete_task"
	ReplyStyleClarify        = "clarify"
	ReplyStyleAnswerQuestion = "answer_question"
	ReplyStyleAcknowledge    = "acknowledge"
	ReplyStyleListen         = "listen"
	ReplyStyleEmpathize      = "empathize"
	ReplyStyleCasualChat     = "casual_chat"
	ReplyStyleAdmitUnknown   = "admit_unknown"
)

type ReplyMaterial struct {
	RowID, MessageID, SenderID int64
	Role                       string
}

type SubjectResolution string
type SubjectEvidenceKind string
type MentionRole string

const (
	SubjectResolved  SubjectResolution = "resolved"
	SubjectAmbiguous SubjectResolution = "ambiguous"
	SubjectNone      SubjectResolution = "none"

	SubjectMention      SubjectEvidenceKind = "mention"
	SubjectQuote        SubjectEvidenceKind = "quote"
	SubjectContinuation SubjectEvidenceKind = "continuation"
	SubjectSelf         SubjectEvidenceKind = "self"

	MentionAddressee MentionRole = "addressee"
	MentionReferent  MentionRole = "referent"
	MentionBoth      MentionRole = "both"
	MentionUncertain MentionRole = "uncertain"
)

// MemorySubject identifies a person through verified source evidence. A continuation retains the original evidence.
// MemorySubject 由核验过的消息证据确定人物。延续同一任务时保留原证据。
type MemorySubject struct {
	UserID                   int64
	Alias                    string
	EvidenceRowID            int64
	EvidenceMessageID        int64
	EvidenceTriggerRowID     int64
	EvidenceTriggerMessageID int64
	EvidenceKind             SubjectEvidenceKind
	OriginalEvidenceKind     SubjectEvidenceKind
	Role                     MentionRole
	Category                 string
}

type ReplyNeeds struct {
	SubjectResolution SubjectResolution `json:"subject_resolution,omitempty"`
	MemorySubjects    []MemorySubject   `json:"memory_subjects,omitempty"`
	InformationNeeds  []string          `json:"information_needs,omitempty"`
	CapabilityNeeds   []string          `json:"capability_needs,omitempty"`
}

type ReplyPlan struct {
	SubjectResolution                            SubjectResolution
	MemorySubjects                               []MemorySubject
	Participation, ReplyStyle, Action, Addressee string
	SocialIntent                                 string
	Binding                                      *GroupTurnBinding
	InformationNeeds, CapabilityNeeds            []string
	TaskMaterials, Supplements, HistoryMaterials []ReplyMaterial
	PolicyVersion, TemplateVersion               int64
}

func (p *ReplyPlan) NeedsInformation(need string) bool {
	return p != nil && slices.Contains(p.InformationNeeds, need)
}

func (p *ReplyPlan) NeedsCapability(need string) bool {
	return p != nil && slices.Contains(p.CapabilityNeeds, need)
}

func (p *ReplyPlan) Path() ReplyPath {
	switch {
	case p.NeedsInformation("history"), p.NeedsInformation("personal_memory"), p.NeedsInformation("group_memory"):
		return ReplyPathHistory
	case p.NeedsCapability("tool"), p.NeedsCapability("media"):
		return ReplyPathToolMedia
	default:
		return ReplyPathOrdinary
	}
}

// PlanReply projects accepted participation and verified task references into generation instructions.
// PlanReply 将已采纳的参与决策及已核对的任务引用转换为生成指示。
func PlanReply(decision Decision, result *GroupParticipationResult) *ReplyPlan {
	plan := &ReplyPlan{Participation: ParticipationSilent, ReplyStyle: ReplyStyleAnswerQuestion}
	if decision == DecisionReply {
		plan.Participation = ParticipationRequired
	}
	if result == nil || result.Status != "complete" {
		return plan
	}
	if decision == DecisionReply && result.Participation == ParticipationOptional {
		plan.Participation = ParticipationOptional
	}
	plan.Action, _, _ = strings.Cut(result.Action, "@")
	plan.Addressee, plan.SocialIntent = result.Addressee, result.SocialIntent
	if decision == DecisionReply {
		plan.SubjectResolution = result.SubjectResolution
		if result.SubjectResolution == SubjectResolved {
			plan.MemorySubjects = slices.Clone(result.MemorySubjects)
		}
	} else {
		plan.SubjectResolution = SubjectNone
	}
	plan.InformationNeeds = slices.Clone(result.InformationNeeds)
	plan.CapabilityNeeds = slices.Clone(result.CapabilityNeeds)
	if result.CandidateBound && result.TaskScope != "new_request" {
		if result.Binding != nil {
			binding := *result.Binding
			plan.Binding = &binding
		}
	}
	if plan.Participation == ParticipationOptional || result.CandidateBound && result.TaskScope != "new_request" {
		plan.TaskMaterials = slices.Clone(result.TaskMaterials)
	}
	switch {
	case result.SubjectResolution == SubjectAmbiguous || result.MessageState == MessageStateIncomplete:
		plan.ReplyStyle = ReplyStyleClarify
	case plan.Action == "direct_social" && result.SocialIntent == SocialListening:
		plan.ReplyStyle = ReplyStyleListen
	case plan.Action == "direct_social" && result.SocialIntent == "comfort":
		plan.ReplyStyle = ReplyStyleEmpathize
	case plan.Action == "ack":
		plan.ReplyStyle = ReplyStyleAcknowledge
	case plan.SocialTurn() || plan.Participation == ParticipationOptional && plan.SocialIntent == "playful":
		plan.ReplyStyle = ReplyStyleCasualChat
	case plan.Action == "answer" || plan.Action == "revise":
		plan.ReplyStyle = ReplyStyleCompleteTask
	}
	return plan
}

// SocialTurn reports whether this reply is a social exchange with the current speaker.
// SocialTurn 判断本轮是否在与当前发言者进行社交交流。
func (p *ReplyPlan) SocialTurn() bool {
	return p != nil && (p.Action == "direct_social" || p.Action == "social_return")
}
