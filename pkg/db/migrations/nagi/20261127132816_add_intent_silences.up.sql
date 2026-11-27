-- create "intent_silences" table
CREATE TABLE "intent_silences" (
  "id" uuid NOT NULL,
  "scope_type" text NOT NULL,
  "scope_id" bigint NOT NULL,
  "user_id" bigint NOT NULL,
  "state" text NOT NULL DEFAULT 'active',
  "expires_at" timestamptz NOT NULL DEFAULT now(),
  "source_message_id" bigint NOT NULL DEFAULT 0,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  "bot_id" bigint NOT NULL,
  "conversation_id" uuid NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "intent_silences_bot_accounts_intent_silences_bot_id" FOREIGN KEY ("bot_id") REFERENCES "bot_accounts" ("bot_id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "intent_silences_conversations_intent_silences_conversation_id" FOREIGN KEY ("conversation_id") REFERENCES "conversations" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "intent_silences_scope_type_check" CHECK (scope_type = ANY (ARRAY['group'::text, 'private'::text])),
  CONSTRAINT "intent_silences_state_check" CHECK (state = ANY (ARRAY['active'::text, 'lifted'::text]))
);
-- create index "intent_silences_directed_key" to table: "intent_silences"
CREATE UNIQUE INDEX "intent_silences_directed_key" ON "intent_silences" ("bot_id", "scope_type", "scope_id", "user_id") WHERE (state = 'active'::text);

INSERT INTO schema_migrations(version,name) VALUES (20261127132816,'add_intent_silences');
