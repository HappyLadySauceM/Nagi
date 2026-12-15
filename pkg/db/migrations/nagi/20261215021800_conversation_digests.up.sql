-- create "conversation_digests" table
CREATE TABLE "conversation_digests" (
  "id" uuid NOT NULL,
  "bot_id" bigint NOT NULL,
  "conversation_id" uuid NOT NULL,
  "speaker_id" bigint NOT NULL,
  "policy_version" bigint NOT NULL,
  "model_version" bigint NOT NULL,
  "model_id" character varying NOT NULL,
  "anchor_id" bigint NOT NULL,
  "revision" bigint NOT NULL,
  "digest" jsonb NOT NULL,
  "sources" jsonb NOT NULL,
  "pending" jsonb NOT NULL,
  "retry_at" timestamptz NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("id")
);
-- create index "conversation_digest_owner" to table: "conversation_digests"
CREATE UNIQUE INDEX "conversation_digest_owner" ON "conversation_digests" ("bot_id", "conversation_id", "speaker_id");
INSERT INTO schema_migrations(version,name) VALUES (20261215021800,'conversation_digests');
