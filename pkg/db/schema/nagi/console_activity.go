package nagi

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// ConsoleActivity represents a metadata-only event written by the console_record trigger.
// ConsoleActivity 表示由 console_record 触发器写入的控制台事件，仅包含元数据。
type ConsoleActivity struct{ ent.Schema }

func (ConsoleActivity) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id").StorageKey("position"),
		field.Int64("bot_id"),
		field.UUID("conversation_id", uuid.UUID{}),
		field.Int64("message_id").Optional().Nillable(),
		field.Int64("job_id").Optional().Nillable(),
		field.String("resource").SchemaType(map[string]string{"postgres": "text"}),
		field.String("kind").SchemaType(map[string]string{"postgres": "text"}),
		field.String("state").SchemaType(map[string]string{"postgres": "text"}),
		field.JSON("budget", json.RawMessage{}).Optional(),
		field.Time("occurred_at").Default(time.Now).Annotations(entsql.DefaultExpr("clock_timestamp()")),
	}
}

func (ConsoleActivity) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "console_activity"}}
}

func (ConsoleActivity) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("bot_id", "id").StorageKey("console_activity_bot"),
		index.Fields("occurred_at").StorageKey("console_activity_expiry"),
	}
}
