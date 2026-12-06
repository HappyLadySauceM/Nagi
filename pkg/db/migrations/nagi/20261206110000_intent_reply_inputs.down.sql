ALTER TABLE message_jobs DROP COLUMN reply_input_state;

DELETE FROM schema_migrations WHERE version=20261206110000;
