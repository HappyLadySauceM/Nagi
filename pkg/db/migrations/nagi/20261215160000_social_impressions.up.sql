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
CREATE TABLE memory_observations (
  id uuid PRIMARY KEY,
  bot_id bigint NOT NULL,
  conversation_id uuid NOT NULL,
  event_id bigint NOT NULL,
  user_id bigint NOT NULL,
  dimension character varying NOT NULL,
  trait character varying NOT NULL,
  detail character varying NOT NULL,
  observed_at timestamptz NOT NULL,
  state character varying NOT NULL,
  revision bigint NOT NULL
);
CREATE INDEX memory_observations_lookup ON memory_observations (bot_id,user_id,observed_at);
CREATE TABLE memory_observation_sources (
  id uuid PRIMARY KEY,
  observation_id uuid NOT NULL,
  message_id bigint NOT NULL
);
CREATE UNIQUE INDEX memory_observation_sources_identity ON memory_observation_sources (observation_id,message_id);
CREATE TABLE memory_portrait_revisions (
  id uuid PRIMARY KEY,
  bot_id bigint NOT NULL,
  conversation_id uuid NOT NULL,
  user_id bigint NOT NULL,
  observation_id uuid NOT NULL,
  changed_at timestamptz NOT NULL,
  action character varying NOT NULL
);
CREATE INDEX memory_portrait_revisions_lookup ON memory_portrait_revisions (observation_id);
CREATE TABLE memory_relationships (
  id uuid PRIMARY KEY,
  bot_id bigint NOT NULL,
  conversation_id uuid NOT NULL,
  event_id bigint NOT NULL,
  sender_id bigint NOT NULL,
  peer_id bigint NOT NULL,
  message_id bigint NOT NULL,
  target_message_id bigint NOT NULL,
  kind character varying NOT NULL,
  observed_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX memory_relationships_identity ON memory_relationships (message_id,peer_id);
CREATE INDEX memory_relationships_lookup ON memory_relationships (bot_id,conversation_id,observed_at);
INSERT INTO schema_migrations(version,name) VALUES (20261215160000,'social_impressions');
