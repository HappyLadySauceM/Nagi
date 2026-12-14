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

type Memory struct{ ent.Schema }

func (Memory) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).StorageKey("memory_id"),
		field.Int64("bot_id").SchemaType(map[string]string{"postgres": "bigint"}),
		field.String("visibility").SchemaType(map[string]string{"postgres": "text"}),
		field.String("owner_key").SchemaType(map[string]string{"postgres": "text"}).Annotations(entsql.DefaultExpr("''::text")).Default(""),
		field.String("category").SchemaType(map[string]string{"postgres": "text"}).Optional().Nillable(),
		field.String("evidence_kind").SchemaType(map[string]string{"postgres": "text"}).Optional().Nillable(),
		field.JSON("structured_content", map[string]any{}).Optional(),
		field.String("content").SchemaType(map[string]string{"postgres": "text"}),
		field.Int64("authorization_version").Default(1).Annotations(entsql.DefaultExpr("1")),
		field.UUID("source_conversation_id", uuid.UUID{}).Optional().Nillable(),
		field.Int64("source_message_id").SchemaType(map[string]string{"postgres": "bigint"}).Optional().Nillable(),
		field.String("source").SchemaType(map[string]string{"postgres": "text"}).Annotations(entsql.DefaultExpr("''::text")).Default(""),
		field.Int64("source_sender_id").SchemaType(map[string]string{"postgres": "bigint"}).Optional().Nillable(),
		field.String("origin").SchemaType(map[string]string{"postgres": "text"}).Annotations(entsql.DefaultExpr("'manual'::text")).Default("manual"),
		field.String("subject_type").SchemaType(map[string]string{"postgres": "text"}).Optional().Nillable(),
		field.String("subject_id").SchemaType(map[string]string{"postgres": "text"}).Optional().Nillable(),
		field.String("fact_key").SchemaType(map[string]string{"postgres": "text"}).Optional().Nillable(),
		field.String("dedupe_key").SchemaType(map[string]string{"postgres": "text"}).Optional().Nillable(),
		field.String("review_reason").SchemaType(map[string]string{"postgres": "text"}).Annotations(entsql.DefaultExpr("''::text")).Default(""),
		field.Float32("confidence").Annotations(entsql.DefaultExpr("0")).Default(0),
		field.String("status").SchemaType(map[string]string{"postgres": "text"}).Annotations(entsql.DefaultExpr("'candidate'::text")).Default("candidate"),
		field.String("approved_by").SchemaType(map[string]string{"postgres": "text"}).Annotations(entsql.DefaultExpr("''::text")).Default(""),
		field.Time("expires_at").Optional().Nillable(),
		field.Bool("pinned").Default(false).Annotations(entsql.DefaultExpr("false")),
		field.Time("archived_at").Optional().Nillable(),
		field.Time("purge_after").Optional().Nillable(),
		field.String("archive_reason").SchemaType(map[string]string{"postgres": "text"}).Optional().Nillable(),
		field.String("archive_previous_status").SchemaType(map[string]string{"postgres": "text"}).Optional().Nillable(),
		field.Time("maintenance_reviewed_at").Optional().Nillable(),
		field.Int64("recall_count").Default(0).Annotations(entsql.DefaultExpr("0")),
		field.Time("last_recalled_at").Optional().Nillable(),
		field.Int64("effective_use_count").Default(0).Annotations(entsql.DefaultExpr("0")),
		field.Time("last_effective_use_at").Optional().Nillable(),
		field.Time("created_at").Annotations(entsql.DefaultExpr("now()")).Default(time.Now),
		field.Time("updated_at").Annotations(entsql.DefaultExpr("now()")).Default(time.Now),
	}
}
func (Memory) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "memories", Checks: map[string]string{"memories_visibility_check": "((visibility = ANY (ARRAY['bot_shared'::text, 'group'::text, 'private_user'::text, 'conversation'::text])))", "memories_status_check": "((status = ANY (ARRAY['candidate'::text, 'active'::text, 'superseded'::text, 'deleted'::text, 'archived'::text])))", "memories_subject_type_check": "((subject_type IS NULL) OR (subject_type = ANY (ARRAY['user'::text, 'group'::text, 'unknown'::text, 'relationship'::text, 'agent'::text])))", "memories_origin_check": "((origin = ANY (ARRAY['manual'::text, 'extraction'::text])))"}}}
}
func (Memory) Indexes() []ent.Index {
	return []ent.Index{index.Fields("bot_id", "source_conversation_id", "subject_type", "subject_id", "status").StorageKey("memories_conversation_subject"), index.Fields("purge_after", "id").StorageKey("memories_due_purge").Annotations(entsql.IndexWhere("(purge_after IS NOT NULL)")), index.Fields("bot_id", "visibility", "owner_key", "fact_key").Unique().StorageKey("memories_fact_key_live").Annotations(entsql.IndexWhere("((fact_key IS NOT NULL) AND (status = ANY (ARRAY['candidate'::text, 'active'::text])))")), index.Fields("bot_id", "visibility", "owner_key", "status").StorageKey("memories_visibility"), index.Fields("dedupe_key").Unique().StorageKey("memories_dedupe_key").Annotations(entsql.IndexWhere("((dedupe_key IS NOT NULL) AND (status = ANY (ARRAY['candidate'::text, 'active'::text])))"))}
}

func (Memory) Edges() []ent.Edge {
	return []ent.Edge{edge.To("shared_preference", MemorySharedPreference.Type).Unique().Annotations(entsql.OnDelete("CASCADE")), edge.To("source_conversation", Conversation.Type).Field("source_conversation_id").Unique().Annotations(entsql.OnDelete("SET NULL")), edge.To("fact_sources", MemoryFactSource.Type).Annotations(entsql.OnDelete("CASCADE")), edge.From("bot_id_ref", BotAccount.Type).Ref("memories_bot_id").Field("bot_id").Unique().Annotations(entsql.OnDelete("NO ACTION")).Required(), edge.From("source_message_id_ref", Message.Type).Ref("memories_source_message_id").Field("source_message_id").Unique().Annotations(entsql.OnDelete("SET NULL"))}
}
