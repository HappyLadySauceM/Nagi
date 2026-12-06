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
	"github.com/google/uuid"
)

// MemoryResearchStudy fixes the approved protocol and observation window.
// MemoryResearchStudy 固定已批准的研究协议和观察窗口。
type MemoryResearchStudy struct{ ent.Schema }

func (MemoryResearchStudy) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.Int64("bot_id"),
		field.String("protocol_hash").SchemaType(map[string]string{"postgres": "text"}),
		field.Time("approved_at").Default(time.Now).Annotations(entsql.DefaultExpr("now()")),
		field.Time("starts_at"),
		field.Time("ends_at"),
		field.Time("baseline_at").Optional().Nillable(),
		field.Time("follow_up_at").Optional().Nillable(),
	}
}

func (MemoryResearchStudy) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "memory_research_studies", Checks: map[string]string{
		"memory_research_study_bounds_check": "(bot_id > 0 AND length(protocol_hash) = 64 AND starts_at < ends_at)",
	}}}
}

func (MemoryResearchStudy) Edges() []ent.Edge {
	return []ent.Edge{edge.To("participants", MemoryResearchParticipant.Type)}
}

// MemoryResearchParticipant isolates individual consent and checkpoints from ordinary memory.
// MemoryResearchParticipant 将个人研究同意和观察快照与普通记忆分开。
type MemoryResearchParticipant struct{ ent.Schema }

func (MemoryResearchParticipant) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.UUID("study_id", uuid.UUID{}),
		field.Int64("subject_id"),
		field.String("challenge_hash").SchemaType(map[string]string{"postgres": "text"}),
		field.Time("expires_at"),
		field.Time("confirmed_at").Optional().Nillable(),
		field.Int64("confirmation_message_id").Optional().Nillable(),
		field.Time("revoked_at").Optional().Nillable(),
		field.JSON("baseline", json.RawMessage{}).Optional(),
		field.JSON("follow_up", json.RawMessage{}).Optional(),
	}
}

func (MemoryResearchParticipant) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "memory_research_participants", Checks: map[string]string{
		"memory_research_participant_identity_check": "(subject_id > 0 AND length(challenge_hash) = 64)",
		"memory_research_participant_proof_check":    "((confirmed_at IS NULL) = (confirmation_message_id IS NULL) AND (confirmation_message_id IS NULL OR confirmation_message_id <> 0))",
	}}}
}

func (MemoryResearchParticipant) Edges() []ent.Edge {
	return []ent.Edge{edge.From("study", MemoryResearchStudy.Type).Ref("participants").Field("study_id").Required().Unique().Annotations(entsql.OnDelete("CASCADE"))}
}

func (MemoryResearchParticipant) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("study_id", "subject_id").Unique().StorageKey("memory_research_participant_identity"),
		index.Fields("challenge_hash").Unique().StorageKey("memory_research_participant_challenge"),
	}
}
