-- Reconstruct eligible profiles from current rows so post-switch changes survive.
-- 从当前记忆重建可迁移档案，保留切换后的增量变更。
DELETE FROM personal_profile_observations o
USING messages s, conversations c
WHERE s.id=o.source_message_id AND s.bot_id=o.bot_id AND s.sender_id=o.user_id
  AND c.id=s.conversation_id AND c.bot_id=s.bot_id
  AND s.direction='incoming' AND (c.kind='group' OR c.target_id=o.user_id);

INSERT INTO personal_profile_observations(id,bot_id,user_id,source_message_id,authorization_event_id,predicate,value,
    portable,explicit,forget,created_at,archived_at,superseded_at,expires_at,
    pinned,lifecycle_at,purge_after,archive_reason,maintenance_reviewed_at,recall_count,last_recalled_at)
SELECT m.memory_id,m.bot_id,m.source_sender_id,m.source_message_id,e.authorization_event_id,m.category,m.content,
    false,
    COALESCE((m.structured_content->>'explicit')::boolean,false),m.status='deleted',m.created_at,m.archived_at,
    CASE WHEN m.status='superseded' OR m.archive_previous_status='superseded' THEN m.updated_at END,m.expires_at,
    m.pinned,m.updated_at,m.purge_after,m.archive_reason,m.maintenance_reviewed_at,m.recall_count,m.last_recalled_at
FROM memories m JOIN memory_fact_sources e ON e.memory_id=m.memory_id AND e.message_id=m.source_message_id
WHERE m.structured_content @> '{"profile":true}';

DELETE FROM memories WHERE structured_content @> '{"profile":true}';

-- Legacy group recall cannot bind a personal memory to the current speaker.
-- 旧版群聊召回无法将个人记忆绑定到当前发言人。
UPDATE memories m SET archive_previous_status=m.status,status='archived',archived_at=clock_timestamp(),
    archive_reason='rollback_scope',purge_after=NULL,updated_at=clock_timestamp(),
    authorization_version=m.authorization_version+1
WHERE m.status='active' AND m.subject_type='user'
  AND (m.visibility IN ('group','bot_shared') OR
       (m.visibility='conversation' AND NOT EXISTS (SELECT 1 FROM conversations c
           WHERE c.id::text=m.owner_key AND c.bot_id=m.bot_id AND c.kind='private' AND c.target_id::text=m.subject_id)));

DELETE FROM schema_migrations WHERE version=20261206223001;
