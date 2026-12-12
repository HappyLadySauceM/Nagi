package contracts

import (
	"context"
	"time"
)

type IntentFact struct {
	ID              string
	Content         string
	SourceMessageID int64
	UpdatedAt       time.Time
}

type IntentCoreFact struct {
	IntentFact
	Kind                 string
	AuthorizationVersion int64
}

type IntentFactReader interface {
	IntentFacts(context.Context, int64, int64, string, string, string, []string, []string) ([]IntentFact, error)
}

type IntentCoreReader interface {
	IntentCoreFacts(context.Context, ProfileRequest, int64) ([]IntentCoreFact, error)
}
