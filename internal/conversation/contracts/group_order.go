package contracts

import intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"

// GroupOrderedInputs describes the persisted route and order of group jobs.
// GroupOrderedInputs 提供群任务已持久化的归属及顺序。
const GroupOrderedInputs = `
 SELECT input_job.id AS job_id,input_job.status,input_job.delivery_continuation,input_job.next_run_at,input_job.last_error_code,
   m.id AS input_id,m.sender_id,m.platform_message_id,COALESCE(route.direct_text,false) AS direct_text,
   COALESCE(CASE WHEN route.status='resolved' THEN binding.topic_id END,anchor.topic_id) AS topic_id,
   COALESCE(origin.id,m.id) AS root_id,quote.id AS quote_id,quote.count AS quote_count,quote.foreign_at,anchor.interaction_id
 FROM messages m JOIN message_jobs input_job ON input_job.incoming_message_id=m.id AND input_job.source_kind='incoming'
 LEFT JOIN group_topic_routes route ON route.id=m.id AND route.conversation_id=m.conversation_id
 LEFT JOIN group_topic_inputs binding ON binding.route_id=m.id AND binding.conversation_id=m.conversation_id
 LEFT JOIN LATERAL (
  SELECT max(root.route_id) AS id FROM group_topic_inputs root
  WHERE root.topic_id=binding.topic_id AND root.conversation_id=binding.conversation_id
    AND binding.action IN ('contribution','corrected','replaced')
    AND root.version<binding.version AND root.action IN ('opened','waiting','follow_up')
 ) origin ON true
 LEFT JOIN LATERAL (
  SELECT CASE WHEN pg_input_is_valid(raw.id,'bigint') THEN raw.id::bigint END AS id,raw.count,raw.foreign_at
  FROM (
   SELECT max(seg#>>'{data,id}') FILTER (WHERE seg->>'type'='reply') AS id,
    count(*) FILTER (WHERE seg->>'type'='reply') AS count,
    COALESCE(bool_or(seg->>'type'='at' AND seg#>>'{data,qq}' IS DISTINCT FROM m.bot_id::text),false) AS foreign_at
   FROM jsonb_array_elements(CASE WHEN jsonb_typeof(m.segments)='array' THEN m.segments ELSE '[]'::jsonb END) seg
  ) raw
 ) quote ON true
 LEFT JOIN LATERAL (` + GroupQuotedInteraction + `) anchor ON route.status IN ('resolved','unrelated','expired') AND NOT quote.foreign_at
 WHERE m.conversation_id=c.id AND m.direction='incoming' AND m.bot_id=c.bot_id AND m.control_kind=''
 AND NOT (input_job.reply_input_state ? 'merged_into')`

// GroupQuotedInteraction resolves one quote only against a confirmed same-owner group reply.
// GroupQuotedInteraction 只用已确认送达且同属该发言者的群回复解析单条引用。
const GroupQuotedInteraction = `
  SELECT turn.interaction_id,binding.topic_id
  FROM messages h JOIN (` + intent.InteractionReceiptSQL + `) receipt ON receipt.reply_message_id=h.id
  JOIN intent_interaction_turns turn ON turn.source_message_id=receipt.source_message_id
  JOIN agent_outbound_messages o ON o.id=h.outbound_id AND o.platform_message_id=h.platform_message_id AND o.status='sent'
  JOIN messages src ON src.id=turn.source_message_id AND src.bot_id=m.bot_id AND src.conversation_id=m.conversation_id
   AND src.control_kind='' AND src.direction='incoming' AND src.sender_id=m.sender_id
  JOIN message_jobs source_job ON source_job.id=o.job_id AND source_job.incoming_message_id=src.id AND source_job.source_kind='incoming'
   AND source_job.status IN ('processing','done','failed')
  LEFT JOIN intent_interactions active ON active.id=turn.interaction_id
  JOIN intent_interaction_turns current ON current.source_message_id=COALESCE(active.current_source_message_id,turn.source_message_id)
   AND current.interaction_id=turn.interaction_id
  LEFT JOIN group_topic_inputs binding ON binding.route_id=current.source_message_id AND binding.conversation_id=src.conversation_id
  JOIN LATERAL (
   SELECT enabled,store_messages,allow_history_read,send_permit_instance,version
   FROM scope_policies WHERE bot_id=c.bot_id AND scope_type='group' AND scope_id IN (0,c.target_id)
   ORDER BY scope_id DESC LIMIT 1
  ) policy ON policy.enabled AND policy.store_messages AND policy.allow_history_read
   AND policy.send_permit_instance=turn.policy_instance AND policy.version=turn.policy_version
  WHERE h.conversation_id=m.conversation_id AND h.bot_id=m.bot_id AND h.sender_id=m.bot_id
   AND h.direction='outgoing' AND h.sent_status='sent' AND h.control_kind='' AND h.platform_message_id<>0
   AND o.conversation_id=m.conversation_id AND o.bot_id=m.bot_id AND o.target_kind='group' AND o.target_id=c.target_id
   AND quote.count=1 AND h.platform_message_id=quote.id AND h.id<m.id AND h.created_at<=m.created_at
   AND h.created_at=receipt.replied_at AND current.source_message_id<m.id
   AND m.created_at<turn.opened_at+interval '10 minutes'
   AND (active.id IS NULL OR (active.conversation_id=m.conversation_id AND active.owner_sender_id=m.sender_id
     AND active.state='open' AND active.hard_deadline>m.created_at))
   AND current.state IN ('open','collecting','claimed')
   AND COALESCE(current.expires_at,current.replied_at+interval '90 seconds')>m.created_at
   AND NOT EXISTS (SELECT 1 FROM messages ambiguous WHERE ambiguous.conversation_id=m.conversation_id
     AND ambiguous.bot_id=m.bot_id AND ambiguous.platform_message_id=h.platform_message_id AND ambiguous.id<>h.id)`

const groupOrderCompatible = `candidate.sender_id>0 AND other.sender_id>0
 AND NOT candidate.foreign_at AND NOT other.foreign_at
 AND (candidate.quote_count=0 OR candidate.quote_count=1 AND candidate.quote_id<>0)
 AND (other.quote_count=0 OR other.quote_count=1 AND other.quote_id<>0)
 AND candidate.quote_id IS DISTINCT FROM other.platform_message_id
 AND other.quote_id IS DISTINCT FROM candidate.platform_message_id
 AND (candidate.quote_id IS NULL OR other.quote_id IS NULL OR candidate.quote_id<>other.quote_id)
 AND (candidate.interaction_id IS NULL OR other.interaction_id IS NULL OR candidate.interaction_id<>other.interaction_id)
 AND (candidate.topic_id IS NULL OR other.topic_id IS NULL OR candidate.topic_id<>other.topic_id)`

const confirmedIndependent = `((candidate.sender_id<>other.sender_id AND candidate.topic_id IS NOT NULL AND other.topic_id IS NOT NULL)
 OR candidate.interaction_id<>other.interaction_id)`

// GroupDirectTextPair identifies the provisional order exception at claim time.
// GroupDirectTextPair 标记认领阶段允许试行并行的点名文本对。
const GroupDirectTextPair = `candidate.sender_id<>other.sender_id
 AND candidate.direct_text AND other.direct_text
 AND candidate.quote_count=0 AND other.quote_count=0`

// GroupJobsIndependent lets different speakers' directly addressed text enter classification concurrently.
// GroupJobsIndependent 允许不同发言者的点名文本同时进入分类。
const GroupJobsIndependent = `COALESCE((` + groupOrderCompatible + `)
 AND ((` + confirmedIndependent + `) OR (` + GroupDirectTextPair + `)),false)`

// GroupDeliveryIndependent also requires durable semantic evidence before an unbound question can send out of order.
// GroupDeliveryIndependent 要求未绑定问句有已落库的语义证据才可越过较早任务发送。
const GroupDeliveryIndependent = `COALESCE((` + groupOrderCompatible + `)
 AND ((` + confirmedIndependent + `) OR ((` + GroupDirectTextPair + `) AND (
  SELECT count(*)=2 FROM (VALUES(candidate.job_id),(other.job_id)) source(job)
  JOIN LATERAL (SELECT id FROM intent_decisions WHERE job_id=source.job ORDER BY id DESC LIMIT 1) decision ON true
  JOIN intent_decision_snapshots snapshot ON snapshot.decision_id=decision.id
  WHERE snapshot.input @> '{"IndependentQuestion":true}'
 ))),false)`

const nextUnsentReplyInput = `j.id=(SELECT job_id FROM (` + intent.RelatedReplyInputSQL + ` LIMIT 1) next_input)`

const interveningBeforeReplyInput = `EXISTS (
  SELECT 1 FROM message_jobs origin_job
  JOIN messages origin ON origin.id=origin_job.incoming_message_id
   AND origin.conversation_id=c.id AND origin.bot_id=c.bot_id AND origin.sender_id=candidate.sender_id
  WHERE origin_job.status='pending' AND origin_job.reply_input_state ? 'awaiting_job'
   AND origin.id<other.input_id
   AND EXISTS (SELECT 1 FROM (SELECT origin_job.id AS job_id) other
    JOIN LATERAL (` + intent.RelatedReplyInputSQL + ` LIMIT 1) next_input ON next_input.job_id=j.id)
 )`

// ReplyInputQueueGuard lets a deferred origin resume once its next input has settled.
// ReplyInputQueueGuard 在下一条入站已落定后，让释放认领的原任务继续执行。
const ReplyInputQueueGuard = `
 AND NOT (c.kind='group' AND j.reply_input_state ? 'awaiting_job' AND EXISTS(
   SELECT 1 FROM (SELECT j.id AS job_id) other
   JOIN LATERAL (` + intent.RelatedReplyInputSQL + ` LIMIT 1) next_input ON true
 ))`

// ClaimOrderGuard evaluates under the locked conversation row in both claim paths.
// ClaimOrderGuard 由两条认领路径在锁定会话行后检查。
const ClaimOrderGuard = `
 AND NOT EXISTS (
  SELECT 1 FROM (` + GroupOrderedInputs + `) other
  WHERE c.kind='group' AND j.status='pending' AND other.status='pending' AND other.job_id<>j.id
    AND (other.root_id,other.input_id)<(candidate.root_id,candidate.input_id)
    AND NOT (other.next_run_at>clock_timestamp() AND NOT other.delivery_continuation AND other.last_error_code IS NULL
      AND EXISTS (SELECT 1 FROM intent_requests r WHERE r.origin_job_id=other.job_id))
    AND NOT (` + GroupJobsIndependent + `)
    AND NOT COALESCE((` + nextUnsentReplyInput + `),false)
    AND NOT (` + interveningBeforeReplyInput + `)
 )
 AND NOT EXISTS (
  SELECT 1 FROM message_jobs busy
  LEFT JOIN messages bm ON bm.id=busy.incoming_message_id
  LEFT JOIN memory_consent_proposals bp ON bp.id=busy.consent_proposal_id
  LEFT JOIN LATERAL (` + GroupOrderedInputs + ` AND input_job.id=busy.id) other ON c.kind='group'
  WHERE COALESCE(bm.conversation_id,bp.source_conversation_id)=c.id AND busy.status='processing' AND busy.id<>j.id
  HAVING count(*)>=2 OR COALESCE(bool_or(NOT (` + GroupJobsIndependent + `)
    AND NOT COALESCE((` + nextUnsentReplyInput + `),false)),false)
 )`

// QuietEvidenceSQL requires every later input to be evaluated or attributed to another topic.
// Participation may evaluate unrouted human input, pending a later topic assignment.
// QuietEvidenceSQL 要求后续输入已重评或明确归属其他话题。
// 群参与可以在最终路由归属前重评尚未归属的群友消息。
const QuietEvidenceSQL = ` AND NOT EXISTS (
 SELECT 1 FROM jsonb_array_elements(observed.delta) e
 WHERE NOT EXISTS (SELECT 1 FROM messages m
   JOIN group_topic_routes route ON route.id=m.id AND route.conversation_id=m.conversation_id
   LEFT JOIN group_topic_inputs i ON i.route_id=m.id AND i.conversation_id=m.conversation_id
   WHERE m.id=(e->>'RowID')::bigint AND m.id>j.incoming_message_id AND m.bot_id=r.bot_id
     AND m.conversation_id=r.conversation_id AND m.direction='incoming' AND m.control_kind='' AND m.created_at<=quiet_clock.at
     AND (i.topic_id=t.id AND route.status='resolved' OR
       r.scores->>'participation_wait_observe'='1' AND route.status<>'unavailable' AND (i.topic_id IS NULL OR
       m.sender_id=r.origin_sender_id AND r.merged_message_ids @> jsonb_build_array(m.id)))))
 AND t.version=(SELECT max(i.version) FROM group_topic_inputs i WHERE i.conversation_id=r.conversation_id AND i.topic_id=t.id
   AND (i.route_id=j.incoming_message_id OR EXISTS (SELECT 1 FROM jsonb_array_elements(observed.delta) e WHERE (e->>'RowID')::bigint=i.route_id)))
 AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.bot_id=r.bot_id AND m.conversation_id=r.conversation_id
   AND m.id>j.incoming_message_id AND m.created_at<=quiet_clock.at AND (m.direction='incoming' OR m.sent_status='sent')
   AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(observed.delta) e WHERE (e->>'RowID')::bigint=m.id)
   AND NOT EXISTS (SELECT 1 FROM group_topic_inputs later JOIN group_topic_routes route
     ON route.id=later.route_id AND route.conversation_id=later.conversation_id
     WHERE later.conversation_id=m.conversation_id AND later.route_id=m.id AND route.status='resolved'
       AND later.topic_id<>t.id AND NOT (r.merged_message_ids @> jsonb_build_array(m.id))
       AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(m.segments) seg WHERE seg->>'type'='reply')))`
