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

type MemoryMaintenanceJob struct{ ent.Schema }

func (MemoryMaintenanceJob) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}), field.UUID("run_id", uuid.UUID{}), field.Int64("bot_id"),
		field.String("scope_kind").SchemaType(map[string]string{"postgres": "text"}), field.Int64("scope_id"), field.String("trigger_kind").SchemaType(map[string]string{"postgres": "text"}), field.String("status").SchemaType(map[string]string{"postgres": "text"}),
		field.Int32("items_examined").Default(0), field.Int32("items_changed").Default(0),
		field.JSON("action_counts", map[string]int{}).Default(map[string]int{}).Annotations(entsql.DefaultExpr("'{}'::jsonb")),
		field.Int32("reserved_tokens").Default(0), field.Int32("input_tokens").Optional().Nillable(), field.Int32("output_tokens").Optional().Nillable(),
		field.String("error_code").SchemaType(map[string]string{"postgres": "text"}).Default(""),
		field.Time("created_at").Default(time.Now).Annotations(entsql.DefaultExpr("now()")),
		field.Time("finished_at").Optional().Nillable(), field.Time("retried_at").Optional().Nillable(),
	}
}

func (MemoryMaintenanceJob) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "memory_maintenance_jobs", Checks: map[string]string{
		"memory_maintenance_jobs_status_check": "status IN ('running','succeeded','failed')",
	}}}
}

func (MemoryMaintenanceJob) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("bot_id", "created_at", "id").StorageKey("memory_maintenance_jobs_bot_date").Annotations(entsql.DescColumns("created_at")),
		index.Fields("created_at").StorageKey("memory_maintenance_jobs_created_at"),
	}
}

func (MemoryMaintenanceJob) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("run", MemoryMaintenanceRun.Type).Ref("jobs").Field("run_id").Unique().Required(),
		edge.To("events", MemoryEvent.Type).Annotations(entsql.OnDelete(entsql.Cascade)).StorageKey(edge.Symbol("memory_events_job_id_fkey")),
	}
}

type MemoryEvent struct{ ent.Schema }

func (MemoryEvent) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}), field.UUID("job_id", uuid.UUID{}).Optional().Nillable(), field.Int64("bot_id"),
		field.UUID("memory_id", uuid.UUID{}), field.UUID("related_memory_id", uuid.UUID{}).Optional().Nillable(),
		field.String("operation").SchemaType(map[string]string{"postgres": "text"}),
		field.Time("created_at").Default(time.Now).Annotations(entsql.DefaultExpr("now()")),
	}
}

func (MemoryEvent) Edges() []ent.Edge {
	return []ent.Edge{edge.From("job", MemoryMaintenanceJob.Type).Ref("events").Field("job_id").Unique()}
}

func (MemoryEvent) Indexes() []ent.Index {
	return []ent.Index{index.Fields("bot_id", "memory_id", "created_at", "id").StorageKey("memory_events_memory_date").Annotations(entsql.DescColumns("created_at"))}
}

type ForgottenMemoryOrigin struct{ ent.Schema }

func (ForgottenMemoryOrigin) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.UUID("memory_id", uuid.UUID{}),
		field.Int64("message_id"),
		field.String("category").SchemaType(map[string]string{"postgres": "text"}).Default(""),
		field.String("subject_type").SchemaType(map[string]string{"postgres": "text"}).Default(""),
		field.String("subject_id").SchemaType(map[string]string{"postgres": "text"}).Default(""),
	}
}

func (ForgottenMemoryOrigin) Edges() []ent.Edge {
	return []ent.Edge{edge.From("message", Message.Type).Ref("forgotten_memory_origins").Field("message_id").Unique().Required()}
}

func (ForgottenMemoryOrigin) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("memory_id", "message_id").Unique().StorageKey("forgotten_memory_origins_memory_message"),
		index.Fields("message_id").StorageKey("forgotten_memory_origins_source"),
	}
}
