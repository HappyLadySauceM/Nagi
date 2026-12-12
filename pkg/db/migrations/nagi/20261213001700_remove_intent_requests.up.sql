-- Cancel only legacy waiting jobs that have no potentially delivered outbound attempt.
-- 仅取消由旧等待机制持有且没有可能已投递出站操作的任务。
WITH retired_jobs AS (
  UPDATE message_jobs j SET status='cancelled',last_error_code='intent_wait_removed',
    claim_token=NULL,lease_expires_at=NULL,updated_at=clock_timestamp()
  FROM intent_requests r
  WHERE j.id=r.origin_job_id AND j.status IN ('pending','processing') AND NOT j.delivery_continuation
    AND (r.state='open' OR COALESCE((
      SELECT d.decision IN ('defer','silent') OR d.reason_code='wait_unanswered'
        OR COALESCE(s.input#>'{Request,OriginJobID}'=to_jsonb(j.id),false)
      FROM intent_decisions d LEFT JOIN intent_decision_snapshots s ON s.decision_id=d.id
      WHERE d.job_id=j.id ORDER BY d.id DESC LIMIT 1
    ),r.state='cancelled'))
    AND NOT EXISTS (SELECT 1 FROM agent_outbound_messages o WHERE o.job_id=j.id AND o.status IN ('sending','sent','unknown'))
  RETURNING j.id
), cancelled_outbound AS (
  UPDATE agent_outbound_messages o SET status='cancelled',error_code='intent_wait_removed',updated_at=clock_timestamp()
  FROM retired_jobs j WHERE o.job_id=j.id AND o.status='prepared'
  RETURNING o.job_id,o.charge_chars
), refunds AS (
  SELECT job_id,count(*) AS messages,sum(charge_chars) AS chars FROM cancelled_outbound GROUP BY job_id
)
UPDATE agent_run_budgets b SET reserved_messages=GREATEST(0,b.reserved_messages-r.messages),
  reserved_chars=GREATEST(0,b.reserved_chars-r.chars),updated_at=clock_timestamp()
FROM refunds r WHERE b.job_id=r.job_id;

DROP TABLE intent_requests;

-- Carry the recipient protection forward only for live jobs with no platform write.
-- 仅为尚未写入平台的活动任务迁移收话人保护。
UPDATE message_jobs j SET reply_input_state=j.reply_input_state || '{"provisional_recipient":true}'::jsonb
FROM messages m JOIN conversations c ON c.id=m.conversation_id AND c.kind='group'
WHERE m.id=j.incoming_message_id AND j.source_kind='incoming' AND j.status IN ('pending','processing')
  AND NOT j.source_recalled AND NOT (j.reply_input_state ? 'provisional_recipient')
  AND EXISTS(
    SELECT 1 FROM intent_decisions d JOIN intent_decision_snapshots s ON s.decision_id=d.id
    WHERE d.id=(SELECT max(id) FROM intent_decisions WHERE job_id=j.id)
      AND d.decision='reply' AND s.input @> '{"ReviewAddresseeBeforeSend":true}')
  AND NOT EXISTS(SELECT 1 FROM agent_outbound_messages o WHERE o.job_id=j.id
    AND (o.status IN ('sending','sent','unknown','failed') OR o.platform_message_id IS NOT NULL));

-- Discard retired model material while keeping its diagnosis and delivery evidence.
-- 清理已退役的模型材料，保留当时的结论与投递证据。
CREATE FUNCTION pg_temp.intent_frozen_request(raw text) RETURNS jsonb LANGUAGE plpgsql IMMUTABLE STRICT AS $$
BEGIN
  IF pg_input_is_valid(raw,'jsonb') THEN
    RETURN raw::jsonb;
  END IF;
  RETURN NULL;
END;
$$;

CREATE FUNCTION pg_temp.intent_clean_frozen_request(doc jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE STRICT AS $$
  -- V3 replay compares the JSON request byte for byte.
  -- V3 回放逐字节比较 JSON 请求。
  WITH original AS (
    SELECT doc#>>'{group_participation_freeze,first,request}' AS raw
  ), cleaned AS (
    SELECT pg_temp.intent_frozen_request(raw) AS fields,
      replace(replace(replace(raw,',"WaitingForMaterial":false',''),',"FollowupIDs":null',''),',"ReplyHeadID":""','') AS raw
    FROM original
  )
  SELECT CASE WHEN jsonb_typeof(fields)='object' AND (
      fields @> '{"WaitingForMaterial":false}' OR fields @> '{"FollowupIDs":null}' OR fields @> '{"ReplyHeadID":""}')
    AND pg_temp.intent_frozen_request(raw)=fields - ARRAY['WaitingForMaterial','FollowupIDs','ReplyHeadID']
    THEN jsonb_set(doc,'{group_participation_freeze,first,request}',to_jsonb(raw),false)
    ELSE doc END FROM cleaned
$$;

CREATE FUNCTION pg_temp.intent_retired_snapshot(input jsonb, semantic jsonb) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT COALESCE(jsonb_typeof(input->'Request')='object'
    OR input#>>'{group_participation_freeze,version}' IN ('1','2')
    OR jsonb_typeof(input#>'{group_participation_freeze,review}')='object'
    OR jsonb_typeof(input#>'{group_participation_freeze,waiting_reply_id}')='number'
      AND input#>'{group_participation_freeze,waiting_reply_id}'<>'0'::jsonb
    OR input#>'{group_participation_freeze,waiting_referents}'='true'::jsonb
    OR input#>'{group_participation_freeze,merge_candidate}'='true'::jsonb
    OR input#>'{group_participation_freeze,window,observing_human_answer}'='true'::jsonb
    OR COALESCE(input#>>'{group_participation_freeze,window,waiting_relation}','')<>''
    OR jsonb_typeof(input#>'{group_participation_freeze,window,followup_ids}')='array'
      AND input#>'{group_participation_freeze,window,followup_ids}'<>'[]'::jsonb
    OR input#>'{group_participation_freeze,metadata,Reevaluation}'='true'::jsonb
    OR input#>'{group_participation_freeze,metadata,MergeCandidate}'='true'::jsonb
    OR request @> '{"WaitingForMaterial":true}'
    OR jsonb_typeof(request->'FollowupIDs')='array' AND request->'FollowupIDs'<>'[]'::jsonb
    OR COALESCE(request->>'ReplyHeadID','')<>''
    OR semantic#>'{SemanticV3,wait_evidence_bound}'='true'::jsonb
    OR jsonb_typeof(semantic->'ContinuationRepair')='object',false)
  FROM (SELECT pg_temp.intent_frozen_request(input#>>'{group_participation_freeze,first,request}') AS request) frozen
$$;

CREATE FUNCTION pg_temp.intent_clean_snapshot_input(doc jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE STRICT AS $$
  SELECT CASE WHEN jsonb_typeof(doc)<>'object' THEN doc ELSE
    pg_temp.intent_clean_frozen_request(doc) - ARRAY['Request','ReviewAddresseeBeforeSend'] #- '{Engine,Wait}'
      #- '{Engine,Thresholds,Wait}' #- '{Engine,Thresholds,Reply}' #- '{Engine,Thresholds,Observe}'
      #- '{group_participation_freeze,waiting_reply_id}' #- '{group_participation_freeze,waiting_referents}'
      #- '{group_participation_freeze,merge_candidate}' #- '{group_participation_freeze,review}'
      #- '{group_participation_freeze,review_reason}' #- '{group_participation_freeze,review_outcome}'
      #- '{group_participation_freeze,window,followup_ids}' #- '{group_participation_freeze,window,observing_human_answer}'
      #- '{group_participation_freeze,window,waiting_relation}' #- '{group_participation_freeze,metadata,Reevaluation}'
      #- '{group_participation_freeze,metadata,MergeCandidate}' END
$$;

CREATE FUNCTION pg_temp.intent_clean_snapshot_semantic(doc jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE STRICT AS $$
  SELECT CASE WHEN jsonb_typeof(doc)<>'object' THEN doc ELSE
    doc - 'ContinuationRepair' #- '{SemanticV3,wait_evidence_bound}'
      #- '{group_participation,initial_relation}' #- '{group_participation,review_reason}'
      #- '{group_participation,review_outcome}' #- '{group_participation,ambiguity_preference}' END
$$;

CREATE FUNCTION pg_temp.intent_clean_detail(doc jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE STRICT AS $$
  SELECT CASE WHEN jsonb_typeof(doc)='object' THEN doc - ARRAY[
    'RequestOpen','WaitTimeMS','RequestID','WaitFinish','wait_rescheduled_until',
    'ContinuationRepair','ReviewAddresseeBeforeSend','ReviewReason','ReviewOutcome',
    'ContinuationRepairPrompt','GroupParticipationReviewPrompt','ReviewPrompt','WaitPrompt'
  ] ELSE doc END
$$;

CREATE FUNCTION pg_temp.intent_clean_nodes(nodes jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE STRICT AS $$
  SELECT CASE WHEN jsonb_typeof(nodes)='array' THEN (
    SELECT COALESCE(jsonb_agg(CASE WHEN jsonb_typeof(node->'Detail')='object'
      THEN jsonb_set(node,'{Detail}',pg_temp.intent_clean_detail(node->'Detail'),false) ELSE node END ORDER BY n),'[]'::jsonb)
    FROM jsonb_array_elements(nodes) WITH ORDINALITY AS item(node,n)
  ) ELSE nodes END
$$;

WITH cleaned AS MATERIALIZED (
  SELECT s.id,pg_temp.intent_retired_snapshot(s.input,s.semantic) OR d.decision='defer' OR d.reason_code='wait_unanswered' AS retired,
    pg_temp.intent_clean_snapshot_input(s.input) AS input,
    pg_temp.intent_clean_snapshot_semantic(s.semantic) AS semantic,
    pg_temp.intent_clean_detail(s.prompt) AS prompt
  FROM intent_decision_snapshots s JOIN intent_decisions d ON d.id=s.decision_id
), frozen AS MATERIALIZED (
  SELECT *,CASE WHEN retired THEN input #- '{group_participation_freeze,first,request}'
    #- '{group_participation_freeze,first,rendered_prompt}' #- '{group_participation_freeze,first,response}' ELSE input END AS protected_input
  FROM cleaned
)
UPDATE intent_decision_snapshots s SET input=f.protected_input,semantic=f.semantic,prompt=f.prompt,
  missing_fields=CASE WHEN f.retired AND NOT (s.missing_fields ? 'retired_intent_policy')
    THEN s.missing_fields || '["retired_intent_policy"]'::jsonb ELSE s.missing_fields END
FROM frozen f WHERE s.id=f.id AND (s.input IS DISTINCT FROM f.protected_input OR s.semantic IS DISTINCT FROM f.semantic
  OR s.prompt IS DISTINCT FROM f.prompt OR f.retired AND NOT (s.missing_fields ? 'retired_intent_policy'));

UPDATE intent_decision_steps SET detail=pg_temp.intent_clean_detail(detail)
WHERE detail IS DISTINCT FROM pg_temp.intent_clean_detail(detail);
UPDATE intent_run_events SET data=pg_temp.intent_clean_detail(data)
WHERE data IS DISTINCT FROM pg_temp.intent_clean_detail(data);

UPDATE ai_audit_events SET
  input=pg_temp.intent_clean_detail(input),
  output=CASE WHEN jsonb_typeof(output->'decision')='object'
    THEN jsonb_set(pg_temp.intent_clean_detail(output),'{decision}',pg_temp.intent_clean_detail(output->'decision'),false)
    ELSE pg_temp.intent_clean_detail(output) END
WHERE stage IN ('intent.decision','intent.classify','intent.semantic','worker.process') AND (
  input IS DISTINCT FROM pg_temp.intent_clean_detail(input) OR output IS DISTINCT FROM pg_temp.intent_clean_detail(output)
  OR output->'decision' IS DISTINCT FROM pg_temp.intent_clean_detail(output->'decision'));

WITH cleaned AS MATERIALIZED (
  SELECT r.id, COALESCE(s.missing_fields ? 'retired_intent_policy',false)
    OR pg_temp.intent_retired_snapshot(r.recovery_decision#>'{Snapshot,Input}',r.recovery_decision#>'{Snapshot,Classification}')
    OR COALESCE(r.recovery_decision->>'Decision'='defer' OR r.recovery_decision->>'ReasonCode'='wait_unanswered',false) AS retired,
    COALESCE(r.recovery_decision->>'Decision'='defer' OR r.recovery_decision->>'ReasonCode'='wait_unanswered'
      OR jsonb_typeof(r.recovery_decision->'WaitFinish')='object'
      OR jsonb_typeof(r.recovery_decision#>'{Snapshot,Input,Request}')='object',false) AS retired_wait,
    pg_temp.intent_clean_detail(r.recovery_decision) AS doc
  FROM intent_decision_runs r LEFT JOIN intent_decision_snapshots s ON s.decision_id=r.decision_id
  WHERE jsonb_typeof(r.recovery_decision)='object'
), projected AS MATERIALIZED (
  SELECT id, retired_wait,
    CASE WHEN jsonb_typeof(doc#>'{Snapshot,Input}')='object' THEN jsonb_set(doc,'{Snapshot,Input}',
      CASE WHEN retired THEN pg_temp.intent_clean_snapshot_input(doc#>'{Snapshot,Input}')
        #- '{group_participation_freeze,first,request}' #- '{group_participation_freeze,first,rendered_prompt}'
        #- '{group_participation_freeze,first,response}' ELSE pg_temp.intent_clean_snapshot_input(doc#>'{Snapshot,Input}') END,false)
      ELSE doc END AS doc
  FROM cleaned
), cleaned_run AS MATERIALIZED (
  SELECT id,retired_wait,
    CASE WHEN jsonb_typeof(doc#>'{Snapshot,Classification}')='object' THEN
      jsonb_set(doc,'{Snapshot,Classification}',pg_temp.intent_clean_snapshot_semantic(doc#>'{Snapshot,Classification}'),false)
      ELSE doc END AS doc
  FROM projected
), cleaned_prompt AS MATERIALIZED (
  SELECT id,retired_wait,CASE WHEN jsonb_typeof(doc#>'{Snapshot,Prompt}')='object'
    THEN jsonb_set(doc,'{Snapshot,Prompt}',pg_temp.intent_clean_detail(doc#>'{Snapshot,Prompt}'),false)
    ELSE doc END AS doc
  FROM cleaned_run
), final AS MATERIALIZED (
  SELECT id,CASE WHEN jsonb_typeof(doc->'Steps')='array'
     THEN jsonb_set(doc,'{Steps}',pg_temp.intent_clean_nodes(doc->'Steps'),false) ELSE doc END ||
     CASE WHEN retired_wait THEN '{"RetiredIntentWait":true}'::jsonb ELSE '{}'::jsonb END AS doc
  FROM cleaned_prompt
)
UPDATE intent_decision_runs r SET recovery_decision=f.doc FROM final f WHERE r.id=f.id AND r.recovery_decision IS DISTINCT FROM f.doc;

WITH cleaned AS MATERIALIZED (
  SELECT e.id, COALESCE(s.missing_fields ? 'retired_intent_policy',false)
    OR COALESCE(e.before_run#>>'{Summary,Decision}'='defer' OR e.after_run#>>'{Summary,Decision}'='defer'
      OR e.before_run#>>'{Summary,ReasonCode}'='wait_unanswered' OR e.after_run#>>'{Summary,ReasonCode}'='wait_unanswered',false) AS retired,
    CASE WHEN jsonb_typeof(e.before_run->'Nodes')='array' THEN jsonb_set(e.before_run,'{Nodes}',pg_temp.intent_clean_nodes(e.before_run->'Nodes'),false)
      ELSE e.before_run END AS before_run,
    CASE WHEN jsonb_typeof(e.after_run->'Nodes')='array' THEN jsonb_set(e.after_run,'{Nodes}',pg_temp.intent_clean_nodes(e.after_run->'Nodes'),false)
      ELSE e.after_run END AS after_run
  FROM intent_replay_evaluations e LEFT JOIN intent_decision_snapshots s ON s.decision_id=e.decision_id
), final AS MATERIALIZED (
  SELECT id,retired,before_run,CASE WHEN retired AND jsonb_typeof(after_run)='object' THEN jsonb_set(after_run,'{Replay}',
    (CASE WHEN jsonb_typeof(after_run->'Replay')='object' THEN after_run->'Replay' ELSE '{}'::jsonb END) ||
      '{"Status":"not_comparable","ReasonCode":"retired_intent_policy"}'::jsonb,true) ELSE after_run END AS after_run
  FROM cleaned
)
UPDATE intent_replay_evaluations e SET before_run=f.before_run,after_run=f.after_run,
  parameters=CASE WHEN f.retired THEN parameters || '{"BackgroundReason":"retired_intent_policy"}'::jsonb ELSE parameters END,
  reproduction=CASE WHEN f.retired THEN reproduction || jsonb_build_object('FullyReproduced',false,'Reasons',
    CASE WHEN COALESCE(reproduction->'Reasons','[]'::jsonb) ? 'retired_intent_policy' THEN reproduction->'Reasons'
      WHEN jsonb_typeof(reproduction->'Reasons')='array' THEN (reproduction->'Reasons') || '["retired_intent_policy"]'::jsonb
      ELSE '["retired_intent_policy"]'::jsonb END) ELSE reproduction END
FROM final f WHERE e.id=f.id AND (f.retired OR e.before_run IS DISTINCT FROM f.before_run OR e.after_run IS DISTINCT FROM f.after_run);

CREATE FUNCTION pg_temp.intent_clean_settings(doc jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE STRICT AS $$
  SELECT CASE WHEN jsonb_typeof(doc)='object' THEN doc - 'ContinuationAdjudication'
    #- '{Intent,ContinuationThreshold}' #- '{Intent,InterjectionThreshold}' #- '{Intent,AddressedOtherMax}'
    #- '{Settings,ContinuationAdjudication}' #- '{Settings,Intent,ContinuationThreshold}'
    #- '{Settings,Intent,InterjectionThreshold}' #- '{Settings,Intent,AddressedOtherMax}'
    #- '{Sections,ContinuationAdjudication}' #- '{Sections,Intent,ContinuationThreshold}'
    #- '{Sections,Intent,InterjectionThreshold}' #- '{Sections,Intent,AddressedOtherMax}' ELSE doc END
$$;

UPDATE system_settings SET payload=pg_temp.intent_clean_settings(payload)
WHERE payload IS DISTINCT FROM pg_temp.intent_clean_settings(payload);
UPDATE admin_audit_logs SET "before"=pg_temp.intent_clean_settings("before"),"after"=pg_temp.intent_clean_settings("after")
WHERE resource IN ('settings','system_settings','/api/v1/settings') AND (
  "before" IS DISTINCT FROM pg_temp.intent_clean_settings("before") OR "after" IS DISTINCT FROM pg_temp.intent_clean_settings("after"));

DROP FUNCTION pg_temp.intent_clean_settings(jsonb);
DROP FUNCTION pg_temp.intent_clean_nodes(jsonb);
DROP FUNCTION pg_temp.intent_clean_detail(jsonb);
DROP FUNCTION pg_temp.intent_clean_snapshot_semantic(jsonb);
DROP FUNCTION pg_temp.intent_clean_snapshot_input(jsonb);
DROP FUNCTION pg_temp.intent_retired_snapshot(jsonb,jsonb);
DROP FUNCTION pg_temp.intent_clean_frozen_request(jsonb);
DROP FUNCTION pg_temp.intent_frozen_request(text);

INSERT INTO schema_migrations(version,name) VALUES (20261213001700,'remove_intent_requests');
