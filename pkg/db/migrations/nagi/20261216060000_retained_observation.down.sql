-- Downgrade disables retained observations. Restore linkage from the pre-downgrade backup.
-- 降级丢失留存标识，需从降级前的备份恢复关联。
ALTER TABLE memory_observation_sources DROP COLUMN retained_platform_id;
DELETE FROM schema_migrations WHERE version=20261216060000;
