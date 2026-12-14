package domain

import "time"

type MemoryAction string

const (
	MemoryArchive        MemoryAction = "archive"
	MemoryRestore        MemoryAction = "restore"
	MemoryPin            MemoryAction = "pin"
	MemoryUnpin          MemoryAction = "unpin"
	MemoryForget         MemoryAction = "delete"
	MemoryDisableSharing MemoryAction = "disable_sharing"
)

type MaintenanceScope struct {
	Kind       string
	SourceKind string
	BotID      int64
	GroupID    int64
	UserID     int64
}

type MaintenanceItem struct {
	ID           string
	Revision     string
	Content      string
	Value        string
	EvidenceText string
	Category     string
	SubjectType  SubjectType
	SubjectID    string
	EvidenceKind EvidenceKind
	Profile      bool
	Compressible bool
	State        string
	Evidence     int
	UpdatedAt    time.Time
	ExpiresAt    time.Time
	ReadCount    int64
	UseCount     int64
	LastUsedAt   time.Time
}

type MaintenanceBatch struct {
	Scope         MaintenanceScope
	Items         []MaintenanceItem
	Count         int
	Limit         int
	Claim         string
	Trigger       string
	MaxCharacters int
	MaxTokens     int
	Characters    int
	Tokens        int
}

type ArchiveReason string

const (
	ArchiveLowValue          ArchiveReason = "low_value"
	ArchiveDuplicate         ArchiveReason = "duplicate"
	ArchiveExpired           ArchiveReason = "expired"
	ArchiveLowUse            ArchiveReason = "low_use"
	ArchiveManual            ArchiveReason = "manual"
	ArchiveSourceUnavailable ArchiveReason = "source_unavailable"
	ArchiveSuperseded        ArchiveReason = "superseded"
)

func (r ArchiveReason) ModelValid() bool {
	switch r {
	case ArchiveLowValue, ArchiveDuplicate, ArchiveExpired, ArchiveLowUse:
		return true
	}
	return false
}

type DreamOperation string

const (
	DreamKeep     DreamOperation = "KEEP"
	DreamUpdate   DreamOperation = "UPDATE"
	DreamMerge    DreamOperation = "MERGE"
	DreamCompress DreamOperation = "COMPRESS"
	DreamArchive  DreamOperation = "ARCHIVE"
	DreamForget   DreamOperation = "FORGET"
)

type MaintenanceDecision struct {
	ID        string
	Operation DreamOperation
	TargetID  string
	Content   string
	Reason    ArchiveReason
}
