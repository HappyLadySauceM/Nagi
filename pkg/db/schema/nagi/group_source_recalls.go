package nagi

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type GroupSourceRecall struct{ ent.Schema }

func (GroupSourceRecall) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("bot_id"),
		field.Int64("group_id"),
		field.Int64("platform_message_id"),
		field.Int64("sender_id"),
		field.Int64("operator_id"),
		field.Time("received_at").Annotations(entsql.DefaultExpr("now()")).Default(time.Now),
	}
}

func (GroupSourceRecall) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "group_source_recalls"}}
}

func (GroupSourceRecall) Indexes() []ent.Index {
	return []ent.Index{index.Fields("bot_id", "group_id", "platform_message_id", "sender_id").Unique().StorageKey("group_source_recalls_identity")}
}
