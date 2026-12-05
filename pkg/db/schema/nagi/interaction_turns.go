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

type IntentInteractionTurn struct{ ent.Schema }

func (IntentInteractionTurn) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("source_message_id"),
		field.Int64("root_message_id"),
		field.Int64("reply_message_id"),
		field.UUID("interaction_id", uuid.UUID{}),
		field.UUID("policy_instance", uuid.UUID{}),
		field.Int64("policy_version"),
		field.Time("opened_at"),
		field.Time("replied_at"),
		field.String("state").Optional().Default("open"),
		field.String("kind").Optional().Default("general"),
		field.JSON("expected_slots", []string{}).Optional().Annotations(entsql.DefaultExpr("'[]'::jsonb")).Default([]string{}),
		field.JSON("transitions", []map[string]any{}).Optional().Annotations(entsql.DefaultExpr("'[]'::jsonb")).Default([]map[string]any{}),
		field.Time("expires_at").Optional().Nillable(),
		field.Int64("claim_job_id").Optional().Nillable(),
		field.UUID("claim_anchor", uuid.UUID{}).Optional().Nillable(),
	}
}

func (IntentInteractionTurn) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "intent_interaction_turns"}}
}

func (IntentInteractionTurn) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("source_message_id").Unique().StorageKey("intent_interaction_turns_source_key"),
		index.Fields("root_message_id").StorageKey("intent_interaction_turns_root"),
		index.Fields("reply_message_id").Unique().StorageKey("intent_interaction_turns_reply_key"),
		index.Fields("interaction_id", "replied_at").StorageKey("intent_interaction_turns_timeline"),
	}
}

func (IntentInteractionTurn) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("source", Message.Type).Ref("interaction_sources").Field("source_message_id").Unique().Required().Annotations(entsql.OnDelete("CASCADE")),
		edge.From("root", Message.Type).Ref("interaction_roots").Field("root_message_id").Unique().Required().Annotations(entsql.OnDelete("CASCADE")),
		edge.From("reply", Message.Type).Ref("interaction_replies").Field("reply_message_id").Unique().Required().Annotations(entsql.OnDelete("CASCADE")),
	}
}
