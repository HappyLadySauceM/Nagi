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

type PersonalProfileObservation struct{ ent.Schema }

func (PersonalProfileObservation) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Annotations(entsql.DefaultExpr("gen_random_uuid()")),
		field.Int64("bot_id"),
		field.Int64("user_id"),
		field.Int64("source_message_id"),
		field.Int64("authorization_event_id"),
		field.String("predicate").SchemaType(map[string]string{"postgres": "text"}),
		field.String("value").SchemaType(map[string]string{"postgres": "text"}),
		field.Bool("portable"),
		field.Bool("explicit"),
		field.Bool("forget"),
		field.Time("created_at").Default(time.Now),
		field.Time("archived_at").Optional().Nillable(),
		field.Time("superseded_at").Optional().Nillable(),
		field.Time("expires_at").Optional().Nillable(),
	}
}

func (PersonalProfileObservation) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "personal_profile_observations", Checks: map[string]string{
		"personal_profile_observations_user_id_check":   "(user_id > 0 AND user_id <> bot_id)",
		"personal_profile_observations_predicate_check": "(predicate IN ('address', 'interest', 'reply_style'))",
		"personal_profile_observations_value_check":     "(char_length(value) BETWEEN 1 AND 60)",
	}}}
}

func (PersonalProfileObservation) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("source_message_id", "predicate", "value").Unique().StorageKey("personal_profile_observations_source_key"),
		index.Fields("bot_id", "user_id", "predicate", "created_at").Annotations(entsql.DescColumns("created_at")).StorageKey("personal_profile_observations_owner"),
	}
}

func (PersonalProfileObservation) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("bot", BotAccount.Type).Ref("personal_profile_observations").Field("bot_id").Unique().Required().Annotations(entsql.OnDelete("CASCADE")),
		edge.From("source", Message.Type).Ref("personal_profile_observations").Field("source_message_id").Unique().Required().Annotations(entsql.OnDelete("CASCADE")),
		edge.From("authorization", ScopeMemoryAuthorizationEvent.Type).Ref("personal_profile_observations").Field("authorization_event_id").Unique().Required().Annotations(entsql.OnDelete("NO ACTION")),
	}
}
