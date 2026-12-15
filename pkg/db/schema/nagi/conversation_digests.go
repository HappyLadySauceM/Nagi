package nagi

import (
	"encoding/json"
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
	"time"
)

type ConversationDigest struct{ ent.Schema }

func (ConversationDigest) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.Int64("bot_id"),
		field.UUID("conversation_id", uuid.UUID{}),
		field.Int64("speaker_id"),
		field.Int64("policy_version"),
		field.Int64("model_version"),
		field.String("model_id"),
		field.Int64("anchor_id"),
		field.Int64("revision"),
		field.JSON("digest", json.RawMessage{}),
		field.JSON("sources", json.RawMessage{}),
		field.JSON("pending", json.RawMessage{}),
		field.Time("retry_at").Optional().Nillable(),
		field.Time("updated_at").Default(time.Now),
	}
}
func (ConversationDigest) Indexes() []ent.Index {
	return []ent.Index{index.Fields("bot_id", "conversation_id", "speaker_id").Unique().StorageKey("conversation_digest_owner")}
}
