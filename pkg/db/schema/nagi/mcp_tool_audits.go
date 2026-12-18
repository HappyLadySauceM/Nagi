package nagi

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type MCPToolAudit struct{ ent.Schema }

func (MCPToolAudit) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("conversation_id").Optional().Nillable(),
		field.JSON("dialogue", json.RawMessage{}).Optional(),
		field.Int64("client_id").Immutable(),
		field.Int64("client_version").Immutable(),
		field.String("tool").SchemaType(map[string]string{"postgres": "text"}).Immutable(),
		field.JSON("scope", json.RawMessage{}).Optional().Immutable(),
		field.String("outcome").SchemaType(map[string]string{"postgres": "text"}),
		field.Time("started_at").Default(time.Now).Immutable().Annotations(entsql.DefaultExpr("now()")),
		field.Int64("duration_ms").Default(0).Annotations(entsql.DefaultExpr("0")),
		field.Int64("requests").Default(0).Annotations(entsql.DefaultExpr("0")),
		field.Int64("input_tokens").Optional().Nillable(),
		field.Int64("output_tokens").Optional().Nillable(),
	}
}

func (MCPToolAudit) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("client", MCPClient.Type).Ref("tool_audits").
			Field("client_id").Unique().Required().Immutable(),
	}
}

func (MCPToolAudit) Indexes() []ent.Index {
	return []ent.Index{index.Fields("conversation_id", "id").StorageKey("mcp_dialogue_turn_idx"), index.Fields("client_id", "id").StorageKey("mcp_tool_audit_client_id_idx")}
}

func (MCPToolAudit) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{
		Table: "mcp_tool_audits",
		Checks: map[string]string{
			"mcp_tool_audit_outcome": "outcome IN ('started', 'succeeded', 'denied', 'failed', 'canceled', 'timed_out', 'invalid')",
			"mcp_tool_audit_usage":   "duration_ms >= 0 AND requests >= 0 AND input_tokens >= 0 AND output_tokens >= 0",
		},
	}}
}
