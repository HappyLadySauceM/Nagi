ALTER TABLE personal_profile_observations
    ADD COLUMN pinned boolean NOT NULL DEFAULT false,
    ADD COLUMN lifecycle_at timestamptz,
    ADD COLUMN purge_after timestamptz,
    ADD COLUMN archive_reason text,
    ADD COLUMN maintenance_reviewed_at timestamptz,
    ADD COLUMN recall_count bigint NOT NULL DEFAULT 0,
    ADD COLUMN last_recalled_at timestamptz;

CREATE INDEX personal_profile_observations_due_purge ON personal_profile_observations(purge_after,id) WHERE purge_after IS NOT NULL;

INSERT INTO schema_migrations(version,name) VALUES (20261206180001,'profile_maintenance');
