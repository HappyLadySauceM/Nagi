package contracts

import "context"

type CoreSnapshot struct {
	Version  string
	Personal []ProfileItem
	Memories []RecallItem
}

type CoreReader interface {
	CoreSnapshot(context.Context, ProfileRequest) (CoreSnapshot, error)
}

type LearningRequest struct {
	BotID            int64
	TargetID         int64
	UserID           int64
	JobID            int64
	SettingsRevision int64
	Kind             string
	ConversationID   string
	ClaimToken       string
}
