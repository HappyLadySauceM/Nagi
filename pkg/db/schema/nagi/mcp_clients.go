package nagi

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
)

type MCPClient struct{ ent.Schema }

func (MCPClient) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Bool("record_content").Default(false).Annotations(entsql.DefaultExpr("false")),
		field.String("name").SchemaType(map[string]string{"postgres": "text"}).NotEmpty().Unique(),
		field.Bytes("token_digest").Optional().Sensitive().Unique(),
		field.String("token_prefix").SchemaType(map[string]string{"postgres": "text"}).NotEmpty(),
		field.String("status").SchemaType(map[string]string{"postgres": "text"}).Default("active").Annotations(entsql.DefaultExpr("'active'::text")),
		field.Int64("version").Default(1).Annotations(entsql.DefaultExpr("1")),
		field.JSON("permissions", json.RawMessage{}),
		field.JSON("scopes", json.RawMessage{}),
		field.Time("created_at").Default(time.Now).Immutable().Annotations(entsql.DefaultExpr("now()")),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now).Annotations(entsql.DefaultExpr("now()")),
	}
}

func (MCPClient) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("tool_audits", MCPToolAudit.Type).
			StorageKey(edge.Symbol("mcp_tool_audit_client_fk")).
			Annotations(entsql.OnDelete("NO ACTION")),
	}
}

func (MCPClient) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{
		Table: "mcp_clients",
		Checks: map[string]string{
			"mcp_client_status":  "status IN ('active', 'disabled', 'revoked')",
			"mcp_client_digest":  "(status = 'revoked' AND token_digest IS NULL) OR (status <> 'revoked' AND token_digest IS NOT NULL AND octet_length(token_digest) = 32)",
			"mcp_client_version": "version > 0",
		},
	}}
}
