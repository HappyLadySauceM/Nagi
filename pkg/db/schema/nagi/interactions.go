package nagi

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

type IntentInteraction struct{ ent.Schema }

func (IntentInteraction) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.UUID("conversation_id", uuid.UUID{}),
		field.Int64("owner_sender_id"),
		field.Int64("current_source_message_id"),
		field.String("state"),
		field.Int64("version").Default(1),
		field.Time("last_activity_at"),
		field.Time("hard_deadline"),
	}
}

func (IntentInteraction) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "intent_interactions"}}
}

func (IntentInteraction) Indexes() []ent.Index {
	return []ent.Index{index.Fields("conversation_id", "owner_sender_id").StorageKey("intent_interactions_owner")}
}

func (IntentInteraction) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("conversation", Conversation.Type).Ref("interactions").Field("conversation_id").Unique().Required().Annotations(entsql.OnDelete("CASCADE")),
		edge.From("current_source", Message.Type).Ref("current_interactions").Field("current_source_message_id").Unique().Required().Annotations(entsql.OnDelete("CASCADE")),
	}
}

type IntentInteractionReceipt struct{ ent.Schema }

func (IntentInteractionReceipt) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("source_message_id"),
		field.Int64("reply_message_id"),
		field.Time("replied_at"),
	}
}

func (IntentInteractionReceipt) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "intent_interaction_receipts"}}
}

func (IntentInteractionReceipt) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("source_message_id").StorageKey("intent_interaction_receipts_source"),
		index.Fields("reply_message_id").Unique().StorageKey("intent_interaction_receipts_reply"),
	}
}

func (IntentInteractionReceipt) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("source", Message.Type).Ref("additional_interaction_sources").Field("source_message_id").Unique().Required().Annotations(entsql.OnDelete("CASCADE")),
		edge.From("reply", Message.Type).Ref("additional_interaction_replies").Field("reply_message_id").Unique().Required().Annotations(entsql.OnDelete("CASCADE")),
	}
}
