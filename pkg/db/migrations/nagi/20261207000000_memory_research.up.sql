-- create "memory_research_studies" table
CREATE TABLE "memory_research_studies" (
  "id" uuid NOT NULL,
  "bot_id" bigint NOT NULL,
  "protocol_hash" text NOT NULL,
  "approved_at" timestamptz NOT NULL DEFAULT now(),
  "starts_at" timestamptz NOT NULL,
  "ends_at" timestamptz NOT NULL,
  "baseline_at" timestamptz NULL,
  "follow_up_at" timestamptz NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "memory_research_study_bounds_check" CHECK ((bot_id > 0) AND (length(protocol_hash) = 64) AND (starts_at < ends_at))
);
-- create "memory_research_participants" table
CREATE TABLE "memory_research_participants" (
  "id" uuid NOT NULL,
  "subject_id" bigint NOT NULL,
  "challenge_hash" text NOT NULL,
  "expires_at" timestamptz NOT NULL,
  "confirmed_at" timestamptz NULL,
  "confirmation_message_id" bigint NULL,
  "revoked_at" timestamptz NULL,
  "baseline" jsonb NULL,
  "follow_up" jsonb NULL,
  "study_id" uuid NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "memory_research_participants_memory_research_studies_participan" FOREIGN KEY ("study_id") REFERENCES "memory_research_studies" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "memory_research_participant_identity_check" CHECK ((subject_id > 0) AND (length(challenge_hash) = 64)),
  CONSTRAINT "memory_research_participant_proof_check" CHECK (((confirmed_at IS NULL) = (confirmation_message_id IS NULL)) AND ((confirmation_message_id IS NULL) OR (confirmation_message_id <> 0)))
);
-- create index "memory_research_participant_challenge" to table: "memory_research_participants"
CREATE UNIQUE INDEX "memory_research_participant_challenge" ON "memory_research_participants" ("challenge_hash");
-- create index "memory_research_participant_identity" to table: "memory_research_participants"
CREATE UNIQUE INDEX "memory_research_participant_identity" ON "memory_research_participants" ("study_id", "subject_id");

INSERT INTO schema_migrations(version,name) VALUES (20261207000000,'memory_research');
