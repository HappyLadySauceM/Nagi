package application

import (
	"context"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func (r *Replier) replyProfile(ctx context.Context, task intentdomain.Task, policy scope.Policy, merged bool) []memory.ProfileItem {
	reader, ok := r.memory.(memory.ProfileReader)
	if !ok || merged || !policy.AllowMemoryRead || task.SupplementGroupAnswer ||
		task.Message.SenderID <= 0 || task.Message.SenderID == task.BotID {
		return nil
	}
	in := memory.ProfileRequest{
		BotID: task.BotID, UserID: task.Message.SenderID, TargetID: task.TargetID,
		Kind: task.Kind, ConversationID: task.ConversationID,
	}
	items, err := reader.PersonalProfile(ctx, in)
	if err != nil {
		r.logger.Warn("personal profile unavailable", "error", err, "job_id", task.JobID)
		return nil
	}
	memory.TrackProfile(ctx, reader, in, items)
	return items
}

type profilePromptItem struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

func profilePromptItems(items []memory.ProfileItem) []profilePromptItem {
	result := make([]profilePromptItem, 0, len(items))
	for _, item := range items {
		result = append(result, profilePromptItem{Kind: item.Predicate, Value: item.Value})
	}
	return result
}
