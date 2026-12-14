package nagi

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type PrivateSourceRecall struct{ ent.Schema }

func (PrivateSourceRecall) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("bot_id"),
		field.Int64("peer_id"),
		field.Int64("platform_message_id"),
		field.Time("received_at").Annotations(entsql.DefaultExpr("now()")).Default(time.Now),
	}
}

func (PrivateSourceRecall) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "private_source_recalls"}}
}

func (PrivateSourceRecall) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("bot_id", "peer_id", "platform_message_id").Unique().StorageKey("private_source_recalls_identity"),
		index.Fields("received_at").StorageKey("private_source_recalls_received_at"),
	}
}
