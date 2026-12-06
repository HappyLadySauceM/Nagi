package domain

import "time"

type GroupRecall struct {
	BotID, GroupID, PlatformMessageID, SenderID, OperatorID int64
	ReceivedAt                                              time.Time
}
