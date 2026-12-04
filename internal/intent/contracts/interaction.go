package contracts

import (
	"context"
	"time"
)

// InteractionQuery binds a shadow read to an actual incoming group message.
// InteractionQuery 把影子读取绑定到一条实际群聊入站消息。
type InteractionQuery struct {
	BotID, GroupID, OwnerSenderID, CurrentMessageRowID int64
	ConversationID                                     string
}

// InteractionSnapshot contains recent delivery evidence for the linker. Empty obligations mean none are recorded by this slice.
// InteractionSnapshot 提供关联器所需的近期投递证据，空义务列表表示本切片未记录义务。
type InteractionSnapshot struct {
	ID, ConversationID                  string
	BotID, GroupID, OwnerSenderID       int64
	OpenedAt, LastActivityAt, ExpiresAt time.Time
	CompletedTurns                      []InteractionTurn
	PendingObligations                  []string
}

type InteractionTurn struct {
	SourceMessageRowID, ReplyMessageRowID int64
	OutboundID                            string
	TopicID                               *int64
	SourceAt, RepliedAt                   time.Time
}

// InteractionReader returns owner-scoped candidates newest first, with up to four turns per candidate in chronological order.
// InteractionReader 按交互最新活动时间返回用户归属候选，每个候选最多包含四条按时间正序排列的回合。
type InteractionReader interface {
	ActiveInteractions(context.Context, InteractionQuery) ([]InteractionSnapshot, error)
}
