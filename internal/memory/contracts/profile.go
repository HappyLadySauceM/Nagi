package contracts

import (
	"context"
	"slices"
	"time"
)

type ProfileRequest struct {
	TriggerID               int64
	BotID, UserID, TargetID int64
	Kind, ConversationID    string
}

type ProfileItem struct {
	ID              string    `json:"id"`
	SourceMessageID int64     `json:"-"`
	Predicate       string    `json:"predicate"`
	EvidenceKind    string    `json:"evidence_kind,omitempty"`
	Value           string    `json:"value"`
	Content         string    `json:"content,omitempty"`
	Portable        bool      `json:"portable"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type ProfileReader interface {
	PersonalProfile(context.Context, ProfileRequest) ([]ProfileItem, error)
}

// TrackProfile records a single snapshot for generation and delivery validation.
// TrackProfile 为生成与投递复核记录同一份档案快照。
func TrackProfile(ctx context.Context, reader ProfileReader, in ProfileRequest, items []ProfileItem) {
	trackProfile(ctx, reader, in, items, true)
}

// TrackSelectedProfile validates the individual profile entries adopted by a reply.
// TrackSelectedProfile 核验回复实际采用的档案条目。
func TrackSelectedProfile(ctx context.Context, reader ProfileReader, in ProfileRequest, items []ProfileItem) {
	trackProfile(ctx, reader, in, items, false)
}

func trackProfile(ctx context.Context, reader ProfileReader, in ProfileRequest, items []ProfileItem, wholeSnapshot bool) {
	reads, _ := ctx.Value(runReadsKey{}).(*RunReads)
	if reads == nil || len(items) == 0 {
		return
	}
	items = slices.Clone(items)
	reads.mu.Lock()
	defer reads.mu.Unlock()
	for _, item := range items {
		reads.dependencies = append(reads.dependencies, ReadDependency{ID: item.ID, UpdatedAt: item.UpdatedAt, ProfileUserID: in.UserID})
	}
	reads.checks = append(reads.checks, func(call context.Context) error {
		current, err := reader.PersonalProfile(call, in)
		if err != nil || wholeSnapshot && !slices.Equal(current, items) {
			return ErrReadChanged
		}
		for _, item := range items {
			if !slices.Contains(current, item) {
				return ErrReadChanged
			}
		}
		return nil
	})
}
