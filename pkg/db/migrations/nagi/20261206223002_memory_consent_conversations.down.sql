-- Fact grants and pending proposals must be renewed after dropping the stable destination.
-- 降级删除稳定目标后，已有事实授权和待确认请求需要重新建立。
UPDATE memory_consent_grants SET revoked_at=clock_timestamp(),revocation_source='conversation_binding_rollback',
    state_version=state_version+1 WHERE revoked_at IS NULL;
UPDATE memory_consent_proposals SET status='invalidated',state_version=state_version+1 WHERE status='pending';

ALTER TABLE memory_consent_grants DROP COLUMN target_conversation_id;
ALTER TABLE memory_consent_proposals DROP COLUMN target_conversations;
DELETE FROM schema_migrations WHERE version=20261206223002;
