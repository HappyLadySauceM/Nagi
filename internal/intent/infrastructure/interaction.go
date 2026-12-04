package infrastructure

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
)

var _ contracts.InteractionReader = (*DecisionsRepo)(nil)

const interactionPolicySQL = `JOIN LATERAL (
 SELECT enabled, store_messages, allow_history_read, send_permit_instance, version, updated_at
 FROM scope_policies WHERE bot_id=c.bot_id AND scope_type='group' AND scope_id IN (0,c.target_id)
 ORDER BY scope_id DESC LIMIT 1
) p ON p.enabled AND p.store_messages AND p.allow_history_read`

// ProjectConfirmedInteraction replays a settled receipt independently of the send path.
// ProjectConfirmedInteraction 独立于发送链路重放已落定回执。
func (r *DecisionsRepo) ProjectConfirmedInteraction(ctx context.Context, outboundID string) (bool, error) {
	if _, err := uuid.Parse(outboundID); err != nil {
		return false, nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	// A conversation-scoped projector lock also serializes sibling replies to one anchor.
	// 同一会话的投影锁同时串行处理引用同一锚点的回复。
	var conversationID string
	err = tx.QueryRow(ctx, `SELECT conversation_id FROM agent_outbound_messages WHERE id=$1`, outboundID).Scan(&conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('intent_interaction:' || $1,0))`, conversationID); err != nil {
		return false, err
	}
	var focus []byte
	var text string
	if err = tx.QueryRow(ctx, `SELECT payload->'interaction_focus',text_content FROM agent_outbound_messages WHERE id=$1`, outboundID).Scan(&focus, &text); errors.Is(err, sql.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	var verifiedFocus any
	var focusAnchor string
	if hint, ok := outbound.ParseInteractionFocus(focus, text); ok {
		verifiedFocus, focusAnchor = string(focus), hint.Anchor
	}
	res, err := tx.Exec(ctx, projectInteractionSQL, outboundID, domain.SnapshotVersion, domain.ReasonExplicitMention,
		domain.ReasonFocusFollowup, domain.ReasonSceneDirected, domain.ReasonDirectNameCall, verifiedFocus, focusAnchor)
	if err != nil {
		return false, err
	}
	return res.RowsAffected() == 1, tx.Commit(ctx)
}

// shortcut: one confirmed text delivery per job, extend when multi-send completion and obligation proofs are defined.
// 每个任务仅纳入一条已确认送达的文本，待定义多条投递完结及义务的证据后扩展。
const projectInteractionSQL = `WITH proof AS (
 SELECT src.id AS source_id, src.sender_id, src.created_at AS source_at, src.segments, src.conversation_id, src.bot_id,
        h.id AS reply_id, h.created_at AS replied_at, o.id AS outbound_id, j.id AS job_id, d.reason_code,
        s.input->'Focus'->>'OutboundID' AS focus,
        CASE WHEN s.input @> '{"GroupParticipation":true,"IntentAsked":true}'::jsonb
          AND s.semantic @> '{"Available":true,"group_participation":{"status":"complete","relation":"same_speaker_continuation","candidate_bound":true,"message_state":"complete"}}'::jsonb
          AND jsonb_typeof(s.semantic#>'{group_participation,bound_reply_message_id}')='number'
          THEN s.semantic#>>'{group_participation,bound_reply_message_id}' END AS participation_anchor,
        (s.input#>'{CallIdentity,BotID}'=to_jsonb(c.bot_id) AND
         EXISTS (SELECT 1 FROM jsonb_each(CASE WHEN jsonb_typeof(s.input->'CallIdentity')='object'
                        THEN s.input->'CallIdentity' ELSE '{}'::jsonb END) AS name(key,value)
                 WHERE key IN ('CallName','QQNickname','GroupNickname') AND jsonb_typeof(value)='string' AND trim(value#>>'{}')<>'')
         AND NOT (s.input ? 'Focus')
         AND s.input->'Task' @> jsonb_build_object('BotID',c.bot_id,'Kind','group','TargetID',c.target_id,'ConversationID',c.id,
           'JobID',j.id,'Message',jsonb_build_object('RowID',src.id,'SenderID',src.sender_id,'MessageID',src.platform_message_id))
         AND (d.reason_code=$6 OR (d.reason_code=$5 AND s.input @> '{"SemanticV3":true,"IntentAsked":true}'::jsonb
           AND s.semantic @> '{"Available":true,"Target":"self_agent","SemanticV3":{"status":"complete","trigger_evidence_bound":true,"prediction":{
             "schema_version":"intent-semantic-v3","target":"self_agent","focus_relation":"none","response_need":"required",
             "message_state":"complete","control":"none"}}}'::jsonb
           AND s.semantic#>>'{SemanticV3,prediction,speech_act}' IN ('question','request')
           AND s.semantic#>>'{SemanticV3,prediction,resolution}' IN ('unresolved','partial')
           AND COALESCE(s.semantic#>>'{SemanticV3,prediction,focus_candidate_id}','')=''
           AND s.semantic#>>'{SemanticV3Window,outcome}'='answered')
           OR (d.reason_code=$5 AND s.input @> '{"GroupParticipation":true,"IntentAsked":true}'::jsonb
             AND s.semantic @> '{"Available":true,"Control":"none","group_participation":{"status":"complete","relation":"directed_to_nagi","message_state":"complete"}}'::jsonb)
           )) AS text_direct,
        p.send_permit_instance AS policy_instance, p.version AS policy_version
 FROM agent_outbound_messages o
 JOIN message_jobs j ON j.id=o.job_id AND j.source_kind='incoming' AND j.status='done'
 JOIN messages src ON src.id=j.incoming_message_id AND src.bot_id=o.bot_id AND src.conversation_id=o.conversation_id
 JOIN conversations c ON c.id=src.conversation_id AND c.bot_id=src.bot_id AND c.kind='group' AND c.target_id=o.target_id
 ` + interactionPolicySQL + `
 JOIN messages h ON h.outbound_id=o.id AND h.conversation_id=c.id AND h.bot_id=c.bot_id AND h.sender_id=c.bot_id
   AND h.direction='outgoing' AND h.sent_status='sent' AND h.control_kind='' AND h.platform_message_id=o.platform_message_id
   AND h.text_content=o.text_content
 JOIN intent_decision_runs run ON run.job_id=j.id AND run.claim_token=o.claim_token AND run.bot_id=c.bot_id
   AND run.conversation_id=c.id AND run.state='completed' AND run.reply_started
 JOIN intent_decisions d ON d.id=run.decision_id AND d.job_id=j.id AND d.decision='reply'
 JOIN intent_decision_snapshots s ON s.decision_id=d.id AND s.snapshot_version=$2 AND s.run_id=run.id::text
   AND s.input @> '{"GenerationEligible":true}'::jsonb
 WHERE o.id=$1 AND o.status='sent' AND o.platform_message_id<>0 AND o.target_kind='group'
   AND trim(o.text_content)<>''
   AND ((o.action IN ('send_group_msg','send_msg') AND o.tool_call_id='final') OR (
     o.action='send_msg' AND o.tool_call_id ~ '^explicit:v1:[0-9a-f]{64}$' AND o.run_id='job-'||j.id
     AND o.payload->'params' @> jsonb_build_object('message_type','group','group_id',c.target_id)
     AND o.payload->'segments'=h.segments
     AND NOT EXISTS (SELECT 1 FROM agent_outbound_messages extra WHERE extra.job_id=j.id AND extra.id<>o.id)
     AND EXISTS (
       SELECT 1 FROM ai_audit_runs a
       JOIN ai_audit_events e ON e.run_id=a.id AND e.stage='tool.execute' AND e.status='succeeded' AND e.error_code=''
       JOIN ai_audit_events worker ON worker.run_id=a.id AND worker.stage='worker.process' AND worker.operation_id='worker.process'
         AND worker.sequence=0 AND worker.status='done' AND worker.error_code=''
       JOIN ai_audit_events decision ON decision.run_id=a.id AND decision.stage='intent.decision' AND decision.status='succeeded' AND decision.error_code=''
       WHERE a.operation_id='job:'||j.id||':claim:'||run.claim_token AND a.id::text=s.input->>'WorkerAuditRunID'
         AND a.job_id=j.id AND a.bot_id=c.bot_id AND a.conversation_id=c.id AND a.status='done' AND a.error_code=''
         AND worker.input @> jsonb_build_object('job_id',j.id,'conversation_id',c.id,'scope_type','group','target_id',c.target_id,
                                               'message_id',src.id,'sender_id',src.sender_id)
         AND decision.output->'decision' @> jsonb_build_object('RunID',run.id,'Decision','reply','ReasonCode',d.reason_code)
         AND e.input @> jsonb_build_object('tool','qq.send_msg','outbound_slot',o.tool_call_id)
         AND e.output @> jsonb_build_object('status','ok','outbound_receipt',jsonb_build_object('status','sent','sequence',o.sequence,
                                                                                               'message_id',o.platform_message_id))
         AND (NOT (e.output ? 'result') OR CASE WHEN jsonb_typeof(e.output->'result')='string'
                 AND (e.output->>'result') IS JSON OBJECT WITH UNIQUE KEYS AND pg_input_is_valid(e.output->>'result','jsonb')
               THEN (e.output->>'result')::jsonb @> jsonb_build_object('status','sent','sequence',o.sequence,
                                                                      'data',jsonb_build_object('message_id',o.platform_message_id)) END)
         AND a.started_at<=worker.started_at AND worker.started_at<=run.started_at
         AND run.finished_at<=e.started_at AND decision.finished_at<=e.started_at
         AND e.started_at<=o.created_at AND o.created_at<=o.updated_at AND o.updated_at=h.created_at
         AND o.updated_at<=e.finished_at AND e.finished_at<=worker.finished_at AND worker.finished_at<=a.finished_at
         AND a.finished_at<=statement_timestamp()
         AND NOT EXISTS (SELECT 1 FROM ai_audit_events other WHERE other.run_id=a.id AND other.id<>e.id
                           AND other.stage='tool.execute' AND starts_with(other.input->>'tool','qq.send_'))
         AND NOT EXISTS (SELECT 1 FROM ai_audit_events other WHERE other.run_id=a.id AND other.id<>decision.id
                           AND other.stage='intent.decision' AND other.output#>>'{decision,RunID}'=run.id::text)
     )
   ))
   AND NOT (o.payload ?| ARRAY['cross_group_fact','consent_read_digest'])
   AND (NOT (o.payload ? 'interaction_focus') OR (o.payload->'interaction_focus'=$7::jsonb AND EXISTS (
         SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(h.segments)='array' THEN h.segments ELSE '[]'::jsonb END) seg
         WHERE seg->>'type'='text' AND strpos(seg#>>'{data,text}',$8)>0)))
   AND src.direction='incoming' AND src.control_kind='' AND src.platform_message_id<>0 AND src.sender_id>0 AND src.sender_id<>c.bot_id
   AND src.id<h.id AND src.created_at<=h.created_at AND h.created_at<=statement_timestamp()
   AND h.created_at>statement_timestamp()-interval '90 seconds' AND src.created_at>=p.updated_at
   AND NOT EXISTS (SELECT 1 FROM messages ambiguous WHERE ambiguous.conversation_id=c.id AND ambiguous.bot_id=c.bot_id
                   AND ambiguous.platform_message_id=h.platform_message_id AND ambiguous.id<>h.id)
   AND NOT EXISTS (SELECT 1 FROM agent_outbound_messages other WHERE other.job_id=j.id AND other.id<>o.id
                                     AND other.status IN ('sent','sending','unknown'))
), directed AS (
 SELECT p.*, a.quote_count, a.quote_id, a.foreign_at, a.self_at
 FROM proof p CROSS JOIN LATERAL (
  SELECT count(*) FILTER (WHERE seg->>'type'='reply') AS quote_count,
         max(seg->'data'->>'id') FILTER (WHERE seg->>'type'='reply') AS quote_id,
         COALESCE(bool_or(seg->>'type'='at' AND (seg->'data'->>'qq') IS DISTINCT FROM p.bot_id::text),false) AS foreign_at,
         COALESCE(bool_or(seg->>'type'='at' AND seg->'data'->>'qq'=p.bot_id::text),false) AS self_at
  FROM jsonb_array_elements(p.segments) AS seg
 ) a WHERE NOT a.foreign_at
), linked AS (
 SELECT p.*, prev.interaction_id, prev.root_message_id, prev.opened_at
 FROM directed p LEFT JOIN LATERAL (
  SELECT prev.interaction_id, prev.root_message_id, prev.opened_at
  FROM messages anchor JOIN agent_outbound_messages prior ON prior.id=anchor.outbound_id
  JOIN intent_interaction_turns prev ON prev.reply_message_id=anchor.id
  JOIN messages owner ON owner.id=prev.source_message_id AND owner.sender_id=p.sender_id
  JOIN intent_interaction_turns root ON root.source_message_id=prev.root_message_id AND root.interaction_id=prev.interaction_id
  WHERE anchor.bot_id=p.bot_id AND anchor.conversation_id=p.conversation_id AND anchor.sender_id=p.bot_id
    AND owner.bot_id=p.bot_id AND owner.conversation_id=p.conversation_id
    AND anchor.direction='outgoing' AND anchor.sent_status='sent' AND anchor.control_kind=''
    AND prior.status='sent' AND anchor.platform_message_id=prior.platform_message_id AND prior.platform_message_id<>0
    AND prev.policy_instance=p.policy_instance AND prev.policy_version=p.policy_version
    AND anchor.id<p.source_id AND anchor.created_at<=p.source_at AND anchor.created_at>p.source_at-interval '90 seconds'
    AND p.replied_at<prev.opened_at+interval '10 minutes'
    AND NOT EXISTS (SELECT 1 FROM intent_interaction_turns later WHERE later.interaction_id=prev.interaction_id
                    AND (later.replied_at,later.reply_message_id)>(prev.replied_at,prev.reply_message_id))
    AND ((p.quote_count=1 AND anchor.platform_message_id::text=p.quote_id AND NOT EXISTS (
           SELECT 1 FROM messages ambiguous WHERE ambiguous.conversation_id=p.conversation_id AND ambiguous.bot_id=p.bot_id
             AND ambiguous.platform_message_id=anchor.platform_message_id AND ambiguous.id<>anchor.id))
      OR (p.quote_count=0 AND p.reason_code=$4 AND prior.id::text=p.focus
          AND prior.focus_claim_job_id=p.job_id AND prior.focus_consumed_by=p.outbound_id)
      OR (p.quote_count=0 AND p.reason_code IN ($3,$4) AND anchor.platform_message_id::text=p.participation_anchor
          AND prior.focus_claim_job_id=p.job_id AND prior.focus_consumed_by=p.outbound_id
          AND NOT EXISTS (SELECT 1 FROM messages ambiguous WHERE ambiguous.conversation_id=p.conversation_id AND ambiguous.bot_id=p.bot_id
                          AND ambiguous.platform_message_id=anchor.platform_message_id AND ambiguous.id<>anchor.id)))
 ) prev ON true
 WHERE prev.interaction_id IS NOT NULL OR (p.quote_count=0 AND ((p.self_at AND p.reason_code=$3) OR p.text_direct))
)
INSERT INTO intent_interaction_turns(source_message_id,root_message_id,reply_message_id,interaction_id,policy_instance,policy_version,opened_at,replied_at)
SELECT source_id, COALESCE(root_message_id,source_id),reply_id,COALESCE(interaction_id,gen_random_uuid()),policy_instance,policy_version,
       COALESCE(opened_at,replied_at),replied_at
FROM linked ON CONFLICT DO NOTHING`

// ActiveInteractions reads proof available before the incoming row and under the current history policy.
// ActiveInteractions 在当前历史权限下读取早于当前入站消息的证据。
func (r *DecisionsRepo) ActiveInteractions(ctx context.Context, turn contracts.InteractionQuery) ([]contracts.InteractionSnapshot, error) {
	if _, err := uuid.Parse(turn.ConversationID); err != nil || turn.BotID <= 0 || turn.GroupID <= 0 || turn.OwnerSenderID <= 0 || turn.CurrentMessageRowID <= 0 {
		return nil, nil
	}
	return readActiveInteractions(ctx, r.pool.DB, turn, nil)
}

func readActiveInteractions(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, turn contracts.InteractionQuery, asOf any) ([]contracts.InteractionSnapshot, error) {
	rows, err := db.QueryContext(ctx, activeInteractionsSQL, turn.ConversationID, turn.BotID, turn.GroupID, turn.OwnerSenderID, turn.CurrentMessageRowID, asOf)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contracts.InteractionSnapshot
	for rows.Next() {
		s := contracts.InteractionSnapshot{ConversationID: turn.ConversationID, BotID: turn.BotID, GroupID: turn.GroupID, OwnerSenderID: turn.OwnerSenderID, PendingObligations: []string{}}
		var completed contracts.InteractionTurn
		if err := rows.Scan(&s.ID, &s.OpenedAt, &s.LastActivityAt, &s.ExpiresAt, &completed.SourceMessageRowID, &completed.ReplyMessageRowID, &completed.OutboundID, &completed.TopicID, &completed.SourceAt, &completed.RepliedAt); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != s.ID {
			out = append(out, s)
		}
		last := &out[len(out)-1]
		last.CompletedTurns = append(last.CompletedTurns, completed)
	}
	return out, rows.Err()
}

const activeInteractionsSQL = `WITH eligible AS (
 SELECT t.*, src.created_at AS source_at, h.outbound_id, x.topic_id
 FROM messages cur JOIN conversations c ON c.id=cur.conversation_id AND c.bot_id=cur.bot_id
 ` + interactionPolicySQL + `
 JOIN messages src ON src.conversation_id=c.id AND src.bot_id=c.bot_id AND src.sender_id=cur.sender_id
   AND src.direction='incoming' AND src.control_kind='' AND src.id<cur.id
   AND src.created_at>=cur.created_at-interval '10 minutes'
 JOIN intent_interaction_turns t ON t.source_message_id=src.id
   AND t.policy_instance=p.send_permit_instance AND t.policy_version=p.version
 JOIN intent_interaction_turns root ON root.source_message_id=t.root_message_id AND root.interaction_id=t.interaction_id
 JOIN messages h ON h.id=t.reply_message_id AND h.conversation_id=c.id AND h.bot_id=c.bot_id AND h.sender_id=c.bot_id
   AND h.direction='outgoing' AND h.sent_status='sent' AND h.control_kind='' AND h.id<cur.id AND h.created_at<=cur.created_at
 JOIN agent_outbound_messages o ON o.id=h.outbound_id AND o.status='sent' AND o.platform_message_id=h.platform_message_id
 LEFT JOIN group_topic_inputs x ON x.route_id=src.id AND x.conversation_id=c.id
 WHERE cur.id=$5 AND cur.conversation_id=$1 AND c.bot_id=$2 AND c.target_id=$3 AND c.kind='group'
   AND cur.sender_id=$4 AND cur.sender_id<>c.bot_id AND cur.direction='incoming' AND cur.control_kind=''
   AND cur.created_at<=COALESCE($6::timestamptz,statement_timestamp())
   AND t.opened_at>COALESCE($6::timestamptz,statement_timestamp())-interval '10 minutes'
), recent AS (
 SELECT *, row_number() OVER (PARTITION BY interaction_id ORDER BY replied_at DESC,reply_message_id DESC) AS n,
        max(replied_at) OVER (PARTITION BY interaction_id) AS last_at
 FROM eligible
), active AS (
 SELECT interaction_id, last_at, LEAST(last_at+interval '90 seconds',opened_at+interval '10 minutes') AS expires_at
 FROM recent WHERE n=1 AND LEAST(last_at+interval '90 seconds',opened_at+interval '10 minutes')>COALESCE($6::timestamptz,statement_timestamp())
 ORDER BY last_at DESC,interaction_id LIMIT 3
)
SELECT r.interaction_id,r.opened_at,a.last_at,a.expires_at,r.source_message_id,r.reply_message_id,r.outbound_id,r.topic_id,r.source_at,r.replied_at
FROM active a JOIN recent r USING (interaction_id) WHERE r.n<=4
ORDER BY a.last_at DESC,r.interaction_id,r.replied_at,r.reply_message_id`
