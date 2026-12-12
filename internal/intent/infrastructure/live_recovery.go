package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func (r *DecisionsRepo) SaveDecisionRecovery(ctx context.Context, task domain.Task, decision domain.FinalDecision) error {
	payload, err := json.Marshal(decision)
	if err != nil {
		return err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	bot, err := lockRunningDecision(ctx, tx, task.JobID, task.ClaimToken, decision.RunID)
	if err != nil {
		return err
	}
	if bot != task.BotID {
		return errors.New("intent: recovery decision scope mismatch")
	}
	if err := checkDecisionLease(ctx, tx, task.JobID, task.ClaimToken); err != nil {
		return err
	}
	// Rules and score authorize a plan when classification did not start.
	// 未启动分类时，用同轮规则和评分确认恢复计划。
	skipped := decision.Snapshot != nil && decision.Snapshot.RunID == decision.RunID && !decision.Snapshot.Input.IntentAsked
	result, err := tx.Exec(ctx, `UPDATE intent_decision_runs SET recovery_decision=$2::jsonb
	 WHERE id=$1 AND conversation_id=$3 AND (recovery_decision IS NULL OR recovery_decision=$2::jsonb)
	 AND (
	  EXISTS(SELECT 1 FROM intent_run_events e WHERE e.run_id=$1 AND (
	   (e.sequence=4 AND e.kind='classify') OR (e.sequence=5 AND e.kind='semantic')))
	  OR ($4
	   AND NOT EXISTS(SELECT 1 FROM intent_run_events e WHERE e.run_id=$1 AND (e.sequence=4 OR e.kind='semantic_started'))
	   AND EXISTS(SELECT 1 FROM intent_run_events e WHERE e.run_id=$1 AND e.sequence=5 AND e.kind='rules')
	   AND EXISTS(SELECT 1 FROM intent_run_events e WHERE e.run_id=$1 AND e.sequence=6 AND e.kind='score'
	    AND e.data->>'Decision'=$2::jsonb->>'Decision' AND COALESCE(e.data->>'ReasonCode','')=$2::jsonb->>'ReasonCode')
	  )
	 )`, decision.RunID, payload, task.ConversationID, skipped)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return errors.New("intent: conflicting recovery decision")
	}
	if err := tx.Commit(ctx); err != nil {
		probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		var committed bool
		if r.pool.QueryRow(probe, `SELECT EXISTS(SELECT 1 FROM intent_decision_runs WHERE id=$1 AND job_id=$2
		 AND claim_token=$3 AND recovery_decision=$4::jsonb AND bot_id=$5 AND conversation_id=$6)`,
			decision.RunID, task.JobID, task.ClaimToken, payload, task.BotID, task.ConversationID).Scan(&committed) != nil || !committed {
			return err
		}
	}
	return nil
}

func (r *DecisionsRepo) LoadDecisionRecovery(ctx context.Context, task domain.Task) (domain.FinalDecision, bool, error) {
	var decision domain.FinalDecision
	var run, state string
	var id int64
	var pending []byte
	var replyStarted, replyCompleted bool
	err := r.pool.QueryRow(ctx, `SELECT COALESCE(r.id::text,''),COALESCE(r.state,''),COALESCE(r.decision_id,0),r.recovery_decision,
	 COALESCE(r.reply_started,false), COALESCE(r.reply_started,false) AND EXISTS(
	  SELECT 1 FROM ai_audit_runs a
	  JOIN ai_audit_events w ON w.run_id=a.id AND w.operation_id='worker.process' AND w.status='done'
	   AND w.error_code='' AND w.finished_at>=r.finished_at
	  WHERE a.job_id=j.id AND a.bot_id=$3 AND a.conversation_id=$4
	   AND a.operation_id='job:'||j.id::text||':claim:'||r.claim_token::text
	   AND EXISTS(SELECT 1 FROM ai_audit_events g WHERE g.run_id=a.id AND g.stage='agent.generation'
	    AND g.status='succeeded' AND g.started_at>=r.finished_at AND g.finished_at<=w.finished_at)
	 )
	 FROM message_jobs j LEFT JOIN LATERAL (
	  SELECT id,state,decision_id,recovery_decision,reply_started,finished_at,claim_token FROM intent_decision_runs r WHERE r.job_id=j.id
	   AND r.bot_id=$3 AND r.conversation_id=$4 AND (r.state='completed' OR (r.state='running' AND r.recovery_decision IS NOT NULL))
	  ORDER BY r.started_at DESC,r.id DESC LIMIT 1
	 ) r ON true
	 WHERE j.id=$1 AND j.source_kind='incoming' AND NOT j.delivery_continuation AND j.status='processing'
	 AND j.claim_token=$2 AND j.lease_expires_at>clock_timestamp() AND j.last_error_code='decision_resume'`, task.JobID, task.ClaimToken, task.BotID, task.ConversationID).Scan(&run, &state, &id, &pending, &replyStarted, &replyCompleted)
	if errors.Is(err, sql.ErrNoRows) {
		return decision, false, nil
	}
	if err != nil {
		return decision, false, err
	}
	if run == "" {
		return decision, true, errors.New("intent: recovery decision missing")
	}
	// The marker fences replay; generation success alone cannot prove the worker finished.
	// 启动标记阻止重放；仅生成成功无法证明工作器已完成。
	if replyStarted {
		if replyCompleted {
			return decision, true, nil
		}
		var canReplan bool
		if err := r.pool.QueryRow(ctx, "SELECT "+replyInputRecoverySafe+" FROM message_jobs j WHERE j.id=$1", task.JobID).Scan(&canReplan); err != nil {
			return decision, true, err
		}
		if !canReplan {
			return decision, true, contracts.ErrReplyResultUnknown
		}
	}
	if state == "running" {
		if err := json.Unmarshal(pending, &decision); err != nil {
			return decision, true, err
		}
		if decision.RunID != run || decision.Snapshot == nil {
			return decision, true, errors.New("intent: invalid recovery decision")
		}
		if err := r.RecordDecisionRun(ctx, task.JobID, decision, task.ClaimToken); err != nil {
			return decision, true, err
		}
		if decision.ReasonCode != "wait_unanswered" {
			return decision, true, nil
		}
		if err := r.pool.QueryRow(ctx, `SELECT decision_id FROM intent_decision_runs WHERE id=$1`, run).Scan(&id); err != nil {
			return decision, true, err
		}
	}
	record, err := r.Get(ctx, id)
	if err != nil {
		return decision, true, err
	}
	snapshot, err := r.snapshotByDecision(ctx, id)
	if err != nil {
		return decision, true, err
	}
	if record.JobID != task.JobID || record.BotID != task.BotID || record.ConversationID != task.ConversationID || snapshot.RunID != run {
		return decision, true, errors.New("intent: recovery decision scope mismatch")
	}
	return domain.FinalDecision{RunID: run, Decision: domain.Decision(record.Decision), ReasonCode: record.ReasonCode,
		Snapshot: &snapshot}, true, nil
}

const replyInputRecoverySafe = `(j.reply_input_state @> '{"members_pending":true}' OR j.reply_input_state ? 'awaiting_job') AND (` + replyInputRestartSafe + `)`

const replyInputRestartSafe = `NOT (j.reply_input_state @> '{"tool_write":true}')
 AND NOT EXISTS (
 SELECT 1 FROM agent_outbound_messages o WHERE o.job_id=j.id AND
 (o.status<>'cancelled' OR o.platform_message_id IS NOT NULL)
 ) AND NOT EXISTS (
 SELECT 1 FROM ai_audit_runs a JOIN ai_audit_events e ON e.run_id=a.id
 WHERE a.job_id=j.id AND e.stage='tool.execute' AND e.error_code IS DISTINCT FROM 'reply_inputs_pending'
 AND NOT COALESCE(e.input @> '{"read_only":true}',false)
 )`

func (r *DecisionsRepo) BeginDecisionReply(ctx context.Context, task domain.Task, run string) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if task.Kind == "group" {
		if _, err := tx.Exec(ctx, `SELECT id FROM conversations WHERE id=$1 FOR UPDATE`, task.ConversationID); err != nil {
			return false, err
		}
	}
	var job int64
	err = tx.QueryRow(ctx, `SELECT id FROM message_jobs WHERE id=$1 AND claim_token=$2 AND source_kind='incoming'
	 AND NOT delivery_continuation AND NOT source_recalled AND status='processing' AND lease_expires_at>clock_timestamp() FOR UPDATE`, task.JobID, task.ClaimToken).Scan(&job)
	if err != nil {
		return false, err
	}
	// Reclaim a revision only when storage proves that it did not start a tool or a platform write.
	// 只有持久化记录确认本次修订未启动工具及平台写入时，才允许重新认领。
	resumed, err := tx.Exec(ctx, `UPDATE message_jobs j SET reply_input_state=reply_input_state || jsonb_build_object('resume_claim',$3::text)
 WHERE j.id=$2 AND j.last_error_code='decision_resume' AND j.reply_input_state->>'resume_claim' IS DISTINCT FROM $3
 AND `+replyInputRecoverySafe+` AND EXISTS (
 SELECT 1 FROM intent_decision_runs r JOIN intent_decisions d ON d.id=r.decision_id
 WHERE r.id=$1 AND r.job_id=j.id AND r.bot_id=$4 AND r.conversation_id=$5 AND r.state='completed'
 AND r.reply_started AND d.decision='reply')`, run, job, task.ClaimToken, task.BotID, task.ConversationID)
	if err != nil {
		return false, err
	}
	if resumed.RowsAffected() == 1 {
		return true, tx.Commit(ctx)
	}
	result, err := tx.Exec(ctx, `UPDATE intent_decision_runs r SET reply_started=true FROM message_jobs j
	 WHERE r.id=$1 AND j.id=$2 AND r.job_id=j.id AND j.claim_token=$3 AND j.lease_expires_at>clock_timestamp()
	 AND r.bot_id=$4 AND r.conversation_id=$5 AND r.state='completed' AND NOT r.reply_started
 AND EXISTS(SELECT 1 FROM intent_decisions d WHERE d.id=r.decision_id AND d.decision='reply')
	 AND (r.claim_token=j.claim_token OR j.last_error_code='decision_resume')`, run, job, task.ClaimToken, task.BotID, task.ConversationID)
	if err != nil || result.RowsAffected() != 1 {
		return false, err
	}
	// Bind a continuation to its delivered turn in the same transaction as reply startup.
	// 接续回复的启动标记和已送达焦点的认领必须同时提交。
	var focus, participation, historyAnchor sql.NullString
	var quiet, independent bool
	err = tx.QueryRow(ctx, `SELECT d.reason_code='wait_unanswered', `+independentParticipationSQL+`,

 CASE WHEN d.reason_code IN ($2,$3,$4,$5,$6) AND NOT COALESCE(s.input @> '{"GroupParticipation":true}',false) THEN COALESCE(s.input->'Focus'->>'OutboundID','') END,
 CASE WHEN COALESCE(s.input @> '{"GroupParticipation":true}',false) AND (d.reason_code=$6 OR
   s.semantic @> '{"group_participation":{"relation":"same_speaker_continuation"}}') THEN
   CASE WHEN s.semantic @> '{"Available":true,"group_participation":{"status":"complete","relation":"same_speaker_continuation","candidate_bound":true,"message_state":"complete"}}'
     AND jsonb_typeof(s.semantic#>'{group_participation,bound_reply_message_id}')='number'
     THEN s.semantic#>>'{group_participation,bound_reply_message_id}' ELSE '' END
 END,
 CASE WHEN s.input @> '{"GroupParticipation":true,"IntentAsked":true}' AND
   s.semantic @> '{"Available":true,"Control":"none","group_participation":{"status":"complete","relation":"directed_to_nagi","message_state":"complete","correction":"expired_turn_new"}}'
   AND jsonb_typeof(s.semantic#>'{group_participation,historical_reply_id}')='number'
 THEN s.semantic#>>'{group_participation,historical_reply_id}' END
 FROM intent_decision_runs r JOIN intent_decisions d ON d.id=r.decision_id LEFT JOIN intent_decision_snapshots s ON s.decision_id=d.id
 WHERE r.id=$1`, run, domain.ReasonFocusConfirmation, domain.ReasonFocusChoice, domain.ReasonFocusMaterial, domain.ReasonFocusQuestion, domain.ReasonFocusFollowup).Scan(&quiet, &independent, &focus, &participation, &historyAnchor)
	if err != nil {
		return false, err
	}
	if quiet {
		ok, err := currentQuietWindow(ctx, tx, job, run)
		if err != nil || !ok {
			return false, err
		}
	}
	if participation.Valid {
		if participation.String == "" {
			return false, nil
		}
		if _, err := tx.Exec(ctx, contracts.LockInteractionSQL, task.ConversationID); err != nil {
			return false, err
		}
		ok, err := changeInteractionTurn(ctx, tx, job, participation.String, "claimed", domain.ReasonFocusFollowup, false)
		if err != nil || !ok {
			return false, err
		}
	} else if historyAnchor.Valid {
		if _, err := tx.Exec(ctx, contracts.LockInteractionSQL, task.ConversationID); err != nil {
			return false, err
		}
		ok, err := changeInteractionTurn(ctx, tx, job, historyAnchor.String, "historical", "expired_turn_new", false)
		if err != nil || !ok {
			return false, err
		}
	} else if task.Kind == "group" {
		var quoted sql.NullString
		err := tx.QueryRow(ctx, `SELECT min(seg#>>'{data,id}') FROM messages m, jsonb_array_elements(m.segments) seg
		  WHERE m.id=$1 AND seg->>'type'='reply' HAVING count(*)=1`, task.Message.RowID).Scan(&quoted)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if quoted.Valid {
			if _, err := strconv.ParseInt(quoted.String, 10, 64); err == nil {
				if _, err := tx.Exec(ctx, contracts.LockInteractionSQL, task.ConversationID); err != nil {
					return false, err
				}
				if independent {
					var allowed bool
					err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1`+independentQuoteProofSQL+`
 AND anchor.platform_message_id::text=$2)
 FROM (
  SELECT src.id AS source_id,src.created_at AS source_at,c.id AS conversation_id,c.bot_id,c.target_id
  FROM message_jobs j JOIN messages src ON src.id=j.incoming_message_id
  JOIN conversations c ON c.id=src.conversation_id AND c.bot_id=src.bot_id AND c.kind='group'
  `+interactionPolicySQL+`
  WHERE j.id=$1 AND p.reply_mode='intent_based'
 ) p`, job, quoted.String).Scan(&allowed)
					if err != nil || !allowed {
						return false, err
					}
				} else {
					ok, err := changeInteractionTurn(ctx, tx, job, quoted.String, "claimed", "explicit_reply", true)
					if err != nil || !ok {
						return false, err
					}
				}
			}
		}
	}

	if focus.Valid {
		if focus.String == "" {
			return false, nil
		}
		candidates, err := readFocusCandidates(ctx, tx, task, true)
		if err != nil {
			return false, err
		}
		var expiry time.Time
		for _, candidate := range candidates {
			if candidate.OutboundID == focus.String {
				expiry = candidate.ExpiresAt
				break
			}
		}
		if expiry.IsZero() {
			return false, nil
		}
		result, err := tx.Exec(ctx, `UPDATE agent_outbound_messages o SET focus_claim_job_id=j.id
 FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id
 JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id AND c.kind='group'
 JOIN LATERAL (SELECT enabled,allow_history_read,store_messages,reply_mode FROM scope_policies
               WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id) ORDER BY scope_id DESC LIMIT 1) p
 ON p.enabled AND p.allow_history_read AND p.store_messages AND p.reply_mode='intent_based'
 WHERE o.id=$1 AND j.id=$2 AND m.id=$3 AND o.focus_claim_job_id IS NULL AND clock_timestamp()<$4`, focus.String, job, task.Message.RowID, expiry)
		if err != nil || result.RowsAffected() != 1 {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// currentQuietWindow checks the current topic, visible evidence and effective group policy at each write boundary.
// currentQuietWindow 在每个写入边界检查当前话题、可见证据和群策略。
func currentQuietWindow(ctx context.Context, q liveWriter, job int64, run string) (bool, error) {
	var current bool
	err := scanLive(ctx, q, `SELECT EXISTS(SELECT 1 FROM intent_requests r JOIN message_jobs j ON j.id=r.origin_job_id
 JOIN conversations c ON c.id=r.conversation_id AND c.bot_id=r.bot_id AND c.kind='group' AND c.target_id=r.scope_id
 CROSS JOIN (SELECT clock_timestamp() AS at) quiet_clock
 JOIN group_topic_inputs i ON i.route_id=j.incoming_message_id AND i.conversation_id=c.id
 JOIN group_topics t ON t.id=i.topic_id AND t.conversation_id=c.id
 JOIN LATERAL (SELECT enabled,reply_mode,store_messages,allow_history_read,tool_permissions FROM scope_policies
 WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id) ORDER BY scope_id DESC LIMIT 1) p
 ON p.enabled AND p.store_messages AND p.allow_history_read AND p.reply_mode='intent_based' AND COALESCE(p.tool_permissions->'qq.reply.current','true'::jsonb)='true'::jsonb
 JOIN intent_decision_runs plan ON plan.id=$2 AND plan.job_id=j.id
 LEFT JOIN intent_decision_snapshots snap ON snap.decision_id=plan.decision_id
 CROSS JOIN LATERAL (SELECT
  COALESCE(NULLIF(COALESCE(snap.input#>'{Request,Delta}',plan.recovery_decision#>'{Snapshot,Input,Request,Delta}'),'null'::jsonb),'[]'::jsonb) ||
  COALESCE(NULLIF(COALESCE(snap.input#>'{Request,Accumulated}',plan.recovery_decision#>'{Snapshot,Input,Request,Accumulated}'),'null'::jsonb),'[]'::jsonb) AS delta) observed
 WHERE j.id=$1 AND r.wait_expires_at<=quiet_clock.at AND (r.reevaluations=0 OR r.scores->>'participation_wait_observe'='1')
 AND quiet_clock.at <= r.wait_started_at + make_interval(secs => COALESCE(plan.recovery_decision#>>'{Snapshot,Input,Engine,Wait,MaxWaitMS}',snap.input#>>'{Engine,Wait,MaxWaitMS}')::bigint / 1000.0)
 AND r.scope_type='group' AND r.thread_key='topic:' || t.id AND NOT t.closed AND t.expires_at>quiet_clock.at
 AND NOT EXISTS(SELECT 1 FROM intent_silences sil WHERE sil.bot_id=r.bot_id AND sil.scope_type=r.scope_type AND sil.scope_id=r.scope_id AND sil.user_id=r.origin_sender_id AND sil.state='active' AND sil.expires_at>quiet_clock.at)`+conversation.QuietEvidenceSQL+`)`, []any{job, run}, &current)
	return current, err
}
