-- The old queue is derived from messages. Restore the pre-upgrade backup to recover old leases.
-- 旧队列由消息派生，原租约仅能从升级前备份恢复。
ALTER TABLE memory_extraction_jobs ADD COLUMN learning_report jsonb;
UPDATE memory_extraction_jobs j SET learning_report=jsonb_build_object('previous',status),status='pending',attempts=0,round_attempts=0,expedited=false,
 next_run_at=now(),claim_token=NULL,lease_expires_at=NULL,last_error_code=NULL,extraction_payload=NULL
 WHERE message_id IS NOT NULL AND EXISTS(SELECT FROM messages m JOIN conversations c ON c.id=m.conversation_id
 JOIN LATERAL (SELECT * FROM scope_policies WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN(0,c.target_id) ORDER BY scope_id DESC LIMIT 1) p
 ON p.enabled AND p.allow_memory_read AND p.allow_history_read AND p.store_messages AND p.allow_memory_write AND p.reply_mode<>'observe_only'
 WHERE m.id=j.message_id AND m.memory_authorization_event_id=j.authorization_event_id);
UPDATE memories m SET status='archived',archived_at=now(),archive_previous_status=status,archive_reason='v5_review',authorization_version=authorization_version+1,updated_at=now()
 WHERE status IN ('active','candidate') AND origin='extraction' AND NOT pinned AND NOT COALESCE(structured_content @> '{"protected":true}',false)
 AND NOT COALESCE(structured_content @> '{"corrected":true}',false)
 AND EXISTS(SELECT FROM memory_extraction_jobs j WHERE j.message_id=m.source_message_id AND learning_report IS NOT NULL);
DROP TABLE memory_impression_jobs;
INSERT INTO schema_migrations(version,name) VALUES (20261215170000,'topic_learning');
