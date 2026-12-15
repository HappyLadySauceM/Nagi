CREATE TABLE memory_impression_jobs (
  id uuid PRIMARY KEY,
  bot_id bigint NOT NULL,
  conversation_id uuid NOT NULL,
  event_id bigint NOT NULL,
  message_id bigint NOT NULL,
  due timestamptz NOT NULL,
  attempts bigint NOT NULL,
  lease uuid NOT NULL,
  status character varying NOT NULL
);
CREATE UNIQUE INDEX memory_impression_jobs_identity ON memory_impression_jobs (message_id);
CREATE INDEX memory_impression_jobs_lookup ON memory_impression_jobs (status,due);
UPDATE memories SET status=archive_previous_status,archive_previous_status=NULL,archive_reason=NULL,archived_at=NULL WHERE archive_reason='v5_review';
UPDATE memory_extraction_jobs SET status=learning_report->>'previous' WHERE learning_report ? 'previous' AND status='pending' AND learning_report->>'previous' IN ('done','failed','cancelled');
ALTER TABLE memory_extraction_jobs DROP COLUMN learning_report;
DELETE FROM schema_migrations WHERE version=20261215170000;
