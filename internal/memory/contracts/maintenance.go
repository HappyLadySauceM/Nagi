package contracts

import "time"

type MaintenanceJob struct {
	ID              string         `json:"id"`
	ScopeKind       string         `json:"scope_kind"`
	ScopeID         int64          `json:"scope_id"`
	TriggerKind     string         `json:"trigger_kind"`
	Status          string         `json:"status"`
	Operation       string         `json:"operation"`
	ItemsExamined   int            `json:"items_examined"`
	ItemsChanged    int            `json:"items_changed"`
	ActionCounts    map[string]int `json:"action_counts"`
	TokenUpperBound int            `json:"token_upper_bound"`
	InputTokens     *int           `json:"input_tokens"`
	OutputTokens    *int           `json:"output_tokens"`
	ErrorCode       string         `json:"error_code"`
	CreatedAt       time.Time      `json:"created_at"`
	FinishedAt      *time.Time     `json:"finished_at"`
	RetriedAt       *time.Time     `json:"retried_at"`
}

type MemoryEvent struct {
	ID              string    `json:"id"`
	MemoryID        string    `json:"memory_id"`
	RelatedMemoryID string    `json:"related_memory_id,omitempty"`
	Operation       string    `json:"operation"`
	CreatedAt       time.Time `json:"created_at"`
}
