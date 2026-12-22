package domain

import (
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	"slices"
	"strconv"
	"strings"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

// ReplyParticipantIDs selects people from the trigger and already-authorized reply evidence.
// ReplyParticipantIDs 从触发消息及已获授权的回复证据中选择人物。
func ReplyParticipantIDs(task Task, history []Message) []int64 {
	var ids []int64
	add := func(id int64) {
		if id > 0 && id != task.BotID && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	add(task.Message.SenderID)
	if task.Kind != "group" {
		return ids
	}
	for _, segment := range task.Segments {
		if segment.Type == ob.SegAt {
			id, _ := strconv.ParseInt(segment.Data["qq"], 10, 64)
			add(id)
		}
	}
	for _, msg := range history {
		if verifiedReplyQuote(task, history, msg) {
			add(msg.SenderID)
		}
	}
	if plan := task.ReplyPlan; plan != nil && plan.Binding != nil {
		for _, subject := range plan.MemorySubjects {
			if subject.EvidenceKind == SubjectContinuation && subject.EvidenceRowID > 0 && subject.EvidenceTriggerRowID > 0 {
				add(subject.UserID)
			}
		}
	}
	return ids
}

func ReplyParticipantSource(task Task, history []Message, userID int64) string {
	if userID == task.Message.SenderID {
		return "speaker"
	}
	for _, segment := range task.Segments {
		if segment.Type == ob.SegAt && segment.Data["qq"] == strconv.FormatInt(userID, 10) {
			return string(SubjectMention)
		}
	}
	for _, msg := range history {
		if msg.SenderID == userID && verifiedReplyQuote(task, history, msg) {
			return string(SubjectQuote)
		}
	}
	return string(SubjectContinuation)
}

func verifiedReplyQuote(task Task, history []Message, msg Message) bool {
	return task.QuotesMessage(msg.MessageID) && msg.RowID > 0 && msg.RowID < task.Message.RowID &&
		!msg.CreatedAt.After(task.Message.CreatedAt) && !slices.ContainsFunc(history, func(other Message) bool {
		return other.RowID != msg.RowID && other.MessageID == msg.MessageID
	})
}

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
	ReadOnlyFallback                             bool    `json:",omitempty"`
	DigestID                                     string  `json:"-"`
	DigestRevision                               int64   `json:"-"`
	DigestText                                   string  `json:"-"`
	DigestTokens                                 int     `json:"-"`
	TopicEvidence                                []int64 `json:"-"`
	SubjectResolution                            SubjectResolution
	MemorySubjects                               []MemorySubject
	Participation, ReplyStyle, Action, Addressee string
	SocialIntent                                 string
	Binding                                      *GroupTurnBinding
	InformationNeeds, CapabilityNeeds            []string
	TaskMaterials, Supplements, HistoryMaterials []ReplyMaterial
	ProactiveVersion                             int64
	PolicyVersion, TemplateVersion               int64
}

func (p *ReplyPlan) NeedsInformation(need string) bool {
	return p != nil && slices.Contains(p.InformationNeeds, need)
}

func (p *ReplyPlan) NeedsCapability(need string) bool {
	return p != nil && slices.Contains(p.CapabilityNeeds, need)
}

// MayRequestResources treats a verified task context as supplied material, never as a grant.
// MayRequestResources 将任务上下文视为已提供的材料，实际读取仍需独立授权。
func (p *ReplyPlan) MayRequestResources() bool {
	if p == nil || p.Participation != ParticipationRequired || p.SocialTurn() || p.SubjectResolution == SubjectAmbiguous || len(p.MemorySubjects) > 0 || len(p.CapabilityNeeds) > 0 {
		return false
	}
	if p.ReplyStyle != ReplyStyleAnswerQuestion && p.ReplyStyle != ReplyStyleCompleteTask {
		return false
	}
	return !slices.ContainsFunc(p.InformationNeeds, func(need string) bool { return need != "task_context" })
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
	if plan.Participation == ParticipationOptional || result.CandidateBound && result.TaskScope != "new_request" ||
		plan.Action == "direct_social" && len(result.TaskMaterials) == 1 && result.TaskMaterials[0].Role == "image_reaction" {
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

// ProactiveReadsAllowed requires independent grants for each requested source.
// ProactiveReadsAllowed 逐项核验主动取材的独立授权。
func (p *ReplyPlan) ProactiveReadsAllowed(policy scope.Policy, target, speaker int64) bool {
	if p.Participation != ParticipationOptional || p.SubjectResolution == SubjectAmbiguous {
		return false
	}
	if len(p.InformationNeeds)+len(p.CapabilityNeeds) > 2 || p.NeedsCapability("tool") && len(p.InformationNeeds) != 0 ||
		p.NeedsInformation("personal_memory") && len(p.InformationNeeds)+len(p.CapabilityNeeds) != 1 ||
		len(p.MemorySubjects) > 0 && !p.NeedsInformation("personal_memory") {
		return false
	}
	if len(p.InformationNeeds)+len(p.CapabilityNeeds) == 0 {
		return true
	}
	if p.SocialIntent != "open_help" && p.SocialIntent != "open_help_partial" && p.SocialIntent != "open_lookup" {
		return false
	}
	for _, need := range p.InformationNeeds {
		switch need {
		case "history", "group_memory":
		case "personal_memory":
			if p.SubjectResolution != SubjectResolved || len(p.MemorySubjects) != 1 || slices.ContainsFunc(p.MemorySubjects, func(subject MemorySubject) bool {
				return subject.UserID <= 0 || subject.UserID == speaker || subject.EvidenceKind != SubjectMention && subject.EvidenceKind != SubjectQuote
			}) {
				return false
			}
		default:
			return false
		}
		if !policy.AllowsProactiveRead(target, need) {
			return false
		}
	}
	for _, need := range p.CapabilityNeeds {
		switch need {
		case "tool":
			need = "web.search"
		case "media":
		default:
			return false
		}
		if !policy.AllowsProactiveRead(target, need) {
			return false
		}
	}
	return true
}
