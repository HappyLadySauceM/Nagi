-- BREAKING CHANGE: the deleted derived data can only be recovered from a pre-upgrade backup.
-- 破坏性变更：清除的派生数据只能从升级前的备份恢复。
-- Convert old soft-deleted facts and profile observations into durable
-- source tombstones before dropping the old rows.
-- 删除旧条目前，将旧软删除事实和档案观察转换为持久的来源遗忘标记。
INSERT INTO forgotten_memory_origins(id,memory_id,message_id,category,subject_type,subject_id)
SELECT gen_random_uuid(),m.memory_id,s.message_id,COALESCE(m.category,''),COALESCE(m.subject_type,''),COALESCE(m.subject_id,'')
FROM memories m
CROSS JOIN LATERAL (
    SELECT m.source_message_id AS message_id WHERE m.source_message_id IS NOT NULL
    UNION
    SELECT f.message_id FROM memory_fact_sources f WHERE f.memory_id=m.memory_id
) s
WHERE m.status='deleted'
ON CONFLICT(memory_id,message_id) DO NOTHING;

INSERT INTO forgotten_memory_origins(id,memory_id,message_id,category,subject_type,subject_id)
SELECT gen_random_uuid(),id,source_message_id,'','user',user_id::text
FROM personal_profile_observations WHERE forget
ON CONFLICT(memory_id,message_id) DO NOTHING;

-- Also retain fingerprints so a different source cannot revive a known deletion.
-- 同时保留事实指纹，防止从另一条来源重学已遗忘的内容。
WITH fingerprints AS (
    SELECT 'group' AS kind,
        encode(sha256(convert_to(jsonb_build_array(bot_id::text,owner_key,
            COALESCE(subject_type,''),COALESCE(subject_id,''),btrim(content))::text,'UTF8')),'hex') AS fingerprint,
        updated_at AS forgotten_at
    FROM memories WHERE status='deleted' AND visibility='group'
        AND NOT COALESCE(structured_content @> '{"profile":true}',false)
    UNION ALL
    SELECT 'profile',
        encode(sha256(convert_to(jsonb_build_array(bot_id::text,subject_id,category,
            lower(btrim(content)),source_conversation_id::text)::text,'UTF8')),'hex'), updated_at
    FROM memories WHERE status='deleted' AND structured_content @> '{"profile":true}'
        AND subject_type='user' AND subject_id IS NOT NULL AND category IS NOT NULL AND source_conversation_id IS NOT NULL
    UNION ALL
    SELECT 'profile',
        encode(sha256(convert_to(jsonb_build_array(o.bot_id::text,o.user_id::text,o.predicate,
            lower(btrim(o.value)),m.conversation_id::text)::text,'UTF8')),'hex'), GREATEST(o.created_at,o.lifecycle_at)
    FROM personal_profile_observations o JOIN messages m ON m.id=o.source_message_id
    WHERE o.forget
)
INSERT INTO forgotten_memories(id,kind,fingerprint,reason,forgotten_at,permanent)
SELECT gen_random_uuid(),kind,fingerprint,'manual',max(forgotten_at),true
FROM fingerprints GROUP BY kind,fingerprint
ON CONFLICT(kind,fingerprint) DO NOTHING;

TRUNCATE TABLE
    memories, memory_fact_sources, memory_replacements, personal_profile_observations,
    memory_extraction_jobs, memory_extraction_cursors,
    intent_decisions, intent_decision_steps, intent_decision_snapshots,
    intent_decision_runs, intent_run_events, intent_stream_heads, intent_replay_evaluations,
    intent_interactions, intent_interaction_turns, intent_interaction_receipts,
    group_topics, group_topic_routes, group_topic_route_candidates, group_topic_inputs,
    agent_run_budgets;

-- Keep the audit events when discarding the associated maintenance jobs.
-- 清理维护任务时保留关联的审计事件。
UPDATE memory_events SET job_id=NULL WHERE job_id IS NOT NULL;
DELETE FROM memory_maintenance_jobs;
DELETE FROM memory_maintenance_runs;

-- Old facts cannot authorize disclosure. Keep proposal identity, consent events,
-- and any earlier revocation reason or timestamp for audit and deduplication.
-- 旧事实不能再授权披露。保留提案身份、同意事件与既有撤回来源和时间，用于审计及去重。
UPDATE memory_consent_proposals
SET status='invalidated', state_version=state_version+1
WHERE status IN ('pending','confirmed');
UPDATE memory_consent_grants
SET revoked_at=statement_timestamp(), revocation_source='v4_reset', state_version=state_version+1
WHERE revoked_at IS NULL;

-- Keep immutable routing and delivery identity. A prepared send never went out;
-- an unconfirmed in-flight send may have gone out and must never be retried.
-- 保留路由和投递标识。待发送记录尚未投递，发送中且未确认的记录可能已投递，禁止重发。
UPDATE agent_outbound_messages
SET status=CASE WHEN status='prepared' THEN 'cancelled'
                WHEN status='sending' AND platform_message_id<>0 AND platform_receipt_at IS NOT NULL THEN 'sent'
                WHEN status='sending' THEN 'unknown' ELSE status END,
    error_code=CASE WHEN status='sending' AND platform_message_id<>0 AND platform_receipt_at IS NOT NULL THEN NULL
                    WHEN status IN ('prepared','sending') THEN 'v4_reset' ELSE error_code END,
    focus_claim_job_id=NULL, focus_consumed_by=NULL,
    resume_digest=NULL, memory_dependencies=NULL, send_permit=NULL, resume_result=NULL,
    payload=payload - ARRAY['interaction_focus','consent_read_digest','lease_recoveries'];
-- Preserve settled delivery outcomes and audit correlation. Clear conversation
-- state and stop only jobs that could still be picked up by a worker.
-- 保留已落定的投递结果及审计关联。清空会话任务状态，只终止可能被 worker 重新取走的任务。
UPDATE message_jobs SET reply_input_state='{}'::jsonb, delivery_continuation=false
WHERE reply_input_state<>'{}'::jsonb OR delivery_continuation;

UPDATE message_jobs
SET status='cancelled', last_error_code='v4_reset', claim_token=NULL, lease_expires_at=NULL,
    updated_at=statement_timestamp()
WHERE status IN ('pending','processing');

INSERT INTO schema_migrations(version,name) VALUES (20261214190000,'v4_reset_derived_state');
