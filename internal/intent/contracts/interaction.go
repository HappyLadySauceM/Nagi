package contracts

import (
	"context"
	"encoding/json"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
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
	ID, ConversationID, State           string
	BotID, GroupID, OwnerSenderID       int64
	CurrentSourceMessageRowID, Version  int64
	OpenedAt, LastActivityAt, ExpiresAt time.Time
	CompletedTurns                      []InteractionTurn
	PendingObligations                  []string
	Expired                             bool
}

type InteractionTurn struct {
	SourceMessageRowID, ReplyMessageRowID int64
	OutboundID                            string
	TopicID                               *int64
	SourceAt, RepliedAt                   time.Time
}

type InteractionChange struct {
	InteractionID, Previous, State, Reason, OutboundID          string
	SourceMessageRowID, OwnerSenderID, MessageRowID, OperatorID int64
	TopicID                                                     *int64
	At                                                          time.Time
}

type InteractionChangeReader interface {
	InteractionChanges(context.Context, int64) ([]InteractionChange, error)
}

// InteractionReader returns owner-scoped candidates newest first, with up to four turns per candidate in chronological order.
// InteractionReader 按交互最新活动时间返回用户归属候选，每个候选最多包含四条按时间正序排列的回合。
type InteractionReader interface {
	ActiveInteractions(context.Context, InteractionQuery) ([]InteractionSnapshot, error)
}

// GroupParticipationRequest carries the same bounded evidence and choices across model protocols.
type GroupParticipationRequest struct {
	State                json.RawMessage
	Instructions         string
	EvidenceInstructions string
	Choices              map[string][]string
	TriggerID            string
	Turns                map[string]string
	TurnCandidates       map[string]string `json:",omitempty"`
	ClosureCandidates    map[string]string
	Refs                 []string
	FollowupIDs          []string
	WaitingForMaterial   bool
	ReplyHeadID          string
	DirectReplyPath      bool
	ProtocolRecipient    string `json:",omitempty"`
	IndependentReview    bool   `json:",omitempty"`
	CurrentImages        []domain.SemanticV3Image
	FrozenPrompt         string `json:"-"`
}

func (r GroupParticipationRequest) SystemPrompt() string {
	if r.FrozenPrompt != "" {
		return r.FrozenPrompt
	}
	choices, _ := json.Marshal(r.Choices)
	return r.Instructions + "\n" + r.EvidenceInstructions + "\n只输出一个 JSON 对象。以下字段全部必填，值只能从各字段选项中取：" + string(choices) + "。refs 字段是证据消息的别名数组。"
}

// InteractionReceiptSQL links each confirmed reply row to the source of its round.
// InteractionReceiptSQL 将每条已确认回复的消息行关联到所属回合的入站。
const InteractionReceiptSQL = `
 SELECT source_message_id, reply_message_id, replied_at FROM intent_interaction_turns
 UNION ALL
 SELECT source_message_id, reply_message_id, replied_at FROM intent_interaction_receipts`

// LockInteractionSQL serializes interaction mutations for one conversation.
// LockInteractionSQL 串行处理一个会话的交互状态变更。
const LockInteractionSQL = `SELECT pg_advisory_xact_lock(hashtextextended('intent_interaction:' || $1,0))`
