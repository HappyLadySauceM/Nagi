\set ON_ERROR_STOP on
BEGIN READ ONLY;
SET LOCAL statement_timeout = '30s';

WITH jobs AS MATERIALIZED (
    SELECT j.id, c.id AS conversation_id, c.kind, m.created_at,
           (to_jsonb(j)->>'ingress_received_at')::timestamptz AS received_at,
           EXISTS (
               SELECT 1 FROM jsonb_array_elements(m.segments) s
               WHERE s->>'type' IN ('image','record','video','file','mface')
           ) AS has_media
    FROM messages m
    JOIN message_jobs j ON j.incoming_message_id=m.id
    JOIN conversations c ON c.id=m.conversation_id
    WHERE m.direction='incoming' AND m.control_kind=''
      AND coalesce((to_jsonb(j)->>'ingress_received_at')::timestamptz,m.created_at) >= :'since'::timestamptz
      AND coalesce((to_jsonb(j)->>'ingress_received_at')::timestamptz,m.created_at) < :'until'::timestamptz
      AND c.kind='group'
), claims AS MATERIALIZED (
    SELECT j.id, min(r.started_at) AS first_run, min(r.config_version) AS config_version,
           count(DISTINCT r.config_version) AS config_versions,
           bool_or(r.error_code='wait_rescheduled') AS rescheduled,
           (array_agg((e.input->>'ready_at')::timestamptz ORDER BY r.started_at))[1] AS first_ready,
           (array_agg((e.input->>'claimed_at')::timestamptz ORDER BY r.started_at))[1] AS first_claim,
           sum(extract(epoch FROM ((e.input->>'claimed_at')::timestamptz -
                                    (e.input->>'ready_at')::timestamptz)) * 1000) AS eligible_queue_ms
    FROM jobs j
    JOIN ai_audit_runs r ON r.job_id=j.id
    LEFT JOIN ai_audit_events e ON e.run_id=r.id AND e.stage='worker.process'
    GROUP BY j.id
), attempts AS MATERIALIZED (
    SELECT r.job_id,
           sum((e.output#>>'{metrics,Milliseconds}')::numeric)
               FILTER (WHERE e.stage='memory.topics' AND e.output#>>'{metrics,Stage}'='intent') AS topics_ms,
           count(*) FILTER (WHERE e.stage='memory.topics' AND e.output#>>'{metrics,Stage}'='intent') AS topics_runs,
           max(e.finished_at) FILTER (WHERE e.stage='intent.decision' AND e.status='succeeded') AS decision_end,
           min(e.started_at) FILTER (WHERE e.stage='agent.generation') AS generation_start,
           count(*) FILTER (WHERE e.stage='tool.execute') AS tool_calls,
           bool_or((e.input->>'plain_reply')::boolean)
               FILTER (WHERE e.stage='agent.context') AS plain_reply,
           bool_or(e.stage='tool.execute' AND (e.input->>'tool' LIKE 'media.%'
                   OR e.input->>'tool'='qq.send_voice_current')) AS media_tool,
           sum((e.output#>>'{decision,LatencyMS}')::numeric)
               FILTER (WHERE e.stage='intent.decision') AS intent_semantic_ms,
           sum((e.output#>>'{phase_ms,memory_recall}')::numeric)
               FILTER (WHERE e.stage='agent.context') AS memory_ms,
           sum((e.output#>>'{phase_ms,current_media}')::numeric)
               FILTER (WHERE e.stage='agent.context') AS current_media_ms,
           sum((e.output#>>'{phase_ms,history_media}')::numeric)
               FILTER (WHERE e.stage='agent.context') AS history_media_ms,
           min((e.output->>'first_text_at')::timestamptz)
               FILTER (WHERE e.stage='agent.generation') AS first_text_at,
           min(extract(epoch FROM ((e.output->>'first_text_at')::timestamptz -
                                    e.started_at)) * 1000)
               FILTER (WHERE e.stage='agent.generation') AS generation_first_text_ms,
           min((e.input->>'first_sendable_at')::timestamptz)
               FILTER (WHERE e.stage='outbound.deliver') AS first_sendable_at,
           sum(extract(epoch FROM (e.finished_at-r.started_at)) * 1000)
               FILTER (WHERE e.stage='intent.decision' AND e.status='succeeded') AS worker_to_decision_ms,
           sum(extract(epoch FROM (e.finished_at-e.started_at)) * 1000)
               FILTER (WHERE e.stage='agent.generation' AND e.status='succeeded') AS generation_ms,
           sum(nullif((e.output->>'input_usage')::numeric,0))
               FILTER (WHERE e.stage='agent.generation' AND e.status='succeeded') AS generation_input_tokens,
           sum(nullif((e.output->>'output_usage')::numeric,0))
               FILTER (WHERE e.stage='agent.generation' AND e.status='succeeded') AS generation_output_tokens
    FROM claims j
    JOIN ai_audit_runs r ON r.job_id=j.id
    JOIN ai_audit_events e ON e.run_id=r.id
    GROUP BY r.job_id
), source_messages AS MATERIALIZED (
    SELECT j.id, o.status, o.platform_message_id, o.updated_at,
           (to_jsonb(o)->>'platform_receipt_at')::timestamptz AS receipt_at
    FROM jobs j
    JOIN agent_outbound_messages o ON o.job_id=j.id AND o.conversation_id=j.conversation_id
    JOIN conversations c ON c.id=j.conversation_id AND c.kind=o.target_kind AND c.target_id=o.target_id
), deliveries AS MATERIALIZED (
    SELECT id, array_agg(DISTINCT status) AS statuses,
           count(*) FILTER (WHERE ok) AS confirmed,
           count(receipt_at) FILTER (WHERE ok) AS timed,
           min(receipt_at) FILTER (WHERE ok) AS first_receipt,
           max(receipt_at) FILTER (WHERE ok) AS last_receipt,
           min(updated_at) FILTER (WHERE ok) AS first_settlement,
           max(updated_at) FILTER (WHERE ok) AS last_settlement
    FROM (SELECT *, status='sent' AND platform_message_id<>0 AS ok FROM source_messages) m
    GROUP BY id
), observations AS (
    SELECT j.*, CASE WHEN r.config_versions=1 THEN r.config_version END AS config_version,
           r.first_run, r.first_ready, r.first_claim, r.eligible_queue_ms, a.*,
           i.decision, i.dialogue, d.statuses, d.confirmed, d.first_settlement, d.last_settlement,
           CASE WHEN d.confirmed=d.timed THEN d.first_receipt END AS first_receipt,
           CASE WHEN d.confirmed=d.timed THEN d.last_receipt END AS last_receipt,
           (COALESCE(r.rescheduled,false) OR EXISTS (
               SELECT 1 FROM intent_decisions i WHERE i.job_id=j.id AND i.decision='defer'
           )) AS historical_wait,
           EXISTS (
               SELECT 1
               FROM ai_audit_runs prev
               WHERE prev.conversation_id=j.conversation_id AND prev.job_id<>j.id
                 AND prev.started_at <= coalesce(j.received_at,j.created_at)
                 AND prev.finished_at > coalesce(j.received_at,j.created_at)
           ) AS queued_while_same_group_busy
    FROM jobs j
    JOIN claims r ON r.id=j.id
    LEFT JOIN attempts a ON a.job_id=j.id
    LEFT JOIN deliveries d ON d.id=j.id
    LEFT JOIN LATERAL (
        SELECT i.decision, s.input#>'{group_participation_freeze,dialogue}' AS dialogue
        FROM intent_decisions i
        LEFT JOIN intent_decision_snapshots s ON s.decision_id=i.id
        WHERE i.job_id=j.id ORDER BY i.id DESC LIMIT 1
    ) i ON true
), cohorts AS (
    SELECT x.*, cohort.name AS cohort
    FROM observations x
    CROSS JOIN LATERAL (
        SELECT 'all' AS name UNION ALL
        SELECT 'decision_' || coalesce(decision,'missing')
        UNION ALL SELECT 'delivery_' || unnest(statuses)
        UNION ALL SELECT 'reply_unconfirmed' WHERE decision='reply' AND coalesce(confirmed,0)=0
        UNION ALL SELECT 'review_' || (dialogue->>'review_status') WHERE dialogue ? 'review_status'
        UNION ALL SELECT 'intent_failure' WHERE coalesce(dialogue->>'failure_reason','')<>''
        UNION ALL SELECT 'ordinary_text' WHERE NOT historical_wait AND NOT queued_while_same_group_busy
            AND NOT has_media AND NOT coalesce(media_tool,false) AND tool_calls=0 AND confirmed>0
            AND coalesce(plain_reply,true)
        UNION ALL SELECT 'tool_media' WHERE has_media OR media_tool
        UNION ALL SELECT 'historical_wait' WHERE historical_wait
        UNION ALL SELECT 'same_group_busy_at_ingress' WHERE queued_while_same_group_busy
    ) cohort
)
SELECT cohort, config_version, metric, count(*) AS jobs, count(value) FILTER (WHERE value>=0) AS n,
       round((percentile_cont(0.50) WITHIN GROUP (ORDER BY value) FILTER (WHERE value>=0))::numeric,1) AS p50,
       round((percentile_cont(0.95) WITHIN GROUP (ORDER BY value) FILTER (WHERE value>=0))::numeric,1) AS p95
FROM cohorts
CROSS JOIN LATERAL (VALUES
    ('ingress_to_first_ready_ms', extract(epoch FROM (first_ready-received_at)) * 1000),
    ('initial_ready_to_claim_ms', extract(epoch FROM (first_claim-first_ready)) * 1000),
    ('all_attempts_ready_to_claim_ms', eligible_queue_ms),
    ('stored_to_worker_legacy_ms', extract(epoch FROM (first_run-created_at)) * 1000),
    ('intent_topics_ms', topics_ms),
    ('intent_topics_runs', topics_runs),
    ('intent_first_ms', (dialogue->>'first_latency_ms')::numeric),
    ('intent_review_ms', (dialogue->>'review_latency_ms')::numeric),
    ('intent_input_used', (dialogue#>>'{input_used,0}')::numeric),
    ('intent_requests', (dialogue->>'semantic_requests')::numeric),
    ('decision_to_generation_ms', extract(epoch FROM (generation_start-decision_end)) * 1000),
    ('first_text_to_receipt_ms', extract(epoch FROM (first_receipt-first_text_at)) * 1000),
    ('intent_semantic_ms', intent_semantic_ms),
    ('worker_to_decision_ms', worker_to_decision_ms),
    ('memory_recall_ms', memory_ms),
    ('current_media_ms', current_media_ms),
    ('history_media_ms', history_media_ms),
    ('generation_ms', generation_ms),
    ('generation_first_text_ms', generation_first_text_ms),
    ('ingress_to_first_text_ms', extract(epoch FROM (first_text_at-received_at)) * 1000),
    ('ingress_to_first_sendable_ms', extract(epoch FROM (first_sendable_at-received_at)) * 1000),
    ('ingress_to_first_qq_receipt_ms', extract(epoch FROM (first_receipt-received_at)) * 1000),
    ('ingress_to_last_qq_receipt_ms', extract(epoch FROM (last_receipt-received_at)) * 1000),
    ('stored_to_first_settlement_legacy_ms', extract(epoch FROM (first_settlement-created_at)) * 1000),
    ('stored_to_last_settlement_legacy_ms', extract(epoch FROM (last_settlement-created_at)) * 1000),
    ('confirmed_source_deliveries', coalesce(confirmed,0)),
    ('tool_calls', tool_calls),
    ('generation_input_tokens', generation_input_tokens),
    ('generation_output_tokens', generation_output_tokens),
    ('billed_cost', NULL::numeric)
) stats(metric, value)
GROUP BY cohort,config_version,metric
ORDER BY cohort,config_version,metric;
ROLLBACK;
