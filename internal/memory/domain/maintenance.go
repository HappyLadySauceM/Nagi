package domain

import "time"

type MemoryAction string

const (
	MemoryArchive MemoryAction = "archive"
	MemoryRestore MemoryAction = "restore"
	MemoryPin     MemoryAction = "pin"
	MemoryUnpin   MemoryAction = "unpin"
	MemoryForget  MemoryAction = "delete"
)

type MaintenanceScope struct {
	Kind       string
	SourceKind string
	BotID      int64
	GroupID    int64
	UserID     int64
}

type MaintenanceItem struct {
	ID         string
	Revision   string
	Content    string
	Category   string
	State      string
	Evidence   int
	UpdatedAt  time.Time
	ExpiresAt  time.Time
	UseCount   int64
	LastUsedAt time.Time
}

type MaintenanceBatch struct {
	Scope MaintenanceScope
	Items []MaintenanceItem
	Count int
	Limit int
	Claim string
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

type ArchiveDecision struct {
	ID     string
	Reason ArchiveReason
}
