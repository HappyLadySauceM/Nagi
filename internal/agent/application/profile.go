package application

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func (r *Replier) replyCore(ctx context.Context, task intentdomain.Task, policy scope.Policy, merged bool) memory.CoreSnapshot {
	if !policy.AllowMemoryRead || task.Message.SenderID <= 0 || task.Message.SenderID == task.BotID {
		return memory.CoreSnapshot{}
	}
	in := memory.ProfileRequest{
		BotID: task.BotID, UserID: task.Message.SenderID, TargetID: task.TargetID,
		Kind: task.Kind, ConversationID: task.ConversationID,
	}
	loadCtx, span := otel.Tracer("github.com/HappyLadySauceM/Nagi/internal/agent").Start(ctx, "nagi.memory.core.load")
	defer span.End()
	loadCtx, cancel := context.WithTimeout(loadCtx, 50*time.Millisecond)
	defer cancel()
	if task.ReplyPlan != nil {
		reader, ok := r.memory.(memory.ProfileReader)
		if !ok || !task.ReplyPlan.NeedsInformation("personal_memory") {
			return memory.CoreSnapshot{}
		}
		items, err := reader.PersonalProfile(loadCtx, in)
		if err != nil || loadCtx.Err() != nil {
			span.SetStatus(codes.Error, "personal profile unavailable")
			return memory.CoreSnapshot{}
		}
		memory.TrackProfile(ctx, reader, in, items)
		if merged {
			items = slices.DeleteFunc(slices.Clone(items), func(item memory.ProfileItem) bool { return item.Portable })
		}
		if usage, ok := r.memory.(interface{ NoteMemoryRead(string) }); ok {
			for _, item := range items {
				usage.NoteMemoryRead(item.ID)
			}
		}
		return memory.CoreSnapshot{Personal: items}
	}
	reader, ok := r.memory.(memory.CoreReader)
	if !ok || merged {
		return memory.CoreSnapshot{}
	}
	snapshot, err := reader.CoreSnapshot(loadCtx, in)
	if err != nil || loadCtx.Err() != nil {
		span.SetStatus(codes.Error, "core memory unavailable")
		return memory.CoreSnapshot{}
	}
	if profiles, ok := r.memory.(memory.ProfileReader); ok {
		memory.TrackProfile(ctx, profiles, in, snapshot.Personal)
	} else {
		snapshot.Personal = nil
	}
	if usage, ok := r.memory.(interface{ NoteMemoryRead(string) }); ok {
		for _, item := range snapshot.Personal {
			usage.NoteMemoryRead(item.ID)
		}
	}
	span.SetAttributes(attribute.Int("nagi.memory.snapshot_count", len(snapshot.Personal)+len(snapshot.Memories)))
	return snapshot
}

type profilePromptItem struct {
	Kind         string `json:"kind"`
	Value        string `json:"value"`
	Content      string `json:"content,omitempty"`
	EvidenceKind string `json:"evidence_kind,omitempty"`
}

func profilePromptItems(items []memory.ProfileItem) []profilePromptItem {
	result := make([]profilePromptItem, 0, len(items))
	for _, item := range items {
		result = append(result, profilePromptItem{Kind: item.Predicate, Value: item.Value, Content: item.Content, EvidenceKind: item.EvidenceKind})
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
