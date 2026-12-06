DROP TABLE forgotten_memory_origins;
DROP TABLE memory_events;
DROP TABLE memory_maintenance_jobs;
ALTER TABLE memory_maintenance_runs DROP COLUMN requested_trigger;
ALTER TABLE memories DROP COLUMN last_effective_use_at, DROP COLUMN effective_use_count;
DELETE FROM schema_migrations WHERE version=20261206230000;
