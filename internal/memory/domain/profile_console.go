package domain

import (
	"errors"
	"time"
)

var (
	ErrProfileConsoleUnavailable = errors.New("profile console unavailable")
	ErrProfileEntryMissing       = errors.New("profile entry not found")
)

type ProfileConsoleQuery struct {
	View  string
	BotID int64
	Kind  string
	ID    int64
	Query string
	Page  int
	Limit int
}

type ProfileConsoleChange struct {
	BotID             int64
	ProfileID         int64
	Kind              string
	EntryID           string
	SourceKind        string
	SourceID          int64
	ExpectedUpdatedAt time.Time
	Action            MemoryAction
}

// ProfileEntryWrite describes a source-bound addition or revision of an entry.
// ProfileEntryWrite 描述绑定来源的条目新增或纠正。
type ProfileEntryWrite struct {
	BotID                int64
	Kind                 string
	ProfileID            int64
	EntryID              string
	ExpectedUpdatedAt    time.Time
	SourceConversationID string
	SourceMessageID      int64
	Content              string
	Category             string
	Actor                string
}

type ProfileConsoleCounts struct {
	Active    int64 `json:"active"`
	Archived  int64 `json:"archived"`
	Candidate int64 `json:"candidate"`
}

type ProfileConsoleRecord struct {
	ID string `json:"id"`
	ProfileConsoleCounts
}

type ProfileEntryEvidence struct {
	MessageID       string  `json:"message_id"`
	ExplicitRequest bool    `json:"explicit_request,omitempty"`
	Snippet         *string `json:"snippet,omitempty"`
}

type ProfileConsoleEntry struct {
	SharingState          string                 `json:"sharing_state,omitempty"`
	ID                    string                 `json:"id"`
	Content               string                 `json:"content"`
	Category              string                 `json:"category"`
	SourceKind            string                 `json:"source_kind"`
	SourceID              string                 `json:"source_id"`
	SourceConversationID  string                 `json:"source_conversation_id"`
	EvidenceKind          string                 `json:"evidence_kind"`
	Evidence              []ProfileEntryEvidence `json:"evidence"`
	State                 string                 `json:"state"`
	Corrected             bool                   `json:"corrected"`
	Editable              bool                   `json:"editable"`
	Portable              bool                   `json:"portable"`
	Protected             bool                   `json:"protected"`
	Pinned                bool                   `json:"pinned"`
	Archived              bool                   `json:"archived"`
	ArchivePreviousStatus string                 `json:"archive_previous_status"`
	Restorable            bool                   `json:"restorable"`
	ArchiveReason         string                 `json:"archive_reason"`
	PurgeAfter            *time.Time             `json:"purge_after"`
	UpdatedAt             time.Time              `json:"updated_at"`
}

type ProfileConsolePage[T any] struct {
	Items []T   `json:"items"`
	Total int64 `json:"total"`
}

type ProfileConsoleDetail struct {
	Social   *SocialView `json:"social,omitempty"`
	Portrait Portrait    `json:"portrait"`
	ProfileConsolePage[ProfileConsoleEntry]
	ProfileConsoleCounts
	Capacity int `json:"capacity"`
}

// PortraitFact retains a local identity for revalidation. Only category and content reach the model.
// PortraitFact 在本地保留标识以复核权限，仅分类和内容发送给模型。
type PortraitFact struct{ ID, Category, Content string }

type Portrait struct {
	Summary string `json:"summary"`
	Count   int    `json:"count"`
}
