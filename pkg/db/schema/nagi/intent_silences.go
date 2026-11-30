package nagi

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
	"time"
)

// IntentSilence persists one directed personal silence command and its expiry.
// IntentSilence 持久化一条定向个人静默指令及其有效期。
type IntentSilence struct{ ent.Schema }

func (IntentSilence) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New),
		field.Int64("bot_id").SchemaType(map[string]string{"postgres": "bigint"}),
		field.UUID("conversation_id", uuid.UUID{}),
		field.String("scope_type").SchemaType(map[string]string{"postgres": "text"}),
		field.Int64("scope_id").SchemaType(map[string]string{"postgres": "bigint"}),
		field.Int64("user_id").SchemaType(map[string]string{"postgres": "bigint"}),
		field.String("state").SchemaType(map[string]string{"postgres": "text"}).Annotations(entsql.DefaultExpr("'active'::text")).Default("active"),
		field.Time("expires_at").Annotations(entsql.DefaultExpr("now()")).Default(time.Now),
		field.Int64("source_message_id").SchemaType(map[string]string{"postgres": "bigint"}).Annotations(entsql.DefaultExpr("0")).Default(0),
		field.Time("created_at").Annotations(entsql.DefaultExpr("now()")).Default(time.Now),
		field.Time("updated_at").Annotations(entsql.DefaultExpr("now()")).Default(time.Now),
	}
}

func (IntentSilence) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "intent_silences", Checks: map[string]string{
		"intent_silences_scope_type_check": "((scope_type = ANY (ARRAY['group'::text, 'private'::text])))",
		"intent_silences_state_check":      "((state = ANY (ARRAY['active'::text, 'lifted'::text])))",
	}}}
}

func (IntentSilence) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("bot_id", "scope_type", "scope_id", "user_id").Unique().StorageKey("intent_silences_directed_key").Annotations(entsql.IndexWhere("state = 'active'")),
	}
}

func (IntentSilence) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("bot_id_ref", BotAccount.Type).Ref("intent_silences_bot_id").Field("bot_id").Unique().Annotations(entsql.OnDelete("NO ACTION")).Required(),
		edge.From("conversation_id_ref", Conversation.Type).Ref("intent_silences_conversation_id").Field("conversation_id").Unique().Annotations(entsql.OnDelete("CASCADE")).Required(),
	}
}
