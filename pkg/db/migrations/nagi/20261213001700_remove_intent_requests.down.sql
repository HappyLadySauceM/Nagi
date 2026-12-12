-- Restore the legacy structure. A backup is required to recover retired requests and scrubbed history.
-- 恢复旧表结构。如需恢复删除的等待记录和清理的历史内容，请使用数据库备份。
-- create "intent_requests" table
CREATE TABLE "intent_requests" (
  "id" uuid NOT NULL,
  "scope_type" text NOT NULL,
  "scope_id" bigint NOT NULL,
  "state" text NOT NULL DEFAULT 'open',
  "reason_code" text NOT NULL DEFAULT '',
  "scene_id" text NOT NULL DEFAULT '',
  "total_score" integer NOT NULL DEFAULT 0,
  "scores" jsonb NULL,
  "merged_message_ids" jsonb NULL,
  "last_message_id" bigint NOT NULL DEFAULT 0,
  "wait_started_at" timestamptz NOT NULL DEFAULT now(),
  "wait_expires_at" timestamptz NOT NULL DEFAULT now(),
  "reevaluations" integer NOT NULL DEFAULT 0,
  "state_version" integer NOT NULL DEFAULT 0,
  "created_at" timestamptz NOT NULL DEFAULT now(),
  "updated_at" timestamptz NOT NULL DEFAULT now(),
  "bot_id" bigint NOT NULL,
  "conversation_id" uuid NOT NULL,
  "origin_job_id" bigint NOT NULL,
  "origin_sender_id" bigint NOT NULL DEFAULT 0,
  "thread_key" text NOT NULL DEFAULT '',
  "evidence_cursor" bigint NOT NULL DEFAULT 0,
  PRIMARY KEY ("id"),
  CONSTRAINT "intent_requests_bot_accounts_intent_requests_bot_id" FOREIGN KEY ("bot_id") REFERENCES "bot_accounts" ("bot_id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "intent_requests_conversations_intent_requests_conversation_id" FOREIGN KEY ("conversation_id") REFERENCES "conversations" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "intent_requests_message_jobs_intent_requests" FOREIGN KEY ("origin_job_id") REFERENCES "message_jobs" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "intent_requests_reevaluations_check" CHECK (reevaluations >= 0),
  CONSTRAINT "intent_requests_scope_type_check" CHECK (scope_type = ANY (ARRAY['group'::text, 'private'::text])),
  CONSTRAINT "intent_requests_state_check" CHECK (state = ANY (ARRAY['open'::text, 'cancelled'::text, 'done'::text])),
  CONSTRAINT "intent_requests_state_version_check" CHECK (state_version >= 0)
);
CREATE UNIQUE INDEX intent_requests_origin_job_key ON intent_requests(origin_job_id);
CREATE UNIQUE INDEX intent_requests_open_thread_key ON intent_requests(bot_id,scope_type,scope_id,thread_key,origin_sender_id) WHERE state='open';

DELETE FROM schema_migrations WHERE version=20261213001700;
