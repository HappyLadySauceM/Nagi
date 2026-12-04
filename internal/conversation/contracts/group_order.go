package contracts

const GroupInputOrderJoins = `
 LEFT JOIN group_topic_inputs binding ON binding.route_id=m.id AND binding.conversation_id=m.conversation_id
 LEFT JOIN LATERAL (
  SELECT max(root.route_id) AS id FROM group_topic_inputs root
  WHERE root.topic_id=binding.topic_id AND root.conversation_id=binding.conversation_id
    AND binding.action IN ('contribution','corrected','replaced')
    AND root.version<binding.version AND root.action IN ('opened','waiting','follow_up')
 ) origin ON true`

const GroupInputOrderKey = `COALESCE(origin.id,m.id),m.id`

const GroupPendingHead = `
 SELECT j.id,j.delivery_continuation,j.next_run_at,m.id AS input
 FROM messages m JOIN message_jobs j ON j.incoming_message_id=m.id` + GroupInputOrderJoins + `
 WHERE m.conversation_id=c.id AND m.direction='incoming' AND j.status='pending'
 AND NOT (j.next_run_at>clock_timestamp() AND NOT j.delivery_continuation AND j.last_error_code IS NULL
  AND EXISTS (SELECT 1 FROM intent_requests r WHERE r.origin_job_id=j.id))
 ORDER BY ` + GroupInputOrderKey + ` LIMIT 1`

// QuietEvidenceSQL allows only evaluated same-topic input and resolved other-topic input.
const QuietEvidenceSQL = ` AND NOT EXISTS (
 SELECT 1 FROM jsonb_array_elements(observed.delta) e
 WHERE NOT EXISTS (SELECT 1 FROM messages m
   JOIN group_topic_inputs i ON i.route_id=m.id AND i.conversation_id=m.conversation_id AND i.topic_id=t.id
   JOIN group_topic_routes route ON route.id=m.id AND route.conversation_id=m.conversation_id AND route.status='resolved'
   WHERE m.id=(e->>'RowID')::bigint AND m.id>j.incoming_message_id AND m.bot_id=r.bot_id
     AND m.conversation_id=r.conversation_id AND m.direction='incoming' AND m.control_kind='' AND m.created_at<=quiet_clock.at))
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
