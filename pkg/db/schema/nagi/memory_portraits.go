package nagi

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

type MemoryPortrait struct{ ent.Schema }

func (MemoryPortrait) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.Int64("bot_id"),
		field.String("kind"),
		field.Int64("subject_id"),
		field.Bytes("facts_hash"),
		field.String("summary"),
		field.Int("fact_count"),
	}
}

func (MemoryPortrait) Indexes() []ent.Index {
	return []ent.Index{index.Fields("bot_id", "kind", "subject_id").Unique().StorageKey("memory_portrait_subject")}
}
