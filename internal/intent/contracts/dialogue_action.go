package contracts

import (
	"slices"
	"strings"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

type DialogueAction struct {
	Action                string   `json:"action"`
	Participation         string   `json:"participation,omitempty"`
	PreviousTaskEffect    string   `json:"previous_task_effect,omitempty"`
	TaskEffectTargetBound bool     `json:"task_effect_target_bound"`
	InformationNeeds      []string `json:"information_needs,omitempty"`
	CapabilityNeeds       []string `json:"capability_needs,omitempty"`
	SocialIntent          string   `json:"social_intent,omitempty"`
	MemoryAction          string   `json:"memory_action,omitempty"`
}

// ProjectDialogueAction exposes the accepted action without internal binding identifiers.
// ProjectDialogueAction 返回已采纳的动作，省去内部绑定标识。
func ProjectDialogueAction(result *domain.GroupParticipationResult) *DialogueAction {
	if result == nil || result.Action == "" {
		return nil
	}
	action, _, _ := strings.Cut(result.Action, "@")
	return &DialogueAction{
		Action: action, Participation: result.Participation,
		PreviousTaskEffect: result.PreviousTaskEffect.Effect, TaskEffectTargetBound: result.TaskEffectTarget != nil,
		InformationNeeds: slices.Clone(result.InformationNeeds), CapabilityNeeds: slices.Clone(result.CapabilityNeeds),
		SocialIntent: result.SocialIntent, MemoryAction: result.MemoryAction,
	}
}
