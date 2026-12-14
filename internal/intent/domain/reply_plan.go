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

type ReplyNeeds struct {
	InformationNeeds []string `json:"information_needs,omitempty"`
	CapabilityNeeds  []string `json:"capability_needs,omitempty"`
}

type ReplyPlan struct {
	Participation, ReplyStyle, Action, Addressee string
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
	plan.Addressee = result.Addressee
	plan.InformationNeeds = slices.Clone(result.InformationNeeds)
	plan.CapabilityNeeds = slices.Clone(result.CapabilityNeeds)
	if result.CandidateBound && result.TaskScope != "new_request" {
		if result.Binding != nil {
			binding := *result.Binding
			plan.Binding = &binding
		}
		plan.TaskMaterials = slices.Clone(result.TaskMaterials)
	}
	switch {
	case result.MessageState == MessageStateIncomplete:
		plan.ReplyStyle = ReplyStyleClarify
	case result.SocialIntent == "listen":
		plan.ReplyStyle = ReplyStyleListen
	case result.SocialIntent == "comfort":
		plan.ReplyStyle = ReplyStyleEmpathize
	case plan.Action == "ack":
		plan.ReplyStyle = ReplyStyleAcknowledge
	case plan.Action == "direct_social" || plan.Action == "social_return":
		plan.ReplyStyle = ReplyStyleCasualChat
	case plan.Action == "answer" || plan.Action == "revise":
		plan.ReplyStyle = ReplyStyleCompleteTask
	}
	return plan
}
