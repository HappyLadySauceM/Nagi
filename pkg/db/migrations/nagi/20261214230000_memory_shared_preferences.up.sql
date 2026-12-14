CREATE TABLE "memory_shared_preferences" (
  "id" uuid NOT NULL,
  "fact_version" bigint NOT NULL DEFAULT 0,
  "source_message_id" bigint NOT NULL DEFAULT 0,
  "authorization_event_id" bigint NOT NULL DEFAULT 0,
  "verification_version" bigint NOT NULL DEFAULT 0,
  "category" text NOT NULL DEFAULT '',
  "value" text NOT NULL DEFAULT '',
  "source_digest" text NOT NULL DEFAULT '',
  "disabled" boolean NOT NULL DEFAULT false,
  "retry_after" timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
  "memory_id" uuid NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "memory_shared_preferences_memories_shared_preference" FOREIGN KEY ("memory_id") REFERENCES "memories" ("memory_id") ON UPDATE NO ACTION ON DELETE CASCADE
);

CREATE UNIQUE INDEX "memory_shared_preferences_memory_id_key" ON "memory_shared_preferences" ("memory_id");

INSERT INTO schema_migrations(version,name) VALUES (20261214230000,'memory_shared_preferences');
