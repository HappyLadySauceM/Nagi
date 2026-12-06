ALTER TABLE message_jobs ADD COLUMN reply_input_state jsonb NOT NULL DEFAULT '{}'::jsonb;

INSERT INTO schema_migrations(version,name) VALUES (20261206110000,'intent_reply_inputs');
