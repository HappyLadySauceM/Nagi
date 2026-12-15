package nagi

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

type MemoryImpressionJob struct{ ent.Schema }

func (MemoryImpressionJob) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.Int64("bot_id"),
		field.UUID("conversation_id", uuid.UUID{}),
		field.Int64("event_id"),
		field.Int64("message_id"),
		field.Time("due"),
		field.Int("attempts"),
		field.UUID("lease", uuid.UUID{}),
		field.String("status"),
	}
}
func (MemoryImpressionJob) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("message_id").Unique().StorageKey("memory_impression_jobs_identity"),
		index.Fields("status", "due").StorageKey("memory_impression_jobs_lookup"),
	}
}

type MemoryObservation struct{ ent.Schema }

func (MemoryObservation) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.Int64("bot_id"),
		field.UUID("conversation_id", uuid.UUID{}),
		field.Int64("event_id"),
		field.Int64("user_id"),
		field.String("dimension"),
		field.String("trait"),
		field.String("detail"),
		field.Time("observed_at"),
		field.String("state"),
		field.Int64("revision"),
	}
}
func (MemoryObservation) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("bot_id", "user_id", "observed_at").StorageKey("memory_observations_lookup"),
	}
}

type MemoryObservationSource struct{ ent.Schema }

func (MemoryObservationSource) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.UUID("observation_id", uuid.UUID{}),
		field.Int64("message_id"),
	}
}
func (MemoryObservationSource) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("observation_id", "message_id").Unique().StorageKey("memory_observation_sources_identity"),
	}
}

type MemoryPortraitRevision struct{ ent.Schema }

func (MemoryPortraitRevision) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.Int64("bot_id"),
		field.UUID("conversation_id", uuid.UUID{}),
		field.Int64("user_id"),
		field.UUID("observation_id", uuid.UUID{}),
		field.Time("changed_at"),
		field.String("action"),
	}
}
func (MemoryPortraitRevision) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("observation_id").StorageKey("memory_portrait_revisions_lookup"),
	}
}

type MemoryRelationship struct{ ent.Schema }

func (MemoryRelationship) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}),
		field.Int64("bot_id"),
		field.UUID("conversation_id", uuid.UUID{}),
		field.Int64("event_id"),
		field.Int64("sender_id"),
		field.Int64("peer_id"),
		field.Int64("message_id"),
		field.Int64("target_message_id"),
		field.String("kind"),
		field.Time("observed_at"),
	}
}
func (MemoryRelationship) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("message_id", "peer_id").Unique().StorageKey("memory_relationships_identity"),
		index.Fields("bot_id", "conversation_id", "observed_at").StorageKey("memory_relationships_lookup"),
	}
}
