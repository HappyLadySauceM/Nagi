package application

import (
	"context"
	"strings"
	"unicode/utf8"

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
	if usage, ok := r.memory.(interface{ NoteMemoryRead(string) }); ok {
		for _, item := range items {
			usage.NoteMemoryRead(item.ID)
		}
	}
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

// noteDeliveredMemoryUse counts literal reuse visible in a confirmed reply.
// noteDeliveredMemoryUse 只统计在确认送达回复中可观察到的原文复用。
func (r *Replier) noteDeliveredMemoryUse(reply, incoming string, remembered []memory.RecallItem, profile []memory.ProfileItem) {
	usage, ok := r.memory.(interface{ NoteEffectiveMemoryUse(string) })
	if !ok {
		return
	}
	present := func(value string) bool {
		return utf8.RuneCountInString(value) >= 2 && strings.Contains(reply, value) && !strings.Contains(incoming, value)
	}
	used := map[string]bool{}
	for _, item := range remembered {
		if present(item.Content) {
			used[item.MemoryID] = true
		}
	}
	for _, item := range profile {
		if present(item.Value) {
			used[item.ID] = true
		}
	}
	for id := range used {
		usage.NoteEffectiveMemoryUse(id)
	}
}
