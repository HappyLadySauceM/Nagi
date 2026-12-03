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

// IntentRequest coordinates one WAIT decision per thread: the origin job
// re-runs after wait_expires_at, later messages merge into the same row, and
// recall or stop commands cancel it.
// IntentRequest 按话题协调一个 WAIT 决策：来源任务在 wait_expires_at 后重跑，
// 后续消息合并进同一行，撤回或停止指令将其取消。
type IntentRequest struct{ ent.Schema }

func (IntentRequest) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New),
		field.Int64("bot_id").SchemaType(map[string]string{"postgres": "bigint"}),
		field.UUID("conversation_id", uuid.UUID{}),
		field.Int64("origin_job_id").SchemaType(map[string]string{"postgres": "bigint"}),
		field.Int64("origin_sender_id").SchemaType(map[string]string{"postgres": "bigint"}).Annotations(entsql.DefaultExpr("0")).Default(0),
		field.String("scope_type").SchemaType(map[string]string{"postgres": "text"}),
		field.Int64("scope_id").SchemaType(map[string]string{"postgres": "bigint"}),
		field.String("thread_key").SchemaType(map[string]string{"postgres": "text"}).Annotations(entsql.DefaultExpr("''::text")).Default(""),
		field.Int64("evidence_cursor").Default(0),
		field.String("state").SchemaType(map[string]string{"postgres": "text"}).Annotations(entsql.DefaultExpr("'open'::text")).Default("open"),
		field.String("reason_code").SchemaType(map[string]string{"postgres": "text"}).Annotations(entsql.DefaultExpr("''::text")).Default(""),
		field.String("scene_id").SchemaType(map[string]string{"postgres": "text"}).Annotations(entsql.DefaultExpr("''::text")).Default(""),
		field.Int("total_score").SchemaType(map[string]string{"postgres": "integer"}).Annotations(entsql.DefaultExpr("0")).Default(0),
		field.JSON("scores", map[string]any{}).Optional(),
		field.JSON("merged_message_ids", []int64{}).Optional(),
		field.Int64("last_message_id").SchemaType(map[string]string{"postgres": "bigint"}).Annotations(entsql.DefaultExpr("0")).Default(0),
		field.Time("wait_started_at").Annotations(entsql.DefaultExpr("now()")).Default(time.Now),
		field.Time("wait_expires_at").Annotations(entsql.DefaultExpr("now()")).Default(time.Now),
		field.Int("reevaluations").SchemaType(map[string]string{"postgres": "integer"}).Annotations(entsql.DefaultExpr("0")).Default(0),
		field.Int("state_version").SchemaType(map[string]string{"postgres": "integer"}).Annotations(entsql.DefaultExpr("0")).Default(0),
		field.Time("created_at").Annotations(entsql.DefaultExpr("now()")).Default(time.Now),
		field.Time("updated_at").Annotations(entsql.DefaultExpr("now()")).Default(time.Now),
	}
}

func (IntentRequest) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "intent_requests", Checks: map[string]string{
		"intent_requests_scope_type_check":    "((scope_type = ANY (ARRAY['group'::text, 'private'::text])))",
		"intent_requests_state_check":         "((state = ANY (ARRAY['open'::text, 'cancelled'::text, 'done'::text])))",
		"intent_requests_reevaluations_check": "(reevaluations >= 0)",
		"intent_requests_state_version_check": "(state_version >= 0)",
	}}}
}

func (IntentRequest) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("origin_job_id").Unique().StorageKey("intent_requests_origin_job_key"),
		index.Fields("bot_id", "scope_type", "scope_id", "thread_key", "origin_sender_id").Unique().StorageKey("intent_requests_open_thread_key").Annotations(entsql.IndexWhere("state = 'open'")),
	}
}

func (IntentRequest) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("bot_id_ref", BotAccount.Type).Ref("intent_requests_bot_id").Field("bot_id").Unique().Annotations(entsql.OnDelete("NO ACTION")).Required(),
		edge.From("conversation_id_ref", Conversation.Type).Ref("intent_requests_conversation_id").Field("conversation_id").Unique().Annotations(entsql.OnDelete("CASCADE")).Required(),
		edge.From("origin_job_ref", MessageJob.Type).Ref("intent_requests").Field("origin_job_id").Unique().Annotations(entsql.OnDelete("CASCADE")).Required(),
	}
}
