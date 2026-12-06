UPDATE memories m SET source_conversation_id=c.id
FROM messages s JOIN conversations c ON c.id=s.conversation_id AND c.bot_id=s.bot_id
WHERE s.id=m.source_message_id AND s.bot_id=m.bot_id
  AND (m.source_sender_id IS NULL OR s.sender_id=m.source_sender_id)
  AND m.source_conversation_id IS NULL;

UPDATE memories m SET source_conversation_id=c.id
FROM conversations c
WHERE c.bot_id=m.bot_id AND m.source_conversation_id IS NULL
  AND m.origin='manual' AND m.source_message_id IS NULL AND m.source_sender_id IS NULL AND m.source NOT LIKE 'message:%'
  AND ((m.visibility='group' AND c.kind='group' AND c.target_id::text=m.owner_key)
    OR (m.visibility='private_user' AND c.kind='private' AND c.target_id::text=m.owner_key)
    OR (m.visibility='conversation' AND c.id::text=m.owner_key));

WITH copied AS (
    INSERT INTO memories(memory_id,bot_id,visibility,owner_key,content,category,evidence_kind,
        structured_content,source_conversation_id,source_message_id,source_sender_id,
        origin,subject_type,subject_id,status,created_at,updated_at,expires_at,pinned,archived_at,
        purge_after,archive_reason,archive_previous_status,maintenance_reviewed_at,recall_count,last_recalled_at)
    SELECT o.id,o.bot_id,'conversation',c.id::text,o.value,o.predicate,'self_report',
        jsonb_build_object('profile',true,'portable',o.portable,'explicit',o.explicit),
        c.id,o.source_message_id,o.user_id,'extraction','user',o.user_id::text,
        CASE WHEN o.forget THEN 'deleted' WHEN o.archived_at IS NOT NULL THEN 'archived'
             WHEN o.superseded_at IS NOT NULL THEN 'superseded' ELSE 'active' END,
        o.created_at,GREATEST(o.created_at,o.lifecycle_at,o.superseded_at),o.expires_at,o.pinned,o.archived_at,
        o.purge_after,o.archive_reason,CASE WHEN o.archived_at IS NOT NULL THEN
            CASE WHEN o.superseded_at IS NOT NULL THEN 'superseded' ELSE 'active' END END,
        o.maintenance_reviewed_at,o.recall_count,o.last_recalled_at
    FROM personal_profile_observations o
    JOIN messages s ON s.id=o.source_message_id AND s.bot_id=o.bot_id AND s.sender_id=o.user_id
    JOIN conversations c ON c.id=s.conversation_id AND c.bot_id=s.bot_id
    WHERE s.direction='incoming' AND (c.kind='group' OR c.target_id=o.user_id)
    RETURNING memory_id,source_message_id,expires_at
)
INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id,expires_at)
SELECT gen_random_uuid(),c.memory_id,c.source_message_id,o.authorization_event_id,c.expires_at
FROM copied c JOIN personal_profile_observations o ON o.id=c.memory_id;

INSERT INTO schema_migrations(version,name) VALUES (20261206223001,'unified_memory_backfill');
