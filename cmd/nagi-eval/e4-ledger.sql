\set ON_ERROR_STOP on
\pset tuples_only on
\pset format unaligned
\pset footer off
BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT jsonb_build_object(
 'decisionRunId',r.id,'auditRunId',a.id,'traceId',a.trace_id,'job',r.job_id,
 'bot',r.bot_id,'conversation',r.conversation_id,'origin',m.id,'arrival',m.created_at,
 'decision',d.decision,'decisionMs',FLOOR(EXTRACT(EPOCH FROM (r.finished_at-r.started_at))*1000)::bigint,'model',d.model,'provider',d.provider,
 'semanticStatus',CASE WHEN v.asked THEN v.result->>'status' ELSE 'skipped' END,
 'skipReason',CASE WHEN v.result->>'status'='skipped' THEN issue.list->>0 END,'unknownRequests',s.semantic->'UnknownRequests',
 'selectedFocusId',CASE WHEN raw.slot IS NOT NULL AND s.input->'SemanticV3'='true'::jsonb THEN CASE
   WHEN NOT (s.input ? 'Focus') THEN ''
   WHEN s.semantic->'Available'='true'::jsonb AND v.result->'focus_evidence_bound'='true'::jsonb AND raw.slot IN ('f1','f2','f3')
     AND s.input->'Policy' @> '{"Enabled":true,"StoreMessages":true,"AllowHistoryRead":true}'::jsonb
     AND COALESCE(s.input#>>'{Policy,ReplyMode}','') NOT IN ('observe_only','mention_only')
     AND s.input#>>'{Task,Kind}'='group'
     AND jsonb_typeof(s.input#>'{Focus,OutboundID}')='string' AND s.input#>>'{Focus,OutboundID}'<>''
     AND s.input#>'{Focus,OwnerSenderID}'=to_jsonb(m.sender_id) AND m.sender_id>0
     AND s.input#>'{Task,Message,SenderID}'=to_jsonb(m.sender_id)
     AND s.input#>'{Task,Message,RowID}'=to_jsonb(m.id)
     AND timing.sent_at<>clock.zero AND timing.decision_at<>clock.zero
     AND timing.arrival_at=EXTRACT(EPOCH FROM m.created_at)
     AND timing.sent_at<=timing.arrival_at AND timing.arrival_at<=timing.decision_at
     AND timing.decision_at-timing.sent_at<=CASE WHEN NULLIF(timing.hard_at,clock.zero) IS NULL THEN 300 ELSE 600 END
     AND (NOT (s.input->'Focus' ? 'ExpiresAt') OR timing.expires_at=clock.zero OR timing.decision_at<timing.expires_at)
     AND (NOT (s.input->'Focus' ? 'HardDeadline') OR timing.hard_at=clock.zero OR timing.decision_at<timing.hard_at)
     AND jsonb_typeof(s.input->'FocusCandidates')='array' THEN CASE
       WHEN jsonb_array_length(s.input->'FocusCandidates')<=3
         AND s.input->'FocusCandidates'->(right(raw.slot,1)::int-1)=s.input->'Focus' THEN raw.slot END
   END END,
 'lastRequests',s.semantic->'ExternalRequests','lastUsage',s.semantic->'Usage',
 'decisionCount',(SELECT count(*) FROM intent_decisions x WHERE x.job_id=r.job_id),
 'jobState',j.status,'waitState',q.state,'stateVersion',q.state_version,
 'observedAt',transaction_timestamp(),'decisionClaim',r.claim_token,
 'outbox',COALESCE((SELECT jsonb_agg(jsonb_build_object('claim',o.claim_token,
   'bot',o.bot_id,'conversation',o.conversation_id,'run',o.run_id,'targetKind',o.target_kind,
   'targetId',o.target_id,'status',o.status,'platformId',o.platform_message_id,
   'settledAt',o.updated_at,'slot',o.tool_call_id,'toolAuditEventId',CASE WHEN o.id=tool.outbound_id THEN tool.event_id END) ORDER BY o.sequence)
   FROM agent_outbound_messages o WHERE o.job_id=r.job_id),'[]'::jsonb)
) || CASE WHEN v.asked AND jsonb_typeof(v.wire_window)='object'
 AND v.wire_window->>'schema_version'='intent-semantic-v3'
 AND v.wire_window->>'outcome' IN ('answered','dispatch_unknown')
 AND v.wire_window->>'trigger_id' ~ '^m[1-9][0-9]*$'
 AND jsonb_typeof(v.wire_window->'truncated')='boolean'
 AND jsonb_typeof(v.wire_window->'candidates')='array'
 AND candidates.list IS NOT NULL THEN jsonb_build_object('semanticV3Window',jsonb_build_object(
   'schema_version',v.wire_window->'schema_version','outcome',v.wire_window->'outcome',
   'trigger_id',v.wire_window->'trigger_id','truncated',v.wire_window->'truncated','candidates',candidates.list))
 ELSE '{}'::jsonb END
 || CASE WHEN v.asked AND issue.list IS NOT NULL THEN
 jsonb_build_object(
   'target',v.result#>>'{prediction,target}',
   'focusRelation',v.result#>>'{prediction,focus_relation}',
   'focusCandidateId',raw.slot,
   'issues',to_jsonb(ARRAY(SELECT field FROM unnest(ARRAY['focus_candidate_id','target','focus_relation']) field WHERE issue.list ? field)))
 ELSE '{}'::jsonb END
FROM intent_decision_runs r
JOIN intent_decisions d ON d.id=r.decision_id AND d.job_id=r.job_id
JOIN intent_decision_snapshots s ON s.decision_id=d.id AND s.run_id=r.id::text
CROSS JOIN LATERAL (SELECT s.semantic->'SemanticV3' AS result, s.semantic->'SemanticV3Window' AS wire_window,
 s.input->'IntentAsked'='true'::jsonb AS asked) v
CROSS JOIN LATERAL (
 SELECT CASE WHEN count(*)<=3 AND count(DISTINCT c->>'id')=count(*)
   AND COALESCE(bool_and(COALESCE(c->>'id' IN ('f1','f2','f3')
      AND c->>'source_id' ~ '^m[1-9][0-9]*$' AND c->>'reply_id' ~ '^m[1-9][0-9]*$',false)),true)
 THEN COALESCE(jsonb_agg(jsonb_build_object('id',c->'id','source_id',c->'source_id',
   'reply_id',c->'reply_id') ORDER BY ord),'[]'::jsonb) END AS list
 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(v.wire_window->'candidates')='array'
   THEN v.wire_window->'candidates' ELSE '[]'::jsonb END) WITH ORDINALITY AS aliases(c,ord)
) candidates
CROSS JOIN LATERAL (SELECT CASE
 WHEN v.result->'issues' IS NULL THEN '[]'::jsonb
 WHEN jsonb_typeof(v.result->'issues')='array'
  AND NOT jsonb_path_exists(v.result->'issues','strict $[*] ? (@.type() != "string")','{}',true) THEN v.result->'issues'
 END AS list) issue
CROSS JOIN LATERAL (SELECT CASE
 WHEN v.result->>'status' IN ('complete','partial')
  AND v.result#>>'{prediction,schema_version}'='intent-semantic-v3'
  AND (v.result->>'status'='complete' OR issue.list<>'[]'::jsonb)
  AND NOT (issue.list ? 'focus_candidate_id') THEN CASE
   WHEN v.result#>>'{prediction,focus_candidate_id}' IN ('f1','f2','f3') THEN v.result#>>'{prediction,focus_candidate_id}'
   WHEN (NOT (v.result->'prediction' ? 'focus_candidate_id') OR v.result#>>'{prediction,focus_candidate_id}'='')
    AND v.result#>>'{prediction,focus_relation}' IN ('none','other') THEN '' END
 END AS slot) raw
CROSS JOIN LATERAL (SELECT EXTRACT(EPOCH FROM timestamptz '0001-01-01 00:00:00+00') AS zero) clock
-- Keep the nanoseconds in stored Go timestamps at the focus-window boundaries.
-- 保留 Go 落库时钟的纳秒精度，以便判断焦点有效期边界。
CROSS JOIN LATERAL (
 SELECT max(epoch) FILTER (WHERE field='Now') AS decision_at,
        max(epoch) FILTER (WHERE field='CreatedAt') AS arrival_at,
        max(epoch) FILTER (WHERE field='SentAt') AS sent_at,
        max(epoch) FILTER (WHERE field='ExpiresAt') AS expires_at,
        max(epoch) FILTER (WHERE field='HardDeadline') AS hard_at
 FROM (VALUES ('Now',s.input->>'Now'), ('CreatedAt',s.input#>>'{Task,Message,CreatedAt}'), ('SentAt',s.input#>>'{Focus,SentAt}'),
              ('ExpiresAt',s.input#>>'{Focus,ExpiresAt}'), ('HardDeadline',s.input#>>'{Focus,HardDeadline}')) AS ts(field,stamp)
 CROSS JOIN LATERAL (SELECT CASE
   WHEN stamp ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$'
    AND pg_input_is_valid(stamp,'timestamptz')
   THEN EXTRACT(EPOCH FROM regexp_replace(stamp,'\.[0-9]+','')::timestamptz)
      + COALESCE(substring(stamp from '\.[0-9]+')::numeric,0)
 END AS epoch) parsed
) timing
JOIN message_jobs j ON j.id=r.job_id
JOIN messages m ON m.id=j.incoming_message_id AND m.bot_id=r.bot_id AND m.conversation_id=r.conversation_id
JOIN ai_audit_runs a ON a.id=:'audit_run'::uuid AND a.job_id=r.job_id AND a.bot_id=r.bot_id AND a.conversation_id=r.conversation_id
-- Within a job, the numeric receipt sequence uniquely names the outbound and its slot.
-- Redacted tool output has no receipt to join, even when tool execution succeeded.
LEFT JOIN LATERAL (
 SELECT e.id AS event_id, o.id AS outbound_id
 FROM ai_audit_events e
 CROSS JOIN LATERAL (SELECT CASE WHEN (e.output->>'result') IS JSON OBJECT WITH UNIQUE KEYS
   AND jsonb_typeof(e.output->'result')='string' AND pg_input_is_valid(e.output->>'result','jsonb')
   THEN (e.output->>'result')::jsonb END AS receipt) result
 JOIN agent_outbound_messages o ON o.job_id=r.job_id AND o.claim_token=r.claim_token
   AND o.bot_id=r.bot_id AND o.conversation_id=r.conversation_id AND o.run_id='job-'||r.job_id
   AND o.action='send_msg' AND o.tool_call_id ~ '^explicit:v1:[0-9a-f]{64}$'
   AND o.status='sent' AND o.platform_message_id<>0
   AND result.receipt->'sequence'=to_jsonb(o.sequence) AND result.receipt->>'status'='sent'
   AND result.receipt#>'{data,message_id}'=to_jsonb(o.platform_message_id)
 JOIN conversations c ON c.id=r.conversation_id AND c.bot_id=r.bot_id
   AND c.kind=o.target_kind AND c.target_id=o.target_id
 WHERE a.operation_id='job:'||r.job_id||':claim:'||r.claim_token
   AND a.status='done' AND j.status='done' AND a.finished_at<=transaction_timestamp()
   AND e.run_id=a.id AND e.stage='tool.execute' AND e.input->>'tool'='qq.send_msg'
   AND e.status='succeeded' AND e.output->>'status'='ok'
   AND a.started_at<=e.started_at AND r.finished_at<=e.started_at
   AND e.started_at<=o.created_at AND o.created_at<=o.updated_at
   AND o.updated_at<=e.finished_at AND e.finished_at<=a.finished_at
   AND EXISTS (SELECT 1 FROM ai_audit_events root WHERE root.run_id=a.id AND root.stage='worker.process'
     AND root.operation_id='worker.process' AND root.sequence=0 AND root.status='done'
     AND root.input @> jsonb_build_object('job_id',r.job_id,'conversation_id',r.conversation_id,
       'message_id',m.id,'scope_type',c.kind,'target_id',c.target_id))
   AND NOT EXISTS (SELECT 1 FROM ai_audit_events other WHERE other.run_id=a.id AND other.stage='tool.execute'
     AND starts_with(other.input->>'tool','qq.send_') AND other.id<>e.id)
   AND NOT EXISTS (SELECT 1 FROM agent_outbound_messages other WHERE other.job_id=r.job_id AND other.id<>o.id)
) tool ON true
LEFT JOIN intent_requests q ON q.origin_job_id=r.job_id AND q.bot_id=r.bot_id AND q.conversation_id=r.conversation_id
WHERE r.id=:'decision_run'::uuid AND r.state='completed'
 AND s.input->>'WorkerAuditRunID'=a.id::text AND s.semantic->'SemanticV3' IS NOT NULL
 AND EXISTS(SELECT 1 FROM ai_audit_events e WHERE e.run_id=a.id AND e.stage='intent.decision'
  AND e.status='succeeded' AND e.output#>>'{decision,RunID}'=r.id::text
  AND e.output#>>'{decision,Decision}'=d.decision)
 AND NOT EXISTS(SELECT 1 FROM intent_decision_runs later WHERE later.job_id=r.job_id
   AND later.id<>r.id AND later.started_at>=r.started_at);
COMMIT;
