package contracts

// DigestValidSQL checks the complete ancestry, including sources of earlier summaries.
// DigestValidSQL 检查增量摘要继承的全部来源，任一失效都禁止使用。
const DigestValidSQL = `NOT EXISTS (
 SELECT 1 FROM jsonb_array_elements_text(d.sources || d.pending) src
 LEFT JOIN messages m ON m.id=src.value::bigint AND m.conversation_id=d.conversation_id AND m.bot_id=d.bot_id
 WHERE m.id IS NULL OR m.control_kind<>'' OR (m.sender_id NOT IN (d.bot_id,d.speaker_id) AND (c.kind<>'group' OR m.direction<>'incoming'))
 OR (m.direction='outgoing' AND m.sent_status IS DISTINCT FROM 'sent')
 OR EXISTS(SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=m.id AND j.source_recalled)
 OR (c.kind='group' AND EXISTS(SELECT 1 FROM group_source_recalls r WHERE r.group_id=c.target_id AND r.bot_id=c.bot_id AND r.platform_message_id=m.platform_message_id AND r.sender_id=m.sender_id))
 OR (c.kind='private' AND EXISTS(SELECT 1 FROM private_source_recalls r WHERE r.peer_id=c.target_id AND r.bot_id=c.bot_id AND r.platform_message_id=m.platform_message_id))
 OR m.created_at<=statement_timestamp()-make_interval(days=>NULLIF((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0))
 ) AND EXISTS(SELECT 1 FROM LATERAL (SELECT * FROM scope_policies WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN(0,c.target_id) ORDER BY scope_id DESC LIMIT 1) p
 WHERE p.enabled AND p.store_messages AND p.allow_history_read AND p.version=d.policy_version AND p.reply_mode='intent_based' AND p.updated_at<=d.updated_at)`
