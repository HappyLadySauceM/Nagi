-- Release only archives created by this migration's application lifecycle.
-- 仅解除由本版本应用生命周期创建的归档。
UPDATE personal_profile_observations SET archived_at=NULL WHERE purge_after IS NOT NULL;
DROP INDEX personal_profile_observations_due_purge;
ALTER TABLE personal_profile_observations
    DROP COLUMN pinned,
    DROP COLUMN lifecycle_at,
    DROP COLUMN purge_after,
    DROP COLUMN archive_reason,
    DROP COLUMN maintenance_reviewed_at,
    DROP COLUMN recall_count,
    DROP COLUMN last_recalled_at;

DELETE FROM schema_migrations WHERE version=20261206180001;
