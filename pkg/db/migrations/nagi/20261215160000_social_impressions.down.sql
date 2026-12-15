DROP TABLE memory_relationships;
DROP TABLE memory_portrait_revisions;
DROP TABLE memory_observation_sources;
DROP TABLE memory_observations;
DROP TABLE memory_impression_jobs;
DELETE FROM schema_migrations WHERE version=20261215160000;
