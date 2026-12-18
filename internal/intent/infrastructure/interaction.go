package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
)

var _ contracts.InteractionReader = (*DecisionsRepo)(nil)

const interactionPolicySQL = `JOIN LATERAL (
 SELECT enabled, store_messages, allow_history_read, reply_mode, send_permit_instance, version, updated_at
 FROM scope_policies WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id)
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
	err = tx.QueryRow(ctx, `SELECT c.id FROM agent_outbound_messages o JOIN conversations c ON c.id=o.conversation_id WHERE o.id=$1 AND o.created_at >= (SELECT applied_at FROM schema_migrations WHERE version=20261214190000) FOR KEY SHARE OF c`, outboundID).Scan(&conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, contracts.LockInteractionSQL, conversationID); err != nil {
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
		result, err := tx.Exec(ctx, refreshStreamedFocusSQL, outboundID, verifiedFocus, focusAnchor)
		if err != nil {
			return false, err
		}
		if result.RowsAffected() == 1 {
			return true, tx.Commit(ctx)
		}
	}
	var turn projectedTurn
	err = tx.QueryRow(ctx, projectInteractionSQL, outboundID, domain.SnapshotVersion, domain.ReasonExplicitMention,
		domain.ReasonFocusFollowup, domain.ReasonSceneDirected, domain.ReasonDirectNameCall, verifiedFocus, focusAnchor).
		Scan(&turn.source, &turn.root, &turn.reply, &turn.id, &turn.policy, &turn.version, &turn.opened, &turn.replied,
			&turn.job, &turn.decision, &turn.previous, &turn.extra, &turn.kind, &turn.slots, &turn.conversationPrevious, &turn.conversationDeadline)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	wrote, err := writeProjectedTurn(ctx, tx, conversationID, outboundID, turn)
	if err != nil || !wrote {
		return false, err
	}
	return true, tx.Commit(ctx)
}

const refreshStreamedFocusSQL = `WITH refreshed AS (
 UPDATE intent_interaction_turns t SET kind=$2::jsonb->>'kind',expected_slots=$2::jsonb->'expected_slots',
 expires_at=GREATEST(t.expires_at,h.created_at+interval '5 minutes')
 FROM agent_outbound_messages o JOIN conversations c ON c.id=o.conversation_id AND c.bot_id=o.bot_id
   AND c.kind=o.target_kind AND c.target_id=o.target_id
 ` + interactionPolicySQL + `
 JOIN messages h ON h.outbound_id=o.id AND h.bot_id=c.bot_id AND h.conversation_id=c.id AND h.sender_id=c.bot_id
  AND h.direction='outgoing' AND h.sent_status='sent' AND h.control_kind='' AND h.platform_message_id=o.platform_message_id
 JOIN message_jobs j ON j.id=o.job_id AND j.source_kind='incoming' AND NOT j.source_recalled
 JOIN messages src ON src.id=j.incoming_message_id AND src.bot_id=c.bot_id AND src.conversation_id=c.id
   AND (c.kind='group' OR (c.kind='private' AND c.target_id=src.sender_id))
 JOIN intent_interactions i ON i.conversation_id=c.id AND i.current_source_message_id=src.id AND i.owner_sender_id=src.sender_id
 WHERE o.id=$1 AND o.tool_call_id='final:part:1' AND o.status='sent' AND p.reply_mode='intent_based'
   AND t.source_message_id=src.id AND t.reply_message_id=h.id AND t.policy_instance=p.send_permit_instance AND t.policy_version=p.version
   AND i.state='open' AND t.state IN ('open','collecting') AND t.kind IN ('general','social')
   AND h.created_at+interval '5 minutes'>statement_timestamp()
   AND h.text_content=o.text_content AND o.payload->'interaction_focus'=$2::jsonb
   AND EXISTS(SELECT 1 FROM jsonb_array_elements(h.segments) seg WHERE seg->>'type'='text'
     AND strpos(seg#>>'{data,text}',$3)>0)
 RETURNING t.interaction_id
)
UPDATE intent_interactions i SET version=i.version+1 FROM refreshed f WHERE i.id=f.interaction_id`

const independentParticipationSQL = `COALESCE(s.input @> '{"GroupParticipation":true,"IntentAsked":true}'::jsonb
 AND s.semantic @> '{"Available":true,"Control":"none","group_participation":{"status":"complete","relation":"directed_to_nagi","message_state":"complete"}}'::jsonb
 AND (s.semantic @> '{"group_participation":{"task_scope":"new_request"}}'::jsonb
   OR s.input @> '{"Request":{"ParticipationNewRequest":true}}'::jsonb),false)`

const independentQuoteProofSQL = ` FROM messages anchor
 JOIN agent_outbound_messages prior ON prior.id=anchor.outbound_id AND prior.status='sent'
  AND prior.bot_id=p.bot_id AND prior.conversation_id=p.conversation_id
  AND prior.target_kind='group' AND prior.target_id=p.target_id AND prior.platform_message_id=anchor.platform_message_id
 JOIN message_jobs origin ON origin.id=prior.job_id AND NOT origin.source_recalled
 WHERE anchor.conversation_id=p.conversation_id AND anchor.bot_id=p.bot_id AND anchor.sender_id=p.bot_id
  AND anchor.direction='outgoing' AND anchor.sent_status='sent' AND anchor.control_kind='' AND anchor.platform_message_id<>0
  AND anchor.id<p.source_id AND anchor.created_at<=p.source_at
  AND NOT EXISTS (SELECT 1 FROM messages duplicate WHERE duplicate.conversation_id=p.conversation_id
    AND duplicate.bot_id=p.bot_id AND duplicate.platform_message_id=anchor.platform_message_id AND duplicate.id<>anchor.id)`

// 投影和发送恢复沿用已确认回执的绑定格式；决策回放另行要求当前策略版本。
var dialogueDecisionSQL = `COALESCE(s.input @> '{"GroupParticipation":true}'::jsonb
 AND s.semantic#>'{group_participation,dialogue_version}' IN ('1'::jsonb,'2'::jsonb,'4'::jsonb,'5'::jsonb,'` + strconv.Itoa(domain.DialogueVersion) + `'::jsonb),false)`

var projectInteractionSQL = `WITH proof AS (
 SELECT src.id AS source_id, src.sender_id, src.created_at AS source_at, src.segments, src.conversation_id, src.bot_id,
        h.id AS reply_id, h.created_at AS replied_at, o.id AS outbound_id, j.id AS job_id, d.id AS decision_id, d.reason_code,
        c.target_id,c.kind AS conversation_kind, ` + independentParticipationSQL + ` AS independent_request,
        ` + dialogueDecisionSQL + ` AS dialogue,
        s.semantic#>'{group_participation,binding}' AS binding,
        split_part(s.semantic#>>'{group_participation,action}','@',1) AS action,
        s.semantic#>>'{group_participation,social_intent}' AS social_intent,
        CASE WHEN o.payload->'interaction_focus'=$7::jsonb AND EXISTS (
         SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(h.segments)='array' THEN h.segments ELSE '[]'::jsonb END) seg
         WHERE seg->>'type'='text' AND strpos(seg#>>'{data,text}',$8)>0)
         THEN $7::jsonb END AS verified_focus,
        s.semantic#>'{group_participation,conversation_binding}' AS conversation_binding,
        COALESCE(s.semantic#>'{group_participation,conversation_restart}'='true'::jsonb,false) AS conversation_restart,
        (` + dialogueDecisionSQL + `
         AND s.semantic @> '{"Available":true,"group_participation":{"status":"complete","addressee":"bot","message_state":"complete"}}'::jsonb
         AND s.input->'Task' @> jsonb_build_object('BotID',c.bot_id,'Kind',c.kind,'TargetID',c.target_id,'ConversationID',c.id,
             'JobID',j.id,'Message',jsonb_build_object('RowID',src.id,'SenderID',src.sender_id,'MessageID',src.platform_message_id))
         AND (s.semantic#>>'{group_participation,task_scope}'='new_request' OR s.semantic#>'{group_participation,binding}' IS NULL)
        ) AS dialogue_new_round,
        s.input->'Focus'->>'OutboundID' AS focus,
        (s.input @> '{"GroupParticipation":true,"IntentAsked":true}'::jsonb
          AND s.input->'Task' @> jsonb_build_object('BotID',c.bot_id,'Kind','group','TargetID',c.target_id,'ConversationID',c.id,
            'JobID',j.id,'Message',jsonb_build_object('RowID',src.id,'SenderID',src.sender_id,'MessageID',src.platform_message_id))
          AND s.semantic @> '{"Available":true,"Control":"none","group_participation":{"status":"complete","message_state":"complete","foreign_mentions_are_referents":true}}'::jsonb
          AND s.semantic#>>'{group_participation,relation}' IN ('same_speaker_continuation','directed_to_nagi')) AS referent_at,
        CASE WHEN s.input @> '{"GroupParticipation":true,"IntentAsked":true}'::jsonb
          AND s.semantic @> '{"Available":true,"group_participation":{"status":"complete","relation":"same_speaker_continuation","candidate_bound":true,"message_state":"complete"}}'::jsonb
          AND jsonb_typeof(s.semantic#>'{group_participation,bound_reply_message_id}')='number'
          THEN s.semantic#>>'{group_participation,bound_reply_message_id}' END AS participation_anchor,
        CASE WHEN s.input @> '{"GroupParticipation":true,"IntentAsked":true}'::jsonb
          AND s.semantic @> '{"Available":true,"Control":"none","group_participation":{"status":"complete","relation":"directed_to_nagi","message_state":"complete","correction":"expired_turn_new"}}'::jsonb
          AND jsonb_typeof(s.semantic#>'{group_participation,historical_reply_id}')='number'
          THEN s.semantic#>>'{group_participation,historical_reply_id}' END AS history_anchor,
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
 JOIN message_jobs j ON j.id=o.job_id AND j.source_kind='incoming' AND NOT j.source_recalled AND j.status IN ('processing','done','failed')
 JOIN messages src ON src.id=j.incoming_message_id AND src.bot_id=o.bot_id AND src.conversation_id=o.conversation_id
 JOIN conversations c ON c.id=src.conversation_id AND c.bot_id=src.bot_id AND c.kind=o.target_kind AND c.target_id=o.target_id
   AND (c.kind='group' OR (c.kind='private' AND c.target_id=src.sender_id))
 ` + interactionPolicySQL + `
 JOIN messages h ON h.outbound_id=o.id AND h.conversation_id=c.id AND h.bot_id=c.bot_id AND h.sender_id=c.bot_id
   AND h.direction='outgoing' AND h.sent_status='sent' AND h.control_kind='' AND h.platform_message_id=o.platform_message_id
   AND h.text_content=o.text_content
 JOIN intent_decision_runs run ON run.job_id=j.id AND
   (run.claim_token=o.claim_token OR (j.delivery_continuation AND o.resume_digest IS NOT NULL
      AND run.finished_at<=o.created_at AND NOT EXISTS(SELECT 1 FROM intent_decision_runs newer
        WHERE newer.job_id=j.id AND newer.reply_started AND newer.finished_at<=o.created_at AND newer.finished_at>run.finished_at)))
   AND run.bot_id=c.bot_id
   AND run.conversation_id=c.id AND run.state='completed' AND run.reply_started
 JOIN intent_decisions d ON d.id=run.decision_id AND d.job_id=j.id AND d.decision='reply'
 JOIN intent_decision_snapshots s ON s.decision_id=d.id AND s.snapshot_version=$2 AND s.run_id=run.id::text
   AND s.input @> '{"GenerationEligible":true}'::jsonb
 WHERE o.id=$1 AND p.reply_mode='intent_based' AND o.status='sent' AND o.platform_message_id<>0
   AND trim(o.text_content)<>''
   AND ((o.action IN ('send_group_msg','send_private_msg','send_msg') AND (o.tool_call_id='final' OR o.tool_call_id ~ '^final:part:[1-9][0-9]*$')) OR (
     o.action='send_msg' AND o.tool_call_id ~ '^explicit:v1:[0-9a-f]{64}$' AND o.run_id='job-'||j.id
     AND o.payload->'params' @> CASE c.kind
       WHEN 'group' THEN jsonb_build_object('message_type',c.kind,'group_id',c.target_id)
       ELSE jsonb_build_object('message_type',c.kind,'user_id',c.target_id) END
     AND o.payload->'segments'=h.segments
     AND EXISTS (
       SELECT 1 FROM ai_audit_runs a
       JOIN ai_audit_events e ON e.run_id=a.id AND e.stage='tool.execute' AND e.status='succeeded' AND e.error_code=''
       JOIN ai_audit_events worker ON worker.run_id=a.id AND worker.stage='worker.process' AND worker.operation_id='worker.process'
         AND worker.sequence=0
       JOIN ai_audit_events decision ON decision.run_id=a.id AND decision.stage='intent.decision' AND decision.status='succeeded' AND decision.error_code=''
       WHERE a.operation_id='job:'||j.id||':claim:'||run.claim_token AND a.id::text=s.input->>'WorkerAuditRunID'
         AND a.job_id=j.id AND a.bot_id=c.bot_id AND a.conversation_id=c.id
         AND worker.input @> jsonb_build_object('job_id',j.id,'conversation_id',c.id,'scope_type',c.kind,'target_id',c.target_id,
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
         AND o.updated_at<=e.finished_at AND e.finished_at<=statement_timestamp()
         AND (worker.finished_at IS NULL OR e.finished_at<=worker.finished_at)
         AND NOT EXISTS (SELECT 1 FROM ai_audit_events other WHERE other.run_id=a.id AND other.id<>e.id
                           AND other.stage='tool.execute' AND starts_with(other.input->>'tool','qq.send_')
                           AND (other.input->>'tool'<>'qq.send_msg' OR other.input->>'outbound_slot'=o.tool_call_id))
         AND NOT EXISTS (SELECT 1 FROM ai_audit_events other WHERE other.run_id=a.id AND other.id<>decision.id
                           AND other.stage='intent.decision' AND other.output#>>'{decision,RunID}'=run.id::text)
     )
   ))
   AND NOT (o.payload ?| ARRAY['cross_group_fact','consent_read_digest'])
   AND (c.kind<>'group' OR NOT EXISTS (SELECT 1 FROM group_source_recalls recall WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id
    AND recall.platform_message_id=src.platform_message_id AND recall.sender_id=src.sender_id))
   AND src.direction='incoming' AND src.control_kind='' AND src.platform_message_id<>0 AND src.sender_id>0 AND src.sender_id<>c.bot_id
   AND src.id<h.id AND src.created_at<=h.created_at AND h.created_at<=statement_timestamp()
   AND h.created_at>statement_timestamp()-interval '30 minutes' AND src.created_at>=p.updated_at
   AND NOT EXISTS (SELECT 1 FROM messages ambiguous WHERE ambiguous.conversation_id=c.id AND ambiguous.bot_id=c.bot_id
                   AND ambiguous.platform_message_id=h.platform_message_id AND ambiguous.id<>h.id)
   AND NOT EXISTS (SELECT 1 FROM (` + contracts.InteractionReceiptSQL + `) WHERE reply_message_id=h.id)
), directed AS (
 SELECT p.*, a.quote_count, a.quote_id, a.foreign_at, a.self_at
 FROM proof p CROSS JOIN LATERAL (
  SELECT count(*) FILTER (WHERE seg->>'type'='reply') AS quote_count,
         max(seg->'data'->>'id') FILTER (WHERE seg->>'type'='reply') AS quote_id,
         COALESCE(bool_or(seg->>'type'='at' AND (seg->'data'->>'qq') IS DISTINCT FROM p.bot_id::text),false) AS foreign_at,
         COALESCE(bool_or(seg->>'type'='at' AND seg->'data'->>'qq'=p.bot_id::text),false) AS self_at
  FROM jsonb_array_elements(p.segments) AS seg
 ) a WHERE p.dialogue OR NOT a.foreign_at OR p.referent_at
), linked AS (
 SELECT p.*, COALESCE(existing.interaction_id,prev.interaction_id) AS interaction_id,
        COALESCE(existing.root_message_id,prev.root_message_id) AS root_message_id,
        COALESCE(existing.opened_at,prev.opened_at) AS opened_at,
        prev.source_message_id AS previous_source, conversation_parent.source_message_id AS conversation_previous,
        p.replied_at+interval '5 minutes' AS conversation_deadline,
        existing.id IS NOT NULL AS extra
 FROM directed p
 LEFT JOIN intent_interaction_turns existing ON existing.source_message_id=p.source_id
    AND existing.policy_instance=p.policy_instance AND existing.policy_version=p.policy_version
 LEFT JOIN LATERAL (
  SELECT t.source_message_id
  FROM intent_interactions i
  JOIN intent_interaction_turns t ON t.source_message_id=i.current_source_message_id AND t.interaction_id=i.id
  JOIN messages parent_source ON parent_source.id=t.source_message_id AND parent_source.sender_id=p.sender_id
    AND parent_source.conversation_id=p.conversation_id AND parent_source.bot_id=p.bot_id
    AND parent_source.direction='incoming' AND parent_source.control_kind='' AND parent_source.platform_message_id<>0
  JOIN (` + contracts.InteractionReceiptSQL + `) receipt ON receipt.source_message_id=t.source_message_id
  JOIN messages parent_reply ON parent_reply.id=receipt.reply_message_id AND parent_reply.bot_id=p.bot_id
    AND parent_reply.conversation_id=p.conversation_id AND parent_reply.sender_id=p.bot_id
    AND parent_reply.direction='outgoing' AND parent_reply.sent_status='sent' AND parent_reply.control_kind=''
    AND parent_reply.created_at=receipt.replied_at AND parent_reply.platform_message_id<>0
  JOIN agent_outbound_messages sent ON sent.id=parent_reply.outbound_id AND sent.status='sent'
    AND sent.bot_id=p.bot_id AND sent.conversation_id=p.conversation_id AND sent.target_kind=p.conversation_kind
    AND sent.target_id=p.target_id AND sent.platform_message_id=parent_reply.platform_message_id
  JOIN message_jobs origin ON origin.id=sent.job_id AND origin.incoming_message_id=parent_source.id AND NOT origin.source_recalled
  WHERE p.dialogue AND p.dialogue_new_round AND p.conversation_binding @>
    jsonb_build_object('InteractionID',i.id,'Version',i.version,'SourceRowID',parent_source.id,'ReplyRowID',parent_reply.id)
    AND i.conversation_id=p.conversation_id AND i.owner_sender_id=p.sender_id AND i.state='open'
    AND t.state IN ('open','collecting') AND t.policy_instance=p.policy_instance AND t.policy_version=p.policy_version
    AND parent_source.id<parent_reply.id AND parent_reply.id<p.source_id
    AND parent_source.created_at<=parent_reply.created_at AND parent_reply.created_at<=p.source_at
    AND p.source_at<i.last_activity_at+interval '5 minutes'
    AND NOT EXISTS (SELECT 1 FROM messages duplicate WHERE duplicate.conversation_id=p.conversation_id
      AND duplicate.bot_id=p.bot_id AND duplicate.platform_message_id IN (parent_source.platform_message_id,parent_reply.platform_message_id)
      AND duplicate.id NOT IN (parent_source.id,parent_reply.id))
 ) conversation_parent ON true
 LEFT JOIN LATERAL (
  SELECT prev.interaction_id, prev.root_message_id, prev.opened_at, current_turn.source_message_id
  FROM messages anchor JOIN agent_outbound_messages prior ON prior.id=anchor.outbound_id
  JOIN (` + contracts.InteractionReceiptSQL + `) receipt ON receipt.reply_message_id=anchor.id
  JOIN intent_interaction_turns prev ON prev.source_message_id=receipt.source_message_id
  JOIN messages owner ON owner.id=prev.source_message_id AND owner.sender_id=p.sender_id
  LEFT JOIN intent_interactions i ON i.id=prev.interaction_id
  JOIN intent_interaction_turns current_turn ON current_turn.source_message_id=COALESCE(i.current_source_message_id,prev.source_message_id)
  WHERE existing.id IS NULL AND (p.dialogue OR (p.history_anchor IS NULL AND NOT p.independent_request))
    AND (i.id IS NULL OR (i.state='open' AND i.conversation_id=p.conversation_id AND i.owner_sender_id=p.sender_id))
    AND (p.conversation_kind<>'group' OR NOT EXISTS(SELECT 1 FROM messages current_source JOIN conversations c ON c.id=p.conversation_id
      JOIN group_source_recalls recall ON recall.bot_id=p.bot_id AND recall.group_id=c.target_id
       AND recall.platform_message_id=current_source.platform_message_id AND recall.sender_id=current_source.sender_id
       WHERE current_source.id=current_turn.source_message_id))
    AND anchor.bot_id=p.bot_id AND anchor.conversation_id=p.conversation_id AND anchor.sender_id=p.bot_id
    AND owner.bot_id=p.bot_id AND owner.conversation_id=p.conversation_id
    AND anchor.direction='outgoing' AND anchor.sent_status='sent' AND anchor.control_kind=''
    AND prior.status='sent' AND anchor.platform_message_id=prior.platform_message_id AND prior.platform_message_id<>0
    AND prior.conversation_id=p.conversation_id AND prior.bot_id=p.bot_id AND prior.target_kind=p.conversation_kind AND prior.target_id=p.target_id
    AND NOT EXISTS(SELECT 1 FROM message_jobs origin WHERE origin.id=prior.job_id AND origin.source_recalled)
    AND prev.policy_instance=p.policy_instance AND prev.policy_version=p.policy_version
    AND anchor.id<p.source_id AND anchor.created_at<=p.source_at
    AND current_turn.source_message_id<p.source_id
    AND ((current_turn.state IN ('open','collecting') AND p.source_at<COALESCE(i.last_activity_at,current_turn.replied_at)+interval '5 minutes')
      OR (current_turn.state IN ('claimed','frozen') AND current_turn.claim_job_id=p.job_id))
    AND p.source_at<COALESCE(i.last_activity_at,current_turn.replied_at)+interval '30 minutes'
    AND NOT EXISTS (SELECT 1 FROM messages ambiguous WHERE ambiguous.conversation_id=p.conversation_id AND ambiguous.bot_id=p.bot_id
                    AND ambiguous.platform_message_id=anchor.platform_message_id AND ambiguous.id<>anchor.id)
    AND (NOT p.dialogue OR CASE WHEN p.action='social_return' THEN current_turn.kind='invitation'
      ELSE current_turn.kind NOT IN ('invitation','social') END)
    AND ((p.dialogue AND p.binding @> jsonb_build_object('InteractionID',i.id,'SourceRowID',current_turn.source_message_id,'ReplyRowID',anchor.id)
          AND prev.source_message_id=current_turn.source_message_id AND current_turn.claim_job_id=p.job_id)
      OR (NOT p.dialogue AND ((p.quote_count=1 AND anchor.platform_message_id::text=p.quote_id)
      OR (p.quote_count=0 AND p.reason_code=$4 AND prior.id::text=p.focus
          AND prior.focus_claim_job_id=p.job_id AND prior.focus_consumed_by IS NOT NULL)
      OR (p.quote_count=0 AND p.reason_code IN ($3,$4) AND anchor.platform_message_id::text=p.participation_anchor
          AND (current_turn.claim_job_id=p.job_id OR (prior.focus_claim_job_id=p.job_id AND prior.focus_consumed_by IS NOT NULL))))))
  ORDER BY prev.replied_at DESC LIMIT 1
 ) prev ON true
 WHERE existing.id IS NOT NULL OR prev.interaction_id IS NOT NULL OR (p.dialogue AND p.dialogue_new_round) OR
       (NOT p.dialogue AND ((p.conversation_kind='private' AND p.reason_code IN ($3,$5,$6)) OR
       (p.quote_count=0 AND p.participation_anchor IS NULL AND p.focus IS NULL AND ((p.self_at AND p.reason_code=$3) OR p.text_direct OR (p.history_anchor IS NOT NULL AND p.reason_code=$5)))
       OR (p.quote_count=1 AND p.independent_request AND p.reason_code=$3 AND EXISTS(
           SELECT 1` + independentQuoteProofSQL + ` AND anchor.platform_message_id::text=p.quote_id))
       OR (p.quote_count=1 AND p.history_anchor=p.quote_id AND p.reason_code=$3 AND EXISTS(
           SELECT 1 FROM messages h
           JOIN (` + contracts.InteractionReceiptSQL + `) receipt ON receipt.reply_message_id=h.id
           JOIN intent_interaction_turns t ON t.source_message_id=receipt.source_message_id
           JOIN messages owner ON owner.id=t.source_message_id AND owner.sender_id=p.sender_id
           JOIN agent_outbound_messages o ON o.id=h.outbound_id AND o.status='sent' AND o.platform_message_id=h.platform_message_id
           JOIN message_jobs j ON j.id=o.job_id AND NOT j.source_recalled
           JOIN intent_interactions i ON i.id=t.interaction_id AND i.state='expired'
           WHERE h.platform_message_id::text=p.quote_id AND h.conversation_id=p.conversation_id AND h.bot_id=p.bot_id
             AND h.sender_id=p.bot_id AND h.direction='outgoing' AND h.sent_status='sent' AND h.id<p.source_id
             AND h.created_at BETWEEN p.source_at-interval '30 minutes' AND p.source_at
             AND t.policy_instance=p.policy_instance AND t.policy_version=p.policy_version
             AND NOT EXISTS(SELECT 1 FROM messages duplicate WHERE duplicate.conversation_id=p.conversation_id
                AND duplicate.bot_id=p.bot_id AND duplicate.platform_message_id=h.platform_message_id AND duplicate.id<>h.id)))))
)
SELECT source_id,COALESCE(root_message_id,source_id),reply_id,COALESCE(interaction_id,gen_random_uuid()),policy_instance,policy_version,
       COALESCE(opened_at,replied_at),replied_at,job_id,decision_id,previous_source,extra,COALESCE(verified_focus->>'kind',CASE WHEN action IN ('direct_social','social_return') THEN 'social' ELSE 'general' END),
       COALESCE(verified_focus->'expected_slots',CASE WHEN action='direct_social' AND social_intent='listen'
         THEN '["listen"]'::jsonb ELSE '[]'::jsonb END),conversation_previous,conversation_deadline
FROM linked`

// ActiveInteractions reads proof available before the incoming row and under the current history policy.
// ActiveInteractions 在当前历史权限下读取早于当前入站消息的证据。
func (r *DecisionsRepo) ActiveInteractions(ctx context.Context, turn contracts.InteractionQuery) ([]contracts.InteractionSnapshot, error) {
	if _, err := uuid.Parse(turn.ConversationID); err != nil || !validInteractionQuery(turn) {
		return nil, nil
	}
	return readActiveInteractions(ctx, r.pool.DB, turn, nil, false)
}

func validInteractionQuery(turn contracts.InteractionQuery) bool {
	return (turn.Kind == "group" || turn.Kind == "private" && turn.OwnerSenderID == turn.TargetID) &&
		turn.BotID > 0 && turn.TargetID > 0 && turn.OwnerSenderID > 0 && turn.OwnerSenderID != turn.BotID && turn.CurrentMessageRowID > 0
}

func readActiveInteractions(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, turn contracts.InteractionQuery, asOf any, includeExpired bool) ([]contracts.InteractionSnapshot, error) {
	return readInteractionSnapshots(ctx, db, turn, asOf, includeExpired, false, nil)
}

func readInteractionSnapshots(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, turn contracts.InteractionQuery, asOf any, includeExpired, currentRetention bool, cutoff any) ([]contracts.InteractionSnapshot, error) {
	rows, err := db.QueryContext(ctx, activeInteractionsSQL, turn.ConversationID, turn.BotID, turn.TargetID, turn.OwnerSenderID, turn.CurrentMessageRowID, asOf, includeExpired, turn.Kind, currentRetention, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contracts.InteractionSnapshot
	for rows.Next() {
		s := contracts.InteractionSnapshot{ConversationID: turn.ConversationID, BotID: turn.BotID, Kind: turn.Kind, TargetID: turn.TargetID, OwnerSenderID: turn.OwnerSenderID, PendingObligations: []string{}}
		var completed contracts.InteractionTurn
		var focus, supplementIDs, slots, subjects []byte
		var body string
		if err := rows.Scan(&s.ID, &s.OpenedAt, &s.LastActivityAt, &s.ExpiresAt, &completed.SourceMessageRowID, &completed.ReplyMessageRowID, &completed.RootMessageRowID, &supplementIDs,
			&completed.OutboundID, &completed.TopicID, &completed.SourceAt, &completed.RepliedAt, &s.State,
			&s.CurrentSourceMessageRowID, &s.Version, &s.Expired, &s.ConversationSuperseded, &s.ConversationValidUntil,
			&completed.InterruptionCount, &focus, &body, &completed.Kind, &slots, &s.Paused, &s.TaskState, &subjects, &completed.WithheldSharedReply, &completed.InvalidSubjectEvidence); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(supplementIDs, &completed.SupplementMessageRowIDs); err != nil {
			return nil, err
		}
		if len(subjects) > 0 && json.Unmarshal(subjects, &completed.MemorySubjects) != nil {
			completed.MemorySubjects = nil
		}
		completed.Interrupted = completed.InterruptionCount > 0
		if completed.Kind == "social" {
			if err := json.Unmarshal(slots, &completed.ExpectedSlots); err != nil {
				return nil, err
			}
		} else {
			completed.Kind = "general"
		}
		if hint, ok := outbound.ParseInteractionFocus(focus, body); ok {
			completed.Kind, completed.ExpectedSlots, completed.TopicSwitchAllowed = hint.Kind, hint.ExpectedSlots, hint.TopicSwitchAllowed
		}
		if len(out) == 0 || out[len(out)-1].ID != s.ID {
			out = append(out, s)
		}
		last := &out[len(out)-1]
		if completed.Kind != "social" && completed.SourceMessageRowID == last.CurrentSourceMessageRowID && len(completed.ExpectedSlots) > 0 {
			last.PendingObligations = completed.ExpectedSlots
		}
		last.CompletedTurns = append(last.CompletedTurns, completed)
	}
	return out, rows.Err()
}

var activeInteractionsSQL = `WITH eligible AS (
 SELECT t.*, i.current_source_message_id, i.version, src.created_at AS source_at, h.outbound_id, x.topic_id, cur.created_at AS arrived_at,
        to_jsonb(ARRAY(SELECT material.id
         FROM jsonb_array_elements_text(COALESCE(source_job.reply_input_state->'members','[]'::jsonb)) member
         JOIN message_jobs merged ON merged.id=member.value::bigint AND merged.source_kind='incoming' AND NOT merged.source_recalled
          AND merged.reply_input_state @> jsonb_build_object('merged_into',source_job.id,'outcome','sent')
         JOIN messages material ON material.id=merged.incoming_message_id AND material.conversation_id=c.id
          AND material.bot_id=c.bot_id AND material.sender_id=src.sender_id AND material.direction='incoming'
          AND material.control_kind='' AND material.id>src.id AND material.id<cur.id
          AND material.created_at BETWEEN src.created_at AND h.created_at
         ORDER BY material.id)) AS supplement_ids,
        CASE WHEN NOT COALESCE(` + memory.SharedPreferenceOutputSQL + `,false)
          AND EXISTS (SELECT 1 FROM jsonb_array_elements(h.segments) seg WHERE seg->>'type'='text'
             AND strpos(seg#>>'{data,text}',o.payload#>>'{interaction_focus,anchor}')>0)
             THEN o.payload->'interaction_focus' END AS focus,
        CASE WHEN ` + memory.SharedPreferenceOutputSQL + ` THEN '' ELSE h.text_content END AS body,
        validated_subjects.subjects AS memory_subjects,
        proposed_subjects.subjects IS NOT NULL AND validated_subjects.subjects IS NULL AS invalid_subject_evidence,
        COALESCE(` + memory.SharedPreferenceOutputSQL + `,false) OR EXISTS(SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(proposed_subjects.subjects)='array'
          THEN proposed_subjects.subjects ELSE '[]'::jsonb END) prior_subject
          WHERE prior_subject->'UserID'<>to_jsonb(src.sender_id)) AS withheld_shared_reply,
        CASE WHEN c.kind='group' AND NOT $9 THEN (
         SELECT count(*) FROM messages aside WHERE aside.conversation_id=c.id AND aside.bot_id=c.bot_id
          AND aside.direction='incoming' AND aside.control_kind=''
          AND aside.id>h.id AND aside.id<cur.id AND aside.created_at BETWEEN h.created_at AND cur.created_at
          AND (aside.sender_id NOT IN (cur.sender_id,c.bot_id) OR (aside.sender_id=cur.sender_id AND EXISTS (
            SELECT 1 FROM jsonb_array_elements(aside.segments) seg
            WHERE seg->>'type'='at' AND seg#>>'{data,qq}'<>c.bot_id::text
              OR seg->>'type'='reply' AND EXISTS (
                SELECT 1 FROM messages peer WHERE peer.conversation_id=c.id AND peer.bot_id=c.bot_id
                  AND peer.sender_id NOT IN (cur.sender_id,c.bot_id) AND peer.control_kind='' AND peer.direction='incoming'
                  AND peer.id<aside.id AND peer.platform_message_id::text=seg#>>'{data,id}'
                  AND NOT EXISTS (SELECT 1 FROM messages dup WHERE dup.conversation_id=c.id AND dup.bot_id=c.bot_id
                    AND dup.platform_message_id=peer.platform_message_id AND dup.id<>peer.id)
                  AND NOT EXISTS (SELECT 1 FROM message_jobs job WHERE job.incoming_message_id=peer.id AND job.source_recalled)
              )
          )))
        ) ELSE 0 END AS interruption_count,
        (EXISTS (
         SELECT 1 FROM jsonb_array_elements(t.transitions) event
         WHERE event->>'Reason' IN ('conversation_departed','task_paused')
          AND (event->>'MessageRowID')::bigint<cur.id
          AND (event->>'At')::timestamptz<=COALESCE($6::timestamptz,statement_timestamp())
        ) OR EXISTS (
         SELECT 1 FROM messages next_source JOIN intent_interaction_turns next_turn ON next_turn.source_message_id=next_source.id
         JOIN intent_interaction_turns parent ON parent.interaction_id=t.interaction_id
           AND next_turn.transitions->0->>'ConversationPreviousSource'=parent.source_message_id::text
         WHERE next_source.conversation_id=c.id AND next_source.bot_id=c.bot_id AND next_source.sender_id=cur.sender_id
           AND next_source.id<cur.id AND next_turn.reply_message_id<cur.id AND next_turn.replied_at<=cur.created_at
           AND next_turn.policy_instance=t.policy_instance AND next_turn.policy_version=t.policy_version
           AND (NOT $9 OR 2=(
             SELECT count(*) FROM messages m WHERE m.id IN (next_source.id,next_turn.reply_message_id)
               AND m.bot_id=c.bot_id AND m.conversation_id=c.id AND m.control_kind=''
               AND m.platform_message_id<>0 AND m.created_at<=cur.created_at
               AND ($10::timestamptz IS NULL OR m.created_at>=$10)
               AND ` + previewUnrecalledSQL + `
           ))
        )) AS conversation_superseded,
        (($6::timestamptz IS NULL OR $9) AND EXISTS (
          SELECT 1 FROM jsonb_array_elements(cur.segments) seg
          WHERE seg->>'type'='reply' AND seg#>>'{data,id}'=h.platform_message_id::text
        )) AS quoted,
        receipt.reply_message_id AS segment_id,receipt.replied_at AS segment_at,
        CASE WHEN NOT $9 AND i.current_source_message_id=t.source_message_id AND i.last_activity_at<=COALESCE($6::timestamptz,cur.created_at)
             THEN GREATEST(receipt.replied_at,i.last_activity_at) ELSE receipt.replied_at END AS activity_at,
        past.reason, past.close_at,
        CASE WHEN $6::timestamptz IS NOT NULL OR (t.state='consumed' AND i.current_source_message_id>=cur.id)
             THEN COALESCE(past.state,'open') ELSE t.state END AS visible_state
 FROM messages cur JOIN conversations c ON c.id=cur.conversation_id AND c.bot_id=cur.bot_id
 ` + interactionPolicySQL + `
 JOIN messages src ON src.conversation_id=c.id AND src.bot_id=c.bot_id AND src.sender_id=cur.sender_id
   AND src.direction='incoming' AND src.control_kind='' AND src.platform_message_id<>0 AND src.id<cur.id
 JOIN intent_interaction_turns t ON t.source_message_id=src.id
   AND t.policy_instance=p.send_permit_instance AND t.policy_version=p.version
 LEFT JOIN intent_interactions i ON i.id=t.interaction_id
 LEFT JOIN LATERAL (SELECT e->>'State' AS state,e->>'Reason' AS reason,(e->>'At')::timestamptz AS close_at
   FROM jsonb_array_elements(t.transitions) e
   WHERE ($6::timestamptz IS NULL AND e->>'State'=t.state AND
      ((e->>'MessageRowID')::bigint<cur.id)
     OR (e->>'At')::timestamptz<=COALESCE($6::timestamptz,cur.created_at))
   ORDER BY (e->>'At')::timestamptz DESC LIMIT 1) past ON true
 JOIN (` + contracts.InteractionReceiptSQL + `) receipt ON receipt.source_message_id=t.source_message_id
 JOIN messages h ON h.id=receipt.reply_message_id AND h.conversation_id=c.id AND h.bot_id=c.bot_id AND h.sender_id=c.bot_id
   AND h.direction='outgoing' AND h.sent_status='sent' AND h.control_kind='' AND h.id<cur.id AND h.created_at<=cur.created_at
   AND h.created_at=receipt.replied_at AND h.platform_message_id<>0
 JOIN agent_outbound_messages o ON o.id=h.outbound_id AND o.status='sent' AND o.platform_message_id=h.platform_message_id
   AND o.conversation_id=c.id AND o.bot_id=c.bot_id AND o.target_kind=c.kind AND o.target_id=c.target_id
 JOIN message_jobs source_job ON source_job.id=o.job_id AND source_job.source_kind='incoming' AND source_job.incoming_message_id=src.id
   AND (NOT source_job.source_recalled OR $6::timestamptz IS NOT NULL AND c.kind='group')
 LEFT JOIN LATERAL (
   SELECT snapshot.semantic#>'{group_participation,memory_subjects}' AS subjects
   FROM jsonb_array_elements(t.transitions) event
   JOIN intent_decisions decision ON to_jsonb(decision.id)=event->'DecisionID'
    AND decision.job_id=source_job.id AND decision.decision='reply'
   JOIN intent_decision_snapshots snapshot ON snapshot.decision_id=decision.id
    AND snapshot.semantic @> '{"group_participation":{"subject_resolution":"resolved"}}'::jsonb
    AND snapshot.semantic#>'{group_participation,dialogue_version}' IN ('5'::jsonb,'` + strconv.Itoa(domain.DialogueVersion) + `'::jsonb)
   WHERE event->>'Reason'='confirmed_delivery' AND event->>'OutboundID'=o.id::text
   LIMIT 1
 ) accepted_subjects ON true
 LEFT JOIN LATERAL (
   SELECT CASE
    WHEN source_job.reply_input_state#>>'{needs,subject_resolution}'='resolved' THEN source_job.reply_input_state#>'{needs,memory_subjects}'
    WHEN source_job.reply_input_state#>>'{needs,subject_resolution}'='ambiguous' THEN NULL
    ELSE accepted_subjects.subjects END AS subjects
 ) proposed_subjects ON true
 LEFT JOIN LATERAL (
   SELECT proposed_subjects.subjects
   WHERE jsonb_typeof(proposed_subjects.subjects)='array'
     AND NOT EXISTS (
      SELECT 1 FROM jsonb_to_recordset(CASE WHEN jsonb_typeof(proposed_subjects.subjects)='array'
        THEN proposed_subjects.subjects ELSE '[]'::jsonb END) proof("UserID" bigint,"EvidenceRowID" bigint,"EvidenceMessageID" bigint,
          "EvidenceTriggerRowID" bigint,"EvidenceTriggerMessageID" bigint,"OriginalEvidenceKind" text)
      WHERE NOT EXISTS (
       SELECT 1 FROM messages asking JOIN messages evidence ON evidence.id=proof."EvidenceRowID"
       WHERE asking.id=proof."EvidenceTriggerRowID"
        AND asking.platform_message_id=proof."EvidenceTriggerMessageID" AND evidence.platform_message_id=proof."EvidenceMessageID"
        AND asking.id<h.id AND asking.sender_id=src.sender_id
        AND asking.bot_id=c.bot_id AND evidence.bot_id=c.bot_id AND asking.conversation_id=c.id AND evidence.conversation_id=c.id
        AND asking.direction='incoming' AND asking.control_kind='' AND evidence.direction='incoming' AND evidence.control_kind=''
        AND p.updated_at<=LEAST(asking.created_at,evidence.created_at)
        AND (proof."OriginalEvidenceKind"='self' AND evidence.id=asking.id AND proof."UserID"=src.sender_id
         OR proof."OriginalEvidenceKind"='mention' AND evidence.id=asking.id AND EXISTS (
           SELECT 1 FROM jsonb_array_elements(asking.segments) seg
            WHERE seg->>'type'='at' AND seg#>>'{data,qq}'=proof."UserID"::text)
         OR proof."OriginalEvidenceKind"='quote' AND evidence.id<asking.id AND evidence.created_at<=asking.created_at AND evidence.sender_id=proof."UserID" AND EXISTS (
           SELECT 1 FROM jsonb_array_elements(asking.segments) seg
            WHERE seg->>'type'='reply' AND seg#>>'{data,id}'=evidence.platform_message_id::text))
        AND NOT EXISTS (SELECT 1 FROM message_jobs recalled WHERE recalled.incoming_message_id IN (asking.id,evidence.id) AND recalled.source_recalled)
        AND NOT EXISTS (SELECT 1 FROM messages ambiguous WHERE ambiguous.conversation_id=c.id AND ambiguous.bot_id=c.bot_id
         AND ambiguous.platform_message_id IN (asking.platform_message_id,evidence.platform_message_id) AND ambiguous.id NOT IN (asking.id,evidence.id))
        AND (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM group_source_recalls recalled
          WHERE recalled.bot_id=c.bot_id AND recalled.group_id=c.target_id
          AND ((recalled.platform_message_id=asking.platform_message_id AND recalled.sender_id=asking.sender_id)
            OR (recalled.platform_message_id=evidence.platform_message_id AND recalled.sender_id=evidence.sender_id))))
        AND (c.kind<>'private' OR NOT EXISTS(SELECT 1 FROM private_source_recalls recalled
          WHERE recalled.bot_id=c.bot_id AND recalled.peer_id=c.target_id
          AND recalled.platform_message_id IN (asking.platform_message_id,evidence.platform_message_id)))
      )
     )
 ) validated_subjects ON true
 LEFT JOIN group_topic_inputs x ON x.route_id=src.id AND x.conversation_id=c.id
 WHERE cur.id=$5 AND cur.conversation_id=$1 AND c.bot_id=$2 AND c.target_id=$3 AND c.kind=$8
   AND (c.kind='group' OR c.target_id=cur.sender_id)
   AND cur.sender_id=$4 AND cur.sender_id<>c.bot_id AND cur.direction='incoming' AND cur.control_kind=''
   AND cur.created_at<=COALESCE($6::timestamptz,statement_timestamp())
   AND LEAST(COALESCE(i.last_activity_at,h.created_at),cur.created_at)>cur.created_at-interval '30 minutes'
   AND (c.kind<>'private' OR NOT EXISTS(SELECT 1 FROM private_source_recalls recall
     WHERE recall.bot_id=c.bot_id AND recall.peer_id=c.target_id
       AND recall.platform_message_id IN(src.platform_message_id,h.platform_message_id)))
   AND (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM group_source_recalls recall
     WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id
       AND recall.platform_message_id=h.platform_message_id AND recall.sender_id=h.sender_id))
   AND (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM group_source_recalls recall WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id
     AND recall.platform_message_id=src.platform_message_id AND recall.sender_id=src.sender_id
     AND ($9 OR $6::timestamptz IS NULL OR recall.received_at<=$6)))
   AND (NOT $9 OR (
    NOT source_job.source_recalled AND src.created_at<=cur.created_at
    AND ($10::timestamptz IS NULL OR LEAST(src.created_at,h.created_at)>=$10)
   ))
   AND ($6::timestamptz IS NOT NULL OR (p.reply_mode='intent_based' AND (i.state IS NULL OR i.state IN ('open','expired') OR ($7 AND i.state='closed'))
     AND (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM messages current_source JOIN group_source_recalls recall ON recall.bot_id=c.bot_id
       AND recall.group_id=c.target_id AND recall.platform_message_id=current_source.platform_message_id AND recall.sender_id=current_source.sender_id
       WHERE current_source.id=COALESCE(i.current_source_message_id,t.source_message_id)))))
   AND NOT EXISTS (SELECT 1 FROM messages ambiguous WHERE ambiguous.conversation_id=c.id AND ambiguous.bot_id=c.bot_id
     AND ambiguous.platform_message_id IN (src.platform_message_id,h.platform_message_id) AND ambiguous.id NOT IN (src.id,h.id))
), recent AS (
 SELECT *, dense_rank() OVER (PARTITION BY interaction_id ORDER BY source_message_id DESC) AS n,
        row_number() OVER (PARTITION BY interaction_id ORDER BY source_message_id DESC,segment_at DESC,segment_id DESC) AS receipt_rank
 FROM eligible
), candidates AS (
 SELECT interaction_id,activity_at AS last_at,arrived_at,kind,visible_state AS state,
   EXISTS(SELECT 1 FROM recent q WHERE q.interaction_id=recent.interaction_id AND q.quoted) AS quoted,
   activity_at+interval '5 minutes' AS conversation_deadline,
   activity_at+CASE WHEN kind IN ('invitation','social') THEN interval '5 minutes' ELSE interval '30 minutes' END AS expires_at,
   conversation_superseded,
   CASE WHEN reason='task_cancelled' THEN 'cancelled' WHEN reason='task_transferred' THEN 'transferred'
        WHEN reason='task_completed' THEN 'delivered'
        WHEN visible_state IN ('claimed','frozen') THEN 'generating'
        WHEN kind IN ('clarification','confirmation','material') THEN 'awaiting_input' ELSE 'delivered' END AS task_state
 FROM recent WHERE receipt_rank=1
 AND (visible_state IN ('open','collecting','expired','claimed','frozen')
   OR (($7 OR $9) AND visible_state='closed' AND reason IN ('task_cancelled','task_transferred','task_completed')
      AND close_at>arrived_at-interval '5 minutes'))
), by_activity AS (
 SELECT *,
  row_number() OVER (PARTITION BY CASE WHEN kind IN ('invitation','social') THEN kind ELSE 'task' END,state='closed' ORDER BY last_at DESC,interaction_id) AS activity_rank
 FROM candidates WHERE expires_at>COALESCE($6::timestamptz,arrived_at)
   AND (($7 OR $9) OR state IN ('open','collecting','expired') AND conversation_deadline>COALESCE($6::timestamptz,arrived_at))
), classified AS (
 SELECT *,state='closed' AS expired,
   kind NOT IN ('invitation','social') AND (activity_rank>1 OR conversation_superseded OR conversation_deadline<=arrived_at) AND state<>'closed' AS paused
 FROM by_activity
), ranked AS (
 SELECT *,row_number() OVER (
   PARTITION BY CASE WHEN kind IN ('invitation','social') THEN kind ELSE 'task' END,expired,paused
   ORDER BY quoted DESC,last_at DESC,interaction_id
 ) AS candidate_rank FROM classified
), visible AS (
 SELECT * FROM ranked WHERE candidate_rank<=CASE WHEN paused THEN 2 ELSE 1 END
)
SELECT r.interaction_id,r.opened_at,a.last_at,CASE WHEN $7 OR $9 THEN a.expires_at ELSE a.conversation_deadline END,r.source_message_id,r.segment_id,r.root_message_id,r.supplement_ids,r.outbound_id,r.topic_id,r.source_at,r.segment_at,
       a.state,CASE WHEN $9 THEN max(r.source_message_id) OVER (PARTITION BY r.interaction_id)
            ELSE COALESCE(r.current_source_message_id,0) END,
       COALESCE(r.version,0),a.expired,a.conversation_superseded OR a.paused,a.conversation_deadline,
       r.interruption_count,r.focus,r.body,r.kind,CASE WHEN r.withheld_shared_reply THEN '[]'::jsonb ELSE r.expected_slots END,
       a.paused,a.task_state,r.memory_subjects,r.withheld_shared_reply,r.invalid_subject_evidence
FROM visible a JOIN recent r USING (interaction_id) WHERE r.n<=4 OR r.quoted OR r.source_message_id=r.root_message_id
ORDER BY a.expired,a.paused,a.quoted DESC,a.last_at DESC,r.interaction_id,r.segment_at,r.segment_id`

// Omit replies tied to invalid evidence while keeping the receipt for turn matching.
// 证据失效时只保留用于回合匹配的回执，正常送达的回复保留正文和引用。
func omitInvalidSubjectReplies(history []domain.Message, turns []contracts.InteractionSnapshot) {
	for _, interaction := range turns {
		for _, turn := range interaction.CompletedTurns {
			if !turn.InvalidSubjectEvidence {
				continue
			}
			for i := range history {
				if history[i].RowID == turn.ReplyMessageRowID {
					history[i].Text, history[i].Segments = "", nil
				}
			}
		}
	}
}
