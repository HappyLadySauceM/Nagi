package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

type projectedTurn struct {
	source, root, reply, version, job, decision int64
	id, policy, kind                            string
	slots                                       []byte
	opened, replied                             time.Time
	previous                                    sql.NullInt64
	conversationPrevious                        sql.NullInt64
	conversationDeadline                        sql.NullTime
	extra                                       bool
}

func writeProjectedTurn(ctx context.Context, tx liveWriter, conversationID, outboundID string, turn projectedTurn) (bool, error) {
	if turn.extra {
		result, err := tx.ExecContext(ctx, `INSERT INTO intent_interaction_receipts(source_message_id,reply_message_id,replied_at)
 VALUES($1,$2,$3) ON CONFLICT(reply_message_id) DO NOTHING`, turn.source, turn.reply, turn.replied)
		if err != nil {
			return false, err
		}
		if n, err := result.RowsAffected(); err != nil || n == 0 {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE intent_interaction_turns SET
 kind=CASE WHEN kind='general' OR (kind='social' AND $3::varchar<>'general') THEN $3::varchar ELSE kind END,
 expected_slots=CASE WHEN kind IN ('general','social') THEN $4::jsonb ELSE expected_slots END,
 expires_at=GREATEST(expires_at,$2::timestamptz+interval '5 minutes'),
 transitions=transitions || jsonb_build_array(jsonb_build_object('Previous',state,'State',state,'Reason','confirmed_delivery',
 'JobID',$5::bigint,'OutboundID',$6::uuid,'DecisionID',$7::bigint,'At',$2::timestamptz))
 WHERE source_message_id=$1`, turn.source, turn.replied, turn.kind, turn.slots, turn.job, outboundID, turn.decision); err != nil {
			return false, err
		}
	} else {
		if turn.previous.Valid {
			result, err := tx.ExecContext(ctx, `UPDATE intent_interaction_turns SET state='consumed',transitions=transitions ||
 jsonb_build_array(jsonb_build_object('Previous',state,'State','consumed','Reason','confirmed_delivery','JobID',$2::bigint,'OutboundID',$3::uuid,'DecisionID',$5::bigint,'At',$4::timestamptz))
 WHERE source_message_id=$1 AND (state IN ('open','collecting') OR (state IN ('claimed','frozen') AND claim_job_id=$2))`,
				turn.previous.Int64, turn.job, outboundID, turn.replied, turn.decision)
			if err != nil {
				return false, err
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return false, err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO intent_interaction_turns(source_message_id,root_message_id,reply_message_id,interaction_id,policy_instance,policy_version,
 opened_at,replied_at,kind,expected_slots,expires_at,transitions)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9::varchar,$10,$8::timestamptz+interval '5 minutes',
 jsonb_build_array(jsonb_strip_nulls(jsonb_build_object('State','open','Reason','confirmed_delivery','JobID',$11::bigint,
 'OutboundID',$12::uuid,'DecisionID',$13::bigint,'At',$8::timestamptz,'ConversationPreviousSource',$14::bigint,'ConversationDeadline',$15::timestamptz))))`,
			turn.source, turn.root, turn.reply, turn.id, turn.policy, turn.version, turn.opened, turn.replied, turn.kind, turn.slots,
			turn.job, outboundID, turn.decision, turn.conversationPrevious, turn.conversationDeadline); err != nil {
			return false, err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO intent_interactions(id,conversation_id,owner_sender_id,current_source_message_id,state,last_activity_at,hard_deadline)
 SELECT $1,$2,sender_id,id,'open',$4,$4::timestamptz+interval '30 minutes' FROM messages WHERE id=$3
 ON CONFLICT(id) DO UPDATE SET current_source_message_id=EXCLUDED.current_source_message_id,
 last_activity_at=GREATEST(intent_interactions.last_activity_at,EXCLUDED.last_activity_at),
 hard_deadline=GREATEST(intent_interactions.last_activity_at,EXCLUDED.last_activity_at)+interval '30 minutes',version=intent_interactions.version+1
 WHERE intent_interactions.state='open' AND intent_interactions.current_source_message_id<=EXCLUDED.current_source_message_id`,
		turn.id, conversationID, turn.source, turn.replied)
	return err == nil, err
}

var claimDialogueTurnSQL = `WITH claimed AS (
 UPDATE intent_interaction_turns t SET state='claimed',claim_job_id=j.id,claim_anchor=o.id,transitions=t.transitions ||
 jsonb_build_array(jsonb_build_object('Previous',t.state,'State','claimed','Reason','focus_followup','JobID',j.id,
  'MessageRowID',cur.id,'OutboundID',o.id,'DecisionID',d.id,'At',clock_timestamp()))
 FROM message_jobs j JOIN messages cur ON cur.id=j.incoming_message_id AND j.source_kind='incoming' AND NOT j.source_recalled
 JOIN conversations c ON c.id=cur.conversation_id AND c.bot_id=cur.bot_id
  AND (c.kind='group' OR (c.kind='private' AND c.target_id=cur.sender_id))
 ` + interactionPolicySQL + `
 JOIN intent_decision_runs run ON run.id=$3 AND run.job_id=j.id AND run.bot_id=c.bot_id AND run.conversation_id=c.id
 JOIN intent_decisions d ON d.id=run.decision_id
 JOIN intent_decision_snapshots s ON s.decision_id=d.id
 JOIN intent_interactions i ON i.conversation_id=c.id AND i.owner_sender_id=cur.sender_id AND i.state IN ('open','expired')
 JOIN messages src ON src.id=i.current_source_message_id AND src.bot_id=c.bot_id AND src.conversation_id=c.id
  AND src.direction='incoming' AND src.control_kind='' AND src.sender_id=cur.sender_id
 JOIN (` + contracts.InteractionReceiptSQL + `) receipt ON receipt.source_message_id=src.id
 JOIN messages h ON h.id=receipt.reply_message_id AND h.bot_id=c.bot_id AND h.conversation_id=c.id AND h.sender_id=c.bot_id
  AND h.direction='outgoing' AND h.sent_status='sent' AND h.control_kind='' AND h.created_at=receipt.replied_at
 JOIN agent_outbound_messages o ON o.id=h.outbound_id AND o.bot_id=c.bot_id AND o.conversation_id=c.id
  AND o.target_kind=c.kind AND o.target_id=c.target_id AND o.status='sent' AND o.platform_message_id=h.platform_message_id
 JOIN message_jobs orig ON orig.id=o.job_id AND orig.incoming_message_id=src.id AND orig.source_kind='incoming' AND NOT orig.source_recalled
 WHERE j.id=$1 AND $2::jsonb @> jsonb_build_object('InteractionID',i.id,'Version',i.version,'SourceRowID',src.id,'ReplyRowID',h.id)
  AND s.semantic->'group_participation' @> jsonb_build_object('bound_source_message_id',src.platform_message_id,'bound_reply_message_id',h.platform_message_id)
  AND src.platform_message_id<>0 AND h.platform_message_id<>0 AND p.reply_mode='intent_based'
  AND cur.direction='incoming' AND cur.control_kind='' AND cur.sender_id<>c.bot_id
  AND src.id<h.id AND h.id<cur.id AND src.created_at<=h.created_at AND h.created_at<=cur.created_at
  AND t.source_message_id=src.id AND t.interaction_id=i.id AND t.kind<>'social'
  AND CASE WHEN split_part(s.semantic#>>'{group_participation,action}','@',1)='social_return'
           THEN t.kind='invitation' ELSE t.kind<>'invitation' END
  AND (t.kind<>'invitation' OR statement_timestamp()<i.last_activity_at+interval '5 minutes')
  AND t.policy_instance=p.send_permit_instance AND t.policy_version=p.version
  AND (
    (i.state='open' AND t.state IN ('open','collecting') AND cur.created_at<i.last_activity_at+interval '5 minutes')
    OR (t.state IN ('open','collecting','expired') AND t.kind NOT IN ('invitation','social')
      AND s.semantic#>'{group_participation,dialogue_version}'='` + strconv.Itoa(domain.DialogueVersion) + `'::jsonb
      AND split_part(s.semantic#>>'{group_participation,action}','@',1) IN ('answer','revise','follow_up')
      AND cur.created_at<i.last_activity_at+interval '30 minutes'
      AND statement_timestamp()<i.last_activity_at+interval '30 minutes')
  )
  AND (c.kind<>'group' OR NOT EXISTS (SELECT 1 FROM group_source_recalls recall
    WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id AND recall.sender_id=src.sender_id
      AND recall.platform_message_id=src.platform_message_id))
  AND (c.kind<>'group' OR NOT EXISTS (SELECT 1 FROM group_source_recalls recall
    WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id AND recall.sender_id=h.sender_id
      AND recall.platform_message_id=h.platform_message_id))
  AND (c.kind<>'private' OR NOT EXISTS (SELECT 1 FROM private_source_recalls recall
    WHERE recall.bot_id=c.bot_id AND recall.peer_id=c.target_id
      AND recall.platform_message_id IN (src.platform_message_id,h.platform_message_id)))
  AND NOT EXISTS (SELECT 1 FROM messages dup WHERE dup.conversation_id=c.id AND dup.bot_id=c.bot_id
    AND dup.platform_message_id IN (src.platform_message_id,h.platform_message_id) AND dup.id NOT IN (src.id,h.id))
 RETURNING t.interaction_id,t.source_message_id
), versioned AS (
 UPDATE intent_interactions i SET version=i.version+1,state='open' FROM claimed
 WHERE i.id=claimed.interaction_id AND i.current_source_message_id=claimed.source_message_id
 RETURNING i.id
)
SELECT EXISTS(SELECT 1 FROM versioned)`

// changeInteractionTurn records a transition only when the target and all its authority still match.
// changeInteractionTurn 仅在目标及其全部授权仍匹配时记录状态变化。
func changeInteractionTurn(ctx context.Context, tx liveWriter, job int64, anchor, state, reason string, allowUnbound bool) (bool, error) {
	var allowed bool
	err := scanLive(ctx, tx, `WITH candidate AS MATERIALIZED (
 SELECT DISTINCT ON (t.interaction_id) COALESCE(i.current_source_message_id,t.source_message_id) AS source,prior.id AS outbound_id,i.last_activity_at,
   i.state='expired' AND a.created_at>cur.created_at-interval '30 minutes' AS is_recent_expired,
   (i.id IS NULL OR i.state='open') AND NOT EXISTS(
   SELECT 1 FROM messages current_source JOIN group_source_recalls recall ON recall.bot_id=c.bot_id AND recall.group_id=c.target_id
    AND recall.platform_message_id=current_source.platform_message_id AND recall.sender_id=current_source.sender_id
   WHERE current_source.id=COALESCE(i.current_source_message_id,t.source_message_id)) AS is_open
 FROM message_jobs j JOIN messages cur ON cur.id=j.incoming_message_id
 JOIN conversations c ON c.id=cur.conversation_id AND c.bot_id=cur.bot_id AND c.kind='group'
 `+interactionPolicySQL+`
 JOIN messages a ON a.conversation_id=c.id AND a.bot_id=c.bot_id AND a.sender_id=c.bot_id AND a.direction='outgoing'
  AND a.sent_status='sent' AND a.control_kind='' AND a.id<cur.id AND a.created_at<=cur.created_at
 JOIN agent_outbound_messages prior ON prior.id=a.outbound_id AND prior.status='sent' AND prior.platform_message_id=a.platform_message_id
 JOIN (`+contracts.InteractionReceiptSQL+`) receipt ON receipt.reply_message_id=a.id
 JOIN intent_interaction_turns t ON t.source_message_id=receipt.source_message_id AND t.policy_instance=p.send_permit_instance AND t.policy_version=p.version
 JOIN messages owner ON owner.id=t.source_message_id AND owner.sender_id=cur.sender_id AND owner.conversation_id=c.id AND owner.bot_id=c.bot_id
 LEFT JOIN intent_interactions i ON i.id=t.interaction_id
 WHERE j.id=$1 AND p.reply_mode='intent_based' AND cur.control_kind='' AND a.platform_message_id::text=$2 AND a.platform_message_id<>0
   AND NOT EXISTS (SELECT 1 FROM message_jobs source_job WHERE source_job.id=prior.job_id AND source_job.source_recalled)
   AND NOT EXISTS (SELECT 1 FROM messages ambiguous WHERE ambiguous.conversation_id=c.id AND ambiguous.bot_id=c.bot_id
     AND ambiguous.platform_message_id=a.platform_message_id AND ambiguous.id<>a.id)
 ORDER BY t.interaction_id,t.source_message_id DESC
), changed AS (
UPDATE intent_interaction_turns t SET
 state=$3::text, claim_job_id=CASE WHEN $3::text='claimed' THEN $1 ELSE NULL END,
 claim_anchor=CASE WHEN $3::text='claimed' THEN candidate.outbound_id ELSE NULL END,
 transitions=t.transitions || jsonb_build_array(jsonb_build_object('Previous',t.state,'State',$3::text,'Reason',$4::text,
  'JobID',$1::bigint,'MessageRowID',cur.id,'OutboundID',candidate.outbound_id,
  'DecisionID',(SELECT max(id) FROM intent_decisions WHERE job_id=$1),'At',clock_timestamp()))
FROM candidate, message_jobs j JOIN messages cur ON cur.id=j.incoming_message_id
WHERE t.source_message_id=candidate.source AND candidate.is_open AND j.id=$1 AND t.source_message_id<cur.id
 AND $3<>'historical' AND t.state IN ('open','collecting')
 AND COALESCE(candidate.last_activity_at,t.replied_at)+interval '5 minutes'>cur.created_at
 AND NOT EXISTS(SELECT 1 FROM jsonb_array_elements(t.transitions) e WHERE e->>'State'=$3::text AND e->>'JobID'=$1::text)
 RETURNING t.interaction_id,t.source_message_id
), activity AS (
 UPDATE intent_interactions i SET version=version+1
 FROM changed c WHERE i.id=c.interaction_id AND i.current_source_message_id=c.source_message_id
)
SELECT EXISTS(SELECT 1 FROM changed)
 OR ($3='historical' AND EXISTS(SELECT 1 FROM candidate WHERE is_recent_expired))
 OR ($3<>'historical' AND $5 AND NOT EXISTS(SELECT 1 FROM candidate) AND NOT EXISTS(
 SELECT 1 FROM message_jobs j JOIN messages cur ON cur.id=j.incoming_message_id
 JOIN messages anchor ON anchor.conversation_id=cur.conversation_id AND anchor.bot_id=cur.bot_id
  AND anchor.direction='outgoing' AND anchor.sent_status='sent' AND anchor.platform_message_id::text=$2
 JOIN agent_outbound_messages o ON o.id=anchor.outbound_id AND o.status='sent' AND o.platform_message_id=anchor.platform_message_id
 JOIN message_jobs source_job ON source_job.id=o.job_id AND source_job.source_recalled
 JOIN messages source ON source.id=source_job.incoming_message_id AND source.conversation_id=cur.conversation_id
  AND source.bot_id=cur.bot_id AND source.sender_id=cur.sender_id
 WHERE j.id=$1))`,
		[]any{job, anchor, state, reason, allowUnbound}, &allowed)
	return allowed, err
}

func recordInteractionDecision(ctx context.Context, tx liveWriter, conversationID string, job int64, d domain.FinalDecision) error {
	if d.Snapshot == nil || (d.Snapshot.Input.Task.Kind != "group" && d.Snapshot.Input.Task.Kind != "private") {
		return nil
	}
	if d.Snapshot.Input.Task.Kind == "group" && (d.ReasonCode == domain.ReasonFocusClosed || d.ReasonCode == domain.ReasonStopRequested && !d.Snapshot.Input.GroupParticipation) {
		if _, err := tx.ExecContext(ctx, contracts.LockInteractionSQL, conversationID); err != nil {
			return err
		}
		var anchor string
		if d.ReasonCode == domain.ReasonFocusClosed {
			if d.Snapshot.Input.Focus == nil || d.Snapshot.Input.Focus.OutboundID == "" {
				return nil
			}
			anchor = d.Snapshot.Input.Focus.OutboundID
		}
		_, err := tx.ExecContext(ctx, closeInteractionSQL, job, d.ReasonCode, anchor)
		return err
	}
	p := d.Snapshot.Classification.GroupParticipation
	if !d.Snapshot.Input.GroupParticipation || !d.Snapshot.Input.IntentAsked || p == nil || p.Status != "complete" {
		return nil
	}
	if p.SemanticControl == domain.ControlStopTask && (d.ReasonCode != domain.ReasonStopRequested || d.Decision != domain.DecisionSilent || p.PreviousTaskEffect.Effect != "cancel") {
		return nil
	}
	target, reason := p.TaskEffectTarget, ""
	switch p.PreviousTaskEffect.Effect {
	case "pause":
		reason = "task_paused"
	case "complete":
		reason = "task_completed"
	case "cancel":
		reason = "task_cancelled"
	case "transfer":
		reason = "task_transferred"
	}
	if target != nil && p.Binding != nil && target.InteractionID == p.Binding.InteractionID {
		return nil
	}
	preserve := reason == "task_paused"
	if reason == "" || target == nil {
		switch {
		case d.ReasonCode == domain.ReasonTurnClosed && d.Decision == domain.DecisionSilent:
			target, reason, preserve = p.Closure, "task_completed", false
		case d.Decision == domain.DecisionSilent && (d.ReasonCode == domain.ReasonFocusOther || d.ReasonCode == domain.ReasonPrivateClosing):
			target, reason, preserve = p.ConversationExit, "conversation_departed", true
		default:
			return nil
		}
	}
	if target == nil {
		return nil
	}
	if _, err := tx.ExecContext(ctx, contracts.LockInteractionSQL, conversationID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, closeSelectedTurnSQL, job, reason, target.InteractionID, target.Version,
		target.SourceRowID, target.ReplyRowID, preserve)
	return err
}

const closeSelectedTurnSQL = `WITH closed AS (
 UPDATE intent_interaction_turns t SET
 state=CASE WHEN $7 THEN t.state ELSE 'closed' END,
 claim_job_id=CASE WHEN $7 THEN t.claim_job_id END,
 claim_anchor=CASE WHEN $7 THEN t.claim_anchor END,
 transitions=t.transitions ||
 jsonb_build_array(jsonb_build_object('Previous',t.state,'State',CASE WHEN $7 THEN t.state ELSE 'closed' END,'Reason',$2::text,'JobID',$1::bigint,
 'MessageRowID',cur.id,'OutboundID',h.outbound_id,'DecisionID',(SELECT max(id) FROM intent_decisions WHERE job_id=$1),
 'At',clock_timestamp()))
 FROM message_jobs j
 JOIN messages cur ON cur.id=j.incoming_message_id AND j.source_kind='incoming' AND NOT j.source_recalled
 JOIN conversations c ON c.id=cur.conversation_id AND c.bot_id=cur.bot_id
  AND (c.kind='group' OR (c.kind='private' AND c.target_id=cur.sender_id))
 ` + interactionPolicySQL + `
 JOIN intent_interactions i ON i.id=$3 AND i.version=$4 AND i.current_source_message_id=$5 AND i.state IN ('open','expired')
   AND i.conversation_id=c.id AND i.owner_sender_id=cur.sender_id AND i.last_activity_at+interval '30 minutes'>statement_timestamp()
 JOIN messages src ON src.id=$5 AND src.conversation_id=c.id AND src.bot_id=c.bot_id AND src.sender_id=cur.sender_id
   AND src.direction='incoming' AND src.control_kind='' AND src.platform_message_id<>0
 JOIN (` + contracts.InteractionReceiptSQL + `) receipt ON receipt.source_message_id=src.id AND receipt.reply_message_id=$6
 JOIN messages h ON h.id=receipt.reply_message_id AND h.conversation_id=c.id AND h.bot_id=c.bot_id AND h.sender_id=c.bot_id
   AND h.direction='outgoing' AND h.control_kind='' AND h.sent_status='sent' AND h.platform_message_id<>0
   AND h.created_at=receipt.replied_at
 JOIN agent_outbound_messages o ON o.id=h.outbound_id AND o.conversation_id=c.id AND o.bot_id=c.bot_id
   AND o.target_kind=c.kind AND o.target_id=c.target_id AND o.status='sent' AND o.platform_message_id=h.platform_message_id
 JOIN message_jobs orig ON orig.id=o.job_id AND orig.incoming_message_id=src.id AND orig.source_kind='incoming' AND NOT orig.source_recalled
 WHERE j.id=$1 AND p.reply_mode='intent_based' AND cur.direction='incoming' AND cur.control_kind='' AND cur.sender_id<>c.bot_id
   AND src.id<h.id AND h.id<cur.id AND src.created_at<=h.created_at AND h.created_at<=cur.created_at
   AND t.source_message_id=src.id AND t.interaction_id=i.id AND (t.state IN ('open','collecting','expired') OR (NOT $7 AND t.state IN ('claimed','frozen')))
   AND t.policy_instance=p.send_permit_instance AND t.policy_version=p.version
   AND (t.kind NOT IN ('invitation','social') OR t.replied_at+interval '5 minutes'>cur.created_at)
   AND (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM group_source_recalls recall
      WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id AND recall.sender_id=src.sender_id
      AND recall.platform_message_id=src.platform_message_id))
   AND (c.kind<>'group' OR NOT EXISTS (SELECT 1 FROM group_source_recalls recall
    WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id AND recall.sender_id=h.sender_id
      AND recall.platform_message_id=h.platform_message_id))
  AND (c.kind<>'private' OR NOT EXISTS (SELECT 1 FROM private_source_recalls recall
    WHERE recall.bot_id=c.bot_id AND recall.peer_id=c.target_id
      AND recall.platform_message_id IN (src.platform_message_id,h.platform_message_id)))
  AND NOT EXISTS (SELECT 1 FROM messages dup WHERE dup.conversation_id=c.id AND dup.bot_id=c.bot_id
     AND dup.platform_message_id IN (src.platform_message_id,h.platform_message_id) AND dup.id NOT IN (src.id,h.id))
 RETURNING i.id
)
UPDATE intent_interactions i SET state=CASE WHEN $7 THEN i.state ELSE 'closed' END,version=i.version+1 FROM closed c WHERE i.id=c.id`

const closeInteractionSQL = `WITH closed AS (
 UPDATE intent_interaction_turns t SET state='closed',transitions=t.transitions ||
 jsonb_build_array(jsonb_build_object('Previous',t.state,'State','closed','Reason',$2::text,'JobID',$1::bigint,
 'MessageRowID',m.id,'DecisionID',(SELECT max(id) FROM intent_decisions WHERE job_id=$1),'At',clock_timestamp()))
 FROM intent_interactions i, message_jobs j JOIN messages m ON m.id=j.incoming_message_id
 WHERE j.id=$1 AND i.conversation_id=m.conversation_id AND i.owner_sender_id=m.sender_id AND i.state='open'
 AND t.source_message_id=i.current_source_message_id AND t.state IN ('open','collecting','claimed','frozen')
 AND ($3='' OR EXISTS(SELECT 1 FROM (` + contracts.InteractionReceiptSQL + `) receipt
   JOIN messages reply ON reply.id=receipt.reply_message_id
   JOIN intent_interaction_turns anchored ON anchored.source_message_id=receipt.source_message_id
   WHERE reply.outbound_id::text=$3 AND anchored.source_message_id=t.source_message_id))
 RETURNING i.id
)
UPDATE intent_interactions i SET state='closed',version=version+1 FROM closed c WHERE i.id=c.id`

// RecoverInteractions catches up verified receipts before evaluating abandoned claims and expiry.
// RecoverInteractions 先补录可核验回执，再处理遗留认领和过期。
func (r *DecisionsRepo) RecoverInteractions(ctx context.Context) error {
	if err := r.recoverInteractionReceipts(ctx, "", 0); err != nil {
		return err
	}
	return r.recoverInteractionState(ctx, "", 0)
}

func (r *DecisionsRepo) recoverInteractionState(ctx context.Context, conversationID string, owner int64) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT c.id FROM conversations c
 WHERE ($1='' OR c.id=NULLIF($1,'')::uuid) AND EXISTS(
  SELECT 1 FROM intent_interaction_turns t JOIN messages m ON m.id=t.source_message_id
  WHERE m.conversation_id=c.id AND ($1='' OR m.sender_id=$2)
   AND t.replied_at>clock_timestamp()-interval '30 minutes'
   AND NOT EXISTS(SELECT 1 FROM intent_interactions i WHERE i.id=t.interaction_id))
 ORDER BY c.id FOR KEY SHARE OF c`, conversationID, owner); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO intent_interactions(id,conversation_id,owner_sender_id,current_source_message_id,state,last_activity_at,hard_deadline)
 SELECT DISTINCT ON (t.interaction_id) t.interaction_id,m.conversation_id,m.sender_id,m.id,'open',t.replied_at,t.replied_at+interval '30 minutes'
 FROM intent_interaction_turns t JOIN messages m ON m.id=t.source_message_id
 JOIN messages reply ON reply.id=t.reply_message_id
 JOIN agent_outbound_messages o ON o.id=reply.outbound_id AND o.status='sent' AND o.platform_message_id=reply.platform_message_id
 JOIN message_jobs j ON j.id=o.job_id AND j.incoming_message_id=m.id AND j.source_kind='incoming' AND NOT j.source_recalled
  AND o.created_at >= (SELECT applied_at FROM schema_migrations WHERE version=20261214190000)
 WHERE t.replied_at>clock_timestamp()-interval '30 minutes'
  AND ($1='' OR (m.conversation_id=NULLIF($1,'')::uuid AND m.sender_id=$2))
  AND NOT EXISTS(SELECT 1 FROM intent_interactions i WHERE i.id=t.interaction_id)
  AND NOT EXISTS(SELECT 1 FROM intent_interaction_turns newer WHERE newer.interaction_id=t.interaction_id AND newer.source_message_id>t.source_message_id)
  AND NOT EXISTS(SELECT 1 FROM conversations c JOIN group_source_recalls recall ON recall.bot_id=c.bot_id AND recall.group_id=c.target_id
   WHERE c.id=m.conversation_id AND c.kind='group' AND recall.platform_message_id=m.platform_message_id AND recall.sender_id=m.sender_id)
 ORDER BY t.interaction_id,t.source_message_id DESC ON CONFLICT(id) DO NOTHING`, conversationID, owner); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	_, err = r.pool.Exec(ctx, recoverInteractionStateSQL, conversationID, owner, domain.GroupParticipationFreshness.Seconds())
	return err
}

func (r *DecisionsRepo) recoverInteractionReceipts(ctx context.Context, conversationID string, owner int64) error {
	rows, err := r.pool.Query(ctx, `SELECT o.id FROM agent_outbound_messages o
 JOIN message_jobs j ON j.id=o.job_id AND j.source_kind='incoming' AND NOT j.source_recalled
  AND o.created_at >= (SELECT applied_at FROM schema_migrations WHERE version=20261214190000)
 JOIN messages src ON src.id=j.incoming_message_id
 JOIN messages h ON h.outbound_id=o.id AND h.sent_status='sent'
 WHERE o.status='sent' AND o.target_kind IN ('group','private') AND o.platform_message_id<>0 AND o.updated_at>clock_timestamp()-interval '30 minutes'
 AND ($1='' OR (o.conversation_id=NULLIF($1,'')::uuid AND src.sender_id=$2))
 AND EXISTS(SELECT 1 FROM intent_decision_runs run JOIN intent_decisions d ON d.id=run.decision_id
   LEFT JOIN intent_decision_snapshots s ON s.decision_id=d.id
   WHERE run.job_id=j.id AND run.reply_started AND run.state='completed' AND d.decision='reply'
   AND (d.reason_code IN ('explicit_mention','focus_followup','scene_directed','direct_name_call')
     OR `+dialogueDecisionSQL+`
     OR EXISTS(SELECT 1 FROM intent_interaction_turns t WHERE t.source_message_id=src.id)))
 AND NOT EXISTS(SELECT 1 FROM (`+contracts.InteractionReceiptSQL+`) receipt WHERE receipt.reply_message_id=h.id)
 ORDER BY h.created_at,h.id`, conversationID, owner)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var pendingErr error
	for _, id := range ids {
		if _, err := r.ProjectConfirmedInteraction(ctx, id); err != nil {
			pendingErr = errors.Join(pendingErr, err)
		}
	}
	return pendingErr
}

const recoverInteractionStateSQL = `WITH next AS MATERIALIZED (
 SELECT t.id,t.source_message_id,t.claim_job_id,t.state AS previous,
 CASE WHEN p.send_permit_instance IS DISTINCT FROM t.policy_instance OR p.version IS DISTINCT FROM t.policy_version OR
            NOT (p.enabled AND p.store_messages AND p.allow_history_read AND p.reply_mode='intent_based') THEN 'closed'
      WHEN EXISTS(SELECT 1 FROM agent_outbound_messages o WHERE o.job_id=t.claim_job_id AND o.bot_id=c.bot_id AND o.target_kind=c.kind AND o.target_id=c.target_id AND o.status IN ('unknown','sending')) THEN 'frozen'
      WHEN expired.deadline AND NOT timely.pending AND t.state<>'frozen' THEN 'expired'
      WHEN t.state<>'frozen' AND t.claim_job_id IS NOT NULL
            AND NOT EXISTS(SELECT 1 FROM message_jobs j WHERE j.id=t.claim_job_id AND (
              j.status='processing' OR j.status='pending' AND (
                j.delivery_continuation OR j.last_error_code='decision_resume' AND NOT j.source_recalled
                AND (` + replyInputRecoverySafe + `)
              )
            )) AND
            NOT EXISTS(SELECT 1 FROM agent_outbound_messages o WHERE o.job_id=t.claim_job_id AND o.bot_id=c.bot_id AND o.target_kind=c.kind AND o.target_id=c.target_id AND o.status='sent') THEN
        CASE WHEN expired.deadline AND NOT timely.pending
             THEN 'expired' ELSE 'open' END
      ELSE t.state END AS state
 FROM intent_interaction_turns t JOIN intent_interactions i ON i.current_source_message_id=t.source_message_id AND i.state='open'
 JOIN conversations c ON c.id=i.conversation_id
 LEFT JOIN LATERAL (SELECT enabled,store_messages,allow_history_read,reply_mode,send_permit_instance,version
   FROM scope_policies WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id)
   ORDER BY scope_id DESC LIMIT 1) p ON true
 CROSS JOIN LATERAL (SELECT i.last_activity_at+
   CASE WHEN t.kind IN ('invitation','social') THEN interval '5 minutes' ELSE interval '30 minutes' END AS at) lifetime
 CROSS JOIN LATERAL (SELECT lifetime.at<=statement_timestamp() AS deadline) expired
 CROSS JOIN LATERAL (SELECT EXISTS (
   SELECT 1 FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id
   WHERE j.source_kind='incoming' AND NOT j.source_recalled AND j.status IN ('pending','processing') AND m.conversation_id=i.conversation_id
     AND m.bot_id=c.bot_id AND m.sender_id=i.owner_sender_id AND m.control_kind='' AND m.id>t.reply_message_id
     AND m.created_at>=t.replied_at AND m.created_at<lifetime.at
     AND (j.status='processing' AND j.id=t.claim_job_id AND j.lease_expires_at>statement_timestamp()
          OR m.created_at>statement_timestamp()-make_interval(secs => $3))
 ) AS pending) timely
 WHERE t.state IN ('open','collecting','claimed','frozen')
 AND ($1='' OR (i.conversation_id=NULLIF($1,'')::uuid AND i.owner_sender_id=$2))
 AND (t.state IN ('claimed','frozen') OR expired.deadline OR
      p.send_permit_instance IS DISTINCT FROM t.policy_instance OR p.version IS DISTINCT FROM t.policy_version OR
      NOT (p.enabled AND p.store_messages AND p.allow_history_read AND p.reply_mode='intent_based'))
 FOR UPDATE OF t SKIP LOCKED
), changed AS (
 UPDATE intent_interaction_turns t SET state=n.state,
 claim_job_id=CASE WHEN n.state IN ('open','expired','closed') THEN NULL ELSE t.claim_job_id END,
 claim_anchor=CASE WHEN n.state IN ('open','expired','closed') THEN NULL ELSE t.claim_anchor END,
 transitions=t.transitions || jsonb_build_array(jsonb_build_object('Previous',t.state,'State',n.state,'JobID',t.claim_job_id,
 'Reason',CASE n.state WHEN 'open' THEN 'delivery_failed' WHEN 'frozen' THEN 'delivery_unknown'
  WHEN 'expired' THEN 'deadline' ELSE 'permission_revoked' END,
 'DecisionID',(SELECT e->'DecisionID' FROM jsonb_array_elements(t.transitions) WITH ORDINALITY parts(e,position)
   WHERE e->>'JobID'=t.claim_job_id::text AND e->>'State'='claimed' ORDER BY position DESC LIMIT 1),
 'At',clock_timestamp()))
 FROM next n WHERE t.id=n.id AND t.state<>n.state
 RETURNING t.source_message_id,t.state
)
UPDATE intent_interactions i SET state=CASE WHEN c.state IN ('closed','expired') THEN c.state ELSE i.state END,version=version+1
FROM changed c WHERE i.current_source_message_id=c.source_message_id AND i.state='open'`

// CheckInteractionDelivery fences a claimed or continuing round at the last durable send boundary.
// CheckInteractionDelivery 在出站持久化前最后检查已认领或继续发送的轮次。
func (r *DecisionsRepo) CheckInteractionDelivery(ctx context.Context, tx *db.Tx, conversationID string, job int64) (bool, error) {
	if _, err := tx.Exec(ctx, contracts.LockInteractionSQL, conversationID); err != nil {
		return false, err
	}
	var valid bool
	err := tx.QueryRow(ctx, `SELECT NOT EXISTS(
 SELECT 1 FROM intent_interaction_turns t
 JOIN messages src ON src.id=t.source_message_id AND src.conversation_id=$1
 LEFT JOIN intent_interactions i ON i.id=t.interaction_id
 LEFT JOIN intent_interaction_turns current_turn ON current_turn.source_message_id=i.current_source_message_id
 JOIN message_jobs j ON j.id=$2
 JOIN messages cur ON cur.id=j.incoming_message_id
 JOIN conversations c ON c.id=src.conversation_id
 LEFT JOIN LATERAL (SELECT enabled,allow_history_read,store_messages,reply_mode,send_permit_instance,version
   FROM scope_policies WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id)
   ORDER BY scope_id DESC LIMIT 1) p ON true
 WHERE (t.claim_job_id=j.id OR t.source_message_id=j.incoming_message_id OR EXISTS(
   SELECT 1 FROM jsonb_array_elements(t.transitions) e WHERE e->>'JobID'=j.id::text AND e->>'State'='claimed'))
  AND (t.state NOT IN ('open','collecting','claimed','consumed') OR
       (t.state='claimed' AND t.claim_job_id IS DISTINCT FROM j.id) OR
       (t.state IN ('open','collecting') AND src.id<>j.incoming_message_id) OR
       i.state IN ('closed','expired') OR
       COALESCE(i.last_activity_at,t.replied_at)+CASE WHEN t.kind IN ('invitation','social') THEN interval '5 minutes' ELSE interval '30 minutes' END<=cur.created_at OR
       p.send_permit_instance IS DISTINCT FROM t.policy_instance OR p.version IS DISTINCT FROM t.policy_version OR
       NOT (p.enabled AND p.allow_history_read AND p.store_messages AND p.reply_mode='intent_based') OR
       (current_turn.state IN ('claimed','frozen') AND current_turn.claim_job_id<>j.id)
  ))`, conversationID, job).Scan(&valid)
	if err != nil || !valid {
		return valid, err
	}
	err = tx.QueryRow(ctx, checkOpenGroupDeliverySQL, conversationID, job, domain.ReasonOpenGroupReply, domain.GroupParticipationFreshness.Seconds(), "").Scan(&valid)
	return valid, err
}

// Recheck every later arrival under the conversation lock. Only a verified separate exchange can pass.
// 在会话锁内复查全部新增消息，仅放行有独立对话证据的插话。
const checkOpenGroupDeliverySQL = `WITH latest AS (
 SELECT d.reason_code, s.input
 FROM intent_decision_runs run JOIN intent_decisions d ON d.id=run.decision_id
 JOIN intent_decision_snapshots s ON s.decision_id=d.id
 WHERE run.job_id=$2 AND run.conversation_id=$1 AND run.state='completed' AND run.reply_started AND d.decision='reply'
 ORDER BY run.finished_at DESC, d.id DESC LIMIT 1
)
SELECT ($5::text='' AND NOT EXISTS(SELECT 1 FROM latest WHERE reason_code=$3)) OR EXISTS (
 SELECT 1 FROM latest JOIN message_jobs j ON j.id=$2 AND NOT j.source_recalled
 JOIN messages cur ON cur.id=j.incoming_message_id AND cur.direction='incoming' AND cur.control_kind=''
 JOIN conversations c ON c.id=cur.conversation_id AND c.id=$1 AND c.kind='group' AND c.bot_id=cur.bot_id
 JOIN LATERAL (
  SELECT enabled,store_messages,allow_history_read,reply_mode,version,min_reply_interval_ms,max_replies_per_hour,scope_id,allow_proactive,proactive_version
  FROM scope_policies WHERE bot_id=c.bot_id AND scope_type='group' AND scope_id IN (0,c.target_id)
  ORDER BY scope_id DESC LIMIT 1
 ) p ON p.enabled AND p.store_messages AND p.allow_history_read AND p.reply_mode='intent_based'
   AND p.scope_id=c.target_id AND p.allow_proactive
 WHERE latest.reason_code=$3
  AND ($5::text='' OR (j.claim_token::text=$5 AND j.status='processing' AND j.lease_expires_at>clock_timestamp()))
  AND latest.input @> '{"Engine":{"AllowProactive":true}}'
  AND cur.created_at>statement_timestamp()-make_interval(secs => $4)
  AND latest.input->'Policy' @> jsonb_build_object('Version',p.version,'ProactiveVersion',p.proactive_version,'AllowProactive',true)
  AND NOT EXISTS (SELECT 1 FROM intent_silences silence WHERE silence.bot_id=c.bot_id AND silence.conversation_id=c.id
    AND silence.user_id=cur.sender_id AND silence.state='active' AND silence.expires_at>statement_timestamp())
  AND NOT EXISTS (SELECT 1 FROM group_source_recalls recall WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id
    AND recall.platform_message_id=cur.platform_message_id AND recall.sender_id=cur.sender_id)
  AND NOT EXISTS (
   SELECT 1 FROM messages later
   WHERE later.conversation_id=c.id AND later.bot_id=c.bot_id AND later.id>cur.id
    AND later.direction='incoming' AND later.control_kind='' AND later.sender_id<>c.bot_id
    AND NOT EXISTS (
     SELECT 1 FROM group_topic_routes route
     JOIN messages prior ON prior.conversation_id=c.id AND prior.bot_id=c.bot_id AND prior.id<cur.id
       AND prior.direction='incoming' AND prior.control_kind='' AND prior.sender_id NOT IN(c.bot_id,cur.sender_id,later.sender_id)
     WHERE route.id=later.id AND route.conversation_id=c.id AND route.status='unrelated' AND NOT route.direct_text
       AND later.sender_id<>cur.sender_id AND prior.platform_message_id<>0
       AND later.segments->0->>'type'='reply' AND later.segments#>>'{0,data,id}'=prior.platform_message_id::text
       AND later.segments->1->>'type'='at' AND later.segments#>>'{1,data,qq}'=prior.sender_id::text
       AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(later.segments) WITH ORDINALITY seg(part,n)
         WHERE n>2 AND part->>'type' IS DISTINCT FROM 'text')
       AND NOT EXISTS (SELECT 1 FROM messages duplicate WHERE duplicate.conversation_id=c.id
         AND duplicate.platform_message_id=prior.platform_message_id AND duplicate.id<>prior.id)
       AND NOT EXISTS (SELECT 1 FROM group_source_recalls r WHERE r.bot_id=c.bot_id AND r.group_id=c.target_id
         AND r.platform_message_id=prior.platform_message_id AND r.sender_id=prior.sender_id)
       AND EXISTS (SELECT 1 FROM message_jobs src WHERE src.incoming_message_id=prior.id AND NOT src.source_recalled)
    )
    AND NOT EXISTS(SELECT 1 FROM group_source_recalls recall WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id
      AND recall.platform_message_id=later.platform_message_id AND recall.sender_id=later.sender_id)
  )
  AND EXISTS (
   SELECT 1 FROM (
    SELECT CASE WHEN status IN ('sending','sent','unknown') THEN updated_at END AS spoke_at,created_at AS reserved_at
    FROM agent_outbound_messages WHERE conversation_id=c.id AND status IN ('prepared','sending','sent','unknown')
      AND (job_id<>j.id OR status<>'prepared')
    UNION ALL
    SELECT created_at,created_at FROM messages WHERE conversation_id=c.id AND direction='outgoing'
      AND outbound_id IS NULL AND sent_status IN ('sent','unknown')
   ) activity
   HAVING (p.max_replies_per_hour=0 OR count(*) FILTER(WHERE reserved_at>statement_timestamp()-interval '1 hour')<p.max_replies_per_hour)
    AND (max(spoke_at) IS NULL OR max(spoke_at)<=statement_timestamp()-
      GREATEST(p.min_reply_interval_ms,COALESCE((latest.input#>>'{Engine,ProactiveMinIntervalMS}')::integer,0))*interval '1 millisecond')
  )
)`

func (r *DecisionsRepo) InteractionChanges(ctx context.Context, decisionID int64) ([]contracts.InteractionChange, error) {
	rows, err := r.pool.Query(ctx, `SELECT t.interaction_id,t.source_message_id,src.sender_id,topic.topic_id,e
 FROM intent_decisions d JOIN message_jobs j ON j.id=d.job_id
 JOIN messages trigger ON trigger.id=j.incoming_message_id
 JOIN messages src ON src.conversation_id=trigger.conversation_id AND src.bot_id=trigger.bot_id AND src.sender_id=trigger.sender_id
 JOIN conversations c ON c.id=src.conversation_id AND c.bot_id=src.bot_id
 `+interactionPolicySQL+`
 JOIN intent_interaction_turns t ON t.source_message_id=src.id AND t.policy_instance=p.send_permit_instance AND t.policy_version=p.version
 LEFT JOIN group_topic_inputs topic ON topic.route_id=src.id AND topic.conversation_id=c.id
 CROSS JOIN LATERAL jsonb_array_elements(t.transitions) e
 WHERE d.id=$1 AND ((e->>'JobID'=j.id::text AND e->>'DecisionID'=d.id::text)
   OR (t.source_message_id=trigger.id AND e->>'Reason'='source_recalled')) ORDER BY e->>'At',t.id LIMIT 30`, decisionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contracts.InteractionChange
	for rows.Next() {
		var change contracts.InteractionChange
		var evidence []byte
		if err := rows.Scan(&change.InteractionID, &change.SourceMessageRowID, &change.OwnerSenderID, &change.TopicID, &evidence); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(evidence, &change); err != nil {
			return nil, err
		}
		out = append(out, change)
	}
	return out, rows.Err()
}
