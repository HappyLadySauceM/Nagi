package nagi

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"time"
)

// RecallDocument holds derived search terms and the renewal lease for one source.
// RecallDocument 保存单条来源的派生检索词及更新租约。
type RecallDocument struct{ ent.Schema }

func (RecallDocument) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").StorageKey("message_id").Annotations(entsql.Annotation{Incremental: new(bool)}),
		field.Int64("bot_id"), field.Int64("root_id"),
		field.Int64("sender_id"), field.String("revision").SchemaType(map[string]string{"postgres": "text"}),
		field.JSON("terms", []string{}),
		field.JSON("concepts", []string{}), field.Int("attempts").Default(0),
		field.Time("next_run").Optional().Nillable(), field.Time("updated_at").Default(time.Now).Annotations(entsql.DefaultExpr("now()")),
	}
}
func (RecallDocument) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("bot_id", "root_id").StorageKey("recall_roots"),
		index.Fields("bot_id", "sender_id", "id").StorageKey("recall_people"),
		index.Fields("next_run").StorageKey("recall_due"),
		index.Fields("terms").Annotations(entsql.IndexType("GIN")).StorageKey("recall_terms"),
		index.Fields("concepts").Annotations(entsql.IndexType("GIN")).StorageKey("recall_concepts"),
	}
}
