CREATE TABLE memory_portraits (
  id uuid PRIMARY KEY,
  bot_id bigint NOT NULL,
  kind character varying NOT NULL,
  subject_id bigint NOT NULL,
  facts_hash bytea NOT NULL,
  summary character varying NOT NULL,
  fact_count bigint NOT NULL
);
CREATE UNIQUE INDEX memory_portrait_subject ON memory_portraits (bot_id, kind, subject_id);
INSERT INTO schema_migrations(version,name) VALUES (20261215060000,'memory_portraits');
