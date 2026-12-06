package nagi

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

type MemoryMaintenanceRun struct{ ent.Schema }

func (MemoryMaintenanceRun) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.String("kind").SchemaType(map[string]string{"postgres": "text"}),
		field.Int64("bot_id"),
		field.Int64("group_id"),
		field.Int64("user_id").Default(0).Annotations(entsql.DefaultExpr("0")),
		field.String("requested_trigger").SchemaType(map[string]string{"postgres": "text"}).Default(""),
		field.Time("next_review_at").Default(time.Now).Annotations(entsql.DefaultExpr("now()")),
		field.UUID("claim", uuid.UUID{}).Optional().Nillable(),
		field.Time("lease_until").Optional().Nillable(),
	}
}

func (MemoryMaintenanceRun) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "memory_maintenance_runs"}}
}

func (MemoryMaintenanceRun) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("kind", "bot_id", "group_id", "user_id").Unique().StorageKey("memory_maintenance_scope"),
		index.Fields("next_review_at", "id").StorageKey("memory_maintenance_due"),
	}
}

func (MemoryMaintenanceRun) Edges() []ent.Edge {
	return []ent.Edge{edge.To("jobs", MemoryMaintenanceJob.Type).Annotations(entsql.OnDelete(entsql.Cascade)).StorageKey(edge.Symbol("memory_maintenance_jobs_run_id_fkey"))}
}

type ForgottenMemory struct{ ent.Schema }

func (ForgottenMemory) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.String("kind").SchemaType(map[string]string{"postgres": "text"}),
		field.String("fingerprint").SchemaType(map[string]string{"postgres": "text"}),
		field.String("reason").SchemaType(map[string]string{"postgres": "text"}),
		field.Time("forgotten_at").Default(time.Now).Annotations(entsql.DefaultExpr("now()")),
		field.Bool("permanent").Default(false).Annotations(entsql.DefaultExpr("false")),
	}
}

func (ForgottenMemory) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "forgotten_memories"}}
}

func (ForgottenMemory) Indexes() []ent.Index {
	return []ent.Index{index.Fields("kind", "fingerprint").Unique().StorageKey("forgotten_memories_fingerprint")}
}
