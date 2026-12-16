ALTER TABLE memory_observation_sources ADD COLUMN retained_platform_id bigint NULL;
INSERT INTO schema_migrations(version,name) VALUES (20261216060000,'retained_observation');
