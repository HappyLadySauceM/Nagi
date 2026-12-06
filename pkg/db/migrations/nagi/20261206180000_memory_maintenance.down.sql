-- Keep archived rows readable by administrators without reactivating them.
-- 回滚保留管理员可查的归档条目，保持这些条目停用。
UPDATE memories SET status='superseded' WHERE status='archived';
DROP INDEX memories_due_purge;
ALTER TABLE memories
    DROP CONSTRAINT memories_status_check,
    ADD CONSTRAINT memories_status_check CHECK (status = ANY (ARRAY['candidate'::text,'active'::text,'superseded'::text,'deleted'::text])),
    DROP COLUMN pinned,
    DROP COLUMN archived_at,
    DROP COLUMN purge_after,
    DROP COLUMN archive_reason,
    DROP COLUMN archive_previous_status,
    DROP COLUMN maintenance_reviewed_at,
    DROP COLUMN recall_count,
    DROP COLUMN last_recalled_at;
DROP TABLE forgotten_memories;
DROP TABLE memory_maintenance_runs;

DELETE FROM schema_migrations WHERE version=20261206180000;
