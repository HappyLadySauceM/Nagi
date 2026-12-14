package nagi

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"github.com/google/uuid"
)

type MemorySharedPreference struct{ ent.Schema }

func (MemorySharedPreference) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New),
		field.UUID("memory_id", uuid.UUID{}).Unique().Immutable(),
		field.Int64("fact_version").Default(0),
		field.Int64("source_message_id").Default(0),
		field.Int64("authorization_event_id").Default(0),
		field.Int("verification_version").Default(0),
		field.String("category").Default("").SchemaType(map[string]string{"postgres": "text"}),
		field.String("value").Default("").SchemaType(map[string]string{"postgres": "text"}),
		field.String("source_digest").Default("").SchemaType(map[string]string{"postgres": "text"}),
		field.Bool("disabled").Default(false),
		field.Time("retry_after").Default(time.Now).Annotations(entsql.Default("CURRENT_TIMESTAMP")),
	}
}

func (MemorySharedPreference) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "memory_shared_preferences"}}
}

func (MemorySharedPreference) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("memory", Memory.Type).Ref("shared_preference").Field("memory_id").Unique().Required().Immutable().Annotations(entsql.OnDelete("CASCADE")),
	}
}
