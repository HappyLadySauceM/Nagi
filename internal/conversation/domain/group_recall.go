package domain

import "time"

type GroupRecall struct {
	BotID, GroupID, PlatformMessageID, SenderID, OperatorID int64
	ReceivedAt                                              time.Time
}

// PrivateRecall identifies a withdrawn inbound message from the private peer.
// PrivateRecall 标识由私聊对端撤回的一条入站消息。
type PrivateRecall struct {
	BotID, PeerID, PlatformMessageID int64
	ReceivedAt                       time.Time
}
