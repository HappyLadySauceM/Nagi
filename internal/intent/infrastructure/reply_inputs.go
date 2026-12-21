package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/contracts"
	"slices"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

func (r *DecisionsRepo) StartReplyInputCheck(ctx context.Context, task domain.Task) (bool, error) {
	_, err := r.pool.Exec(ctx, `UPDATE message_jobs j SET reply_input_state=(CASE
 WHEN $8 AND p.allow_history_read AND p.updated_at<=m.created_at THEN jsonb_build_object(
  'checked_through',m.id,'policy_instance',p.send_permit_instance,'policy_version',p.version,
  'closed',false,'needs','{}'::jsonb,'members','[]'::jsonb)
 ELSE '{}'::jsonb END) || CASE
 WHEN $9 OR j.reply_input_state @> '{"provisional_recipient":true}' THEN '{"provisional_recipient":true}'::jsonb
 ELSE '{}'::jsonb END
 FROM messages m
 JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
 JOIN LATERAL (
  SELECT enabled,store_messages,allow_history_read,reply_mode,send_permit_instance,version,updated_at FROM scope_policies
  WHERE bot_id=c.bot_id AND scope_type='group' AND scope_id IN(c.target_id,0) ORDER BY scope_id DESC LIMIT 1
 ) p ON p.enabled AND p.store_messages AND p.reply_mode='intent_based'
 WHERE j.id=$1 AND j.incoming_message_id=m.id AND j.claim_token=$2::uuid AND j.status='processing' AND NOT j.source_recalled AND j.lease_expires_at>clock_timestamp()
   AND c.id=$3 AND c.bot_id=$4 AND c.kind='group' AND c.target_id=$5 AND m.id=$6 AND m.sender_id=$7
   AND m.direction='incoming' AND m.control_kind=''
 AND j.reply_input_state-'provisional_recipient'='{}'::jsonb`, task.JobID, task.ClaimToken, task.ConversationID, task.BotID, task.TargetID,
		task.Message.RowID, task.Message.SenderID, task.MergeBeforeSend, task.ProvisionalReplyRecipient)
	if err != nil {
		return false, err
	}
	var found bool
	err = r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM message_jobs WHERE id=$1 AND reply_input_state ? 'checked_through')`, task.JobID).Scan(&found)
	return found, err
}

func (r *DecisionsRepo) ReplyInputState(ctx context.Context, task domain.Task) ([]domain.Message, domain.ReplyNeeds, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, domain.ReplyNeeds{}, err
	}
	defer tx.Rollback(ctx)
	var authorized bool
	err = tx.QueryRow(ctx, contracts.ReplyInputPolicySQL, task.JobID).Scan(&authorized)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ReplyNeeds{}, err
	}
	if !authorized {
		return nil, domain.ReplyNeeds{}, contracts.ErrReplyInputPolicyChanged
	}
	var rawNeeds []byte
	if err := tx.QueryRow(ctx, `SELECT COALESCE(reply_input_state->'needs','{}'::jsonb) FROM message_jobs WHERE id=$1`, task.JobID).Scan(&rawNeeds); err != nil {
		return nil, domain.ReplyNeeds{}, err
	}
	var needs domain.ReplyNeeds
	if err := json.Unmarshal(rawNeeds, &needs); err != nil {
		return nil, domain.ReplyNeeds{}, err
	}
	rows, err := tx.Query(ctx, `SELECT m.id,m.platform_message_id,m.sender_id,m.text_content,m.segments,m.created_at
 FROM message_jobs origin CROSS JOIN LATERAL jsonb_array_elements_text(origin.reply_input_state->'members') member
 JOIN message_jobs j ON j.id=member.value::bigint AND j.reply_input_state @> jsonb_build_object('merged_into',origin.id)
 JOIN messages m ON m.id=j.incoming_message_id WHERE origin.id=$1 ORDER BY m.id`, task.JobID)
	if err != nil {
		return nil, domain.ReplyNeeds{}, err
	}
	defer rows.Close()
	var accepted []domain.Message
	for rows.Next() {
		var m domain.Message
		var segments []byte
		if err := rows.Scan(&m.RowID, &m.MessageID, &m.SenderID, &m.Text, &segments, &m.CreatedAt); err != nil {
			return nil, domain.ReplyNeeds{}, err
		}
		m.Segments, err = ob.SegmentsFromWire(segments)
		if err != nil {
			return nil, domain.ReplyNeeds{}, err
		}
		accepted = append(accepted, m)
	}
	return accepted, needs, rows.Err()
}

const replyHistoryRetainedSQL = `(COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0)=0 OR
 m.created_at > statement_timestamp()-make_interval(days=>(SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1)))`

func (r *DecisionsRepo) ReplyInputHistory(ctx context.Context, task domain.Task) ([]domain.Message, error) {
	rows, err := r.pool.Query(ctx, `SELECT DISTINCT m.id,m.platform_message_id,m.sender_id,m.text_content,m.created_at
 FROM message_jobs j JOIN messages origin ON origin.id=j.incoming_message_id
 JOIN LATERAL jsonb_array_elements_text(COALESCE(j.reply_input_state->'history_rows','[]'::jsonb)) proof ON true
 JOIN messages m ON m.id=proof.value::bigint AND m.conversation_id=origin.conversation_id AND m.bot_id=origin.bot_id
  AND m.sender_id=origin.sender_id AND m.direction='incoming' AND m.control_kind='' AND m.id<origin.id
  AND m.platform_message_id<>0 AND m.created_at<=origin.created_at
 WHERE j.id=$1 AND j.claim_token=$2 AND j.status='processing' AND NOT j.source_recalled AND j.lease_expires_at>clock_timestamp()
  AND origin.conversation_id=$3 AND origin.bot_id=$4 AND origin.sender_id=$5
  AND COALESCE((`+contracts.ReplyInputPolicySQL+`),false)
  AND `+replyHistoryRetainedSQL+`
  AND NOT EXISTS(SELECT 1 FROM message_jobs src WHERE src.incoming_message_id=m.id AND src.source_recalled)
  AND NOT EXISTS(SELECT 1 FROM group_source_recalls x WHERE x.bot_id=m.bot_id AND x.group_id=$6
   AND x.platform_message_id=m.platform_message_id AND x.sender_id=m.sender_id)
 ORDER BY m.created_at,m.id`, task.JobID, task.ClaimToken, task.ConversationID, task.BotID, task.Message.SenderID, task.TargetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history []domain.Message
	for rows.Next() {
		var message domain.Message
		if err := rows.Scan(&message.RowID, &message.MessageID, &message.SenderID, &message.Text, &message.CreatedAt); err != nil {
			return nil, err
		}
		history = append(history, message)
	}
	return history, rows.Err()
}

func (r *DecisionsRepo) NextReplyInput(ctx context.Context, task domain.Task) (contracts.ReplyInputCandidate, error) {
	return nextReplyInput(ctx, r.pool, task.JobID)
}

// PendingReplyInputOrigin binds the running trigger to its nearest eligible unsent request.
// PendingReplyInputOrigin 将正在处理的触发消息绑定到最近的获准未发送原请求。
func (r *DecisionsRepo) PendingReplyInputOrigin(ctx context.Context, task domain.Task) (contracts.ReplyInputCandidate, error) {
	var origin contracts.ReplyInputCandidate
	var segments []byte
	m := &origin.Message
	err := r.pool.QueryRow(ctx, `SELECT other.job_id, original.id, original.platform_message_id, original.sender_id,
   original.text_content, original.segments, original.created_at
 FROM message_jobs trigger_job JOIN messages trigger_message ON trigger_message.id=trigger_job.incoming_message_id
 JOIN conversations c ON c.id=trigger_message.conversation_id AND c.bot_id=trigger_message.bot_id
 JOIN messages original ON original.conversation_id=c.id AND original.bot_id=c.bot_id AND original.sender_id=trigger_message.sender_id
   AND original.direction='incoming' AND original.control_kind='' AND original.id<trigger_message.id
 JOIN LATERAL (SELECT id AS job_id FROM message_jobs origin_job WHERE origin_job.incoming_message_id=original.id
   AND origin_job.source_kind='incoming' AND NOT origin_job.source_recalled AND NOT origin_job.delivery_continuation
   AND (origin_job.status='processing' AND origin_job.lease_expires_at>clock_timestamp()
        OR origin_job.status='pending' AND origin_job.reply_input_state ? 'awaiting_job')) other ON true
 JOIN LATERAL (`+contracts.RelatedReplyInputSQL+` LIMIT 1) latest ON latest.job_id=trigger_job.id
 WHERE trigger_job.id=$1 AND trigger_job.claim_token=$2::uuid AND trigger_job.status='processing'
   AND NOT trigger_job.source_recalled AND trigger_job.lease_expires_at>clock_timestamp()
   AND c.id=$3::uuid AND c.bot_id=$4 AND c.kind='group' AND c.target_id=$5
   AND trigger_message.id=$6 AND trigger_message.sender_id=$7
 ORDER BY original.id DESC LIMIT 1`, task.JobID, task.ClaimToken, task.ConversationID, task.BotID, task.TargetID, task.Message.RowID, task.Message.SenderID).
		Scan(&origin.JobID, &m.RowID, &m.MessageID, &m.SenderID, &m.Text, &segments, &m.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return contracts.ReplyInputCandidate{}, nil
	}
	if err != nil {
		return contracts.ReplyInputCandidate{}, err
	}
	m.Segments, err = ob.SegmentsFromWire(segments)
	return origin, err
}

type replyInputReader interface {
	QueryRow(context.Context, string, ...any) *sql.Row
}

func nextReplyInput(ctx context.Context, reader replyInputReader, job int64) (contracts.ReplyInputCandidate, error) {
	var candidate contracts.ReplyInputCandidate
	var segments []byte
	m := &candidate.Message
	err := reader.QueryRow(ctx, contracts.ReplyInputCandidatesSQL+` LIMIT 1`, job).Scan(&candidate.JobID, &m.RowID, &m.MessageID, &m.SenderID, &m.Text, &segments, &m.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return candidate, nil
	}
	if err != nil {
		return candidate, err
	}
	if err := json.Unmarshal(segments, &m.Segments); err != nil {
		m.Segments = []ob.Segment{{Type: "unavailable"}}
	}
	return candidate, nil
}

func (r *DecisionsRepo) FinishReplyInputs(ctx context.Context, task domain.Task) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var conversation string
	if err := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE id=$1 AND bot_id=$2 AND kind='group' AND target_id=$3 FOR UPDATE`, task.ConversationID, task.BotID, task.TargetID).Scan(&conversation); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, contracts.FinalizeReplyInputsSQL, task.JobID, task.ClaimToken); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *DecisionsRepo) DeferReplyInputs(ctx context.Context, task domain.Task) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := scope.LockPolicies(ctx, tx, false, scope.PolicyLockKey{BotID: task.BotID, Kind: "group"}); err != nil {
		return false, err
	}
	var conversation string
	if err := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE id=$1 AND bot_id=$2 AND kind='group' AND target_id=$3 FOR UPDATE`,
		task.ConversationID, task.BotID, task.TargetID).Scan(&conversation); err != nil {
		return false, err
	}
	next, err := nextReplyInput(ctx, tx, task.JobID)
	if err != nil || next.JobID == 0 {
		return false, err
	}
	res, err := tx.Exec(ctx, `UPDATE message_jobs j SET status='pending',last_error_code='decision_resume',next_run_at=clock_timestamp(),
 claim_token=NULL,lease_expires_at=NULL,updated_at=clock_timestamp(),
 reply_input_state=reply_input_state||jsonb_build_object('awaiting_job',$3::bigint)
 WHERE j.id=$1 AND j.status='processing' AND j.claim_token=$2::uuid AND j.lease_expires_at>clock_timestamp()
 AND NOT j.source_recalled AND NOT j.delivery_continuation AND (`+replyInputRestartSafe+`) AND EXISTS(
  SELECT 1 FROM intent_decision_runs r JOIN intent_decisions d ON d.id=r.decision_id
  WHERE r.job_id=j.id AND r.state='completed' AND d.decision='reply'
  AND (r.claim_token=j.claim_token OR j.last_error_code='decision_resume')
 )`, task.JobID, task.ClaimToken, next.JobID)
	if err != nil {
		return false, err
	}
	if res.RowsAffected() != 1 {
		return false, outbound.ErrReplyInputsPending
	}
	return true, tx.Commit(ctx)
}

// ApplyReplyInputDecision consumes a committed decision while the origin can still change.
// ApplyReplyInputDecision 在原请求仍可变更时应用已落库的入站决策。
func (r *DecisionsRepo) ApplyReplyInputDecision(ctx context.Context, task domain.Task, decision contracts.ReplyInputDecision) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := scope.LockPolicies(ctx, tx, false, scope.PolicyLockKey{BotID: task.BotID, Kind: "group"}); err != nil {
		return false, err
	}
	var conversation string
	if err := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE id=$1 AND bot_id=$2 AND kind='group' AND target_id=$3 FOR UPDATE`,
		task.ConversationID, task.BotID, task.TargetID).Scan(&conversation); err != nil {
		return false, err
	}
	next, err := nextReplyInput(ctx, tx, decision.OriginJobID)
	if err != nil || next.JobID != task.JobID || next.Message.RowID != task.Message.RowID || next.Message.SenderID != task.Message.SenderID {
		return false, err
	}
	var canGenerate bool
	err = tx.QueryRow(ctx, `SELECT d.decision='reply' AND s.input @> '{"GenerationEligible":true}'
 FROM intent_decision_runs r JOIN intent_decisions d ON d.id=r.decision_id
 JOIN intent_decision_snapshots s ON s.decision_id=d.id JOIN message_jobs j ON j.id=r.job_id
 WHERE r.id=$1 AND r.job_id=$2 AND r.state='completed' AND r.bot_id=$3 AND r.conversation_id=$4::uuid
 AND j.claim_token=$5::uuid AND j.status='processing' AND NOT j.source_recalled AND j.lease_expires_at>clock_timestamp()
 AND s.input#>'{group_participation_freeze,pending_reply_input_job_id}'=to_jsonb($6::bigint)
 AND s.input#>'{group_participation_freeze,version}'=to_jsonb($7::integer)
 AND s.input#>'{group_participation_freeze,messages}' @> jsonb_build_array(
   jsonb_build_object('RowID',$8::bigint,'SenderID',$10::bigint),
   jsonb_build_object('RowID',$9::bigint,'SenderID',$10::bigint))`,
		decision.RunID, task.JobID, task.BotID, task.ConversationID, task.ClaimToken, decision.OriginJobID,
		domain.GroupParticipationFreezeVersion, decision.OriginRowID, task.Message.RowID, task.Message.SenderID).Scan(&canGenerate)
	if err != nil {
		return false, err
	}
	var origin int64
	err = tx.QueryRow(ctx, `SELECT root.id FROM message_jobs root JOIN messages m ON m.id=root.incoming_message_id
 WHERE root.id=$1 AND m.id=$2 AND m.bot_id=$3 AND m.conversation_id=$4::uuid AND m.sender_id=$5
 AND NOT root.source_recalled AND NOT root.delivery_continuation
 AND (root.status='pending' AND root.reply_input_state ? 'awaiting_job' OR root.status='processing' AND root.lease_expires_at>clock_timestamp())
 FOR UPDATE OF root`, decision.OriginJobID, decision.OriginRowID, task.BotID, conversation, task.Message.SenderID).Scan(&origin)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch decision.Action {
	case contracts.ReplyInputCancel:
		if err := cancelPendingReplyOrigin(ctx, tx, origin, task.Message.RowID); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	case contracts.ReplyInputAdd, contracts.ReplyInputSeparate:
		added := decision.Action == contracts.ReplyInputAdd
		needs, err := json.Marshal(decision.Needs)
		if err != nil {
			return false, err
		}
		historyRows, err := json.Marshal(decision.HistoryRows)
		if err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, `UPDATE message_jobs SET reply_input_state=(reply_input_state - 'awaiting_job') || jsonb_build_object(
 'checked_through',$2::bigint,'closed',NOT $3 OR jsonb_array_length(reply_input_state->'members')>=3,
 'needs',CASE WHEN $3 THEN jsonb_build_object(
    'information_needs',COALESCE(reply_input_state#>'{needs,information_needs}','[]'::jsonb)||COALESCE($4::jsonb->'information_needs','[]'::jsonb),
    'capability_needs',COALESCE(reply_input_state#>'{needs,capability_needs}','[]'::jsonb)||COALESCE($4::jsonb->'capability_needs','[]'::jsonb))
    || CASE WHEN $4::jsonb->>'subject_resolution' IN ('resolved','ambiguous')
       THEN jsonb_build_object('subject_resolution',$4::jsonb->'subject_resolution','memory_subjects',$4::jsonb->'memory_subjects')
       ELSE jsonb_strip_nulls(jsonb_build_object('subject_resolution',reply_input_state#>'{needs,subject_resolution}',
                                           'memory_subjects',reply_input_state#>'{needs,memory_subjects}')) END
   ELSE COALESCE(reply_input_state->'needs','{}'::jsonb) END,
 'history_rows',CASE WHEN $3 THEN COALESCE(reply_input_state->'history_rows','[]'::jsonb)||COALESCE(NULLIF($6::jsonb,'null'::jsonb),'[]'::jsonb)
   ELSE COALESCE(reply_input_state->'history_rows','[]'::jsonb) END,
 'members_pending',$3 OR COALESCE((reply_input_state->>'members_pending')::boolean,false),
 'members',CASE WHEN $3 THEN reply_input_state->'members'||jsonb_build_array($5::bigint) ELSE reply_input_state->'members' END)
 || CASE WHEN status='pending' THEN jsonb_build_object('awaiting_job',$5::bigint) ELSE '{}'::jsonb END
 WHERE id=$1`, origin, task.Message.RowID, added, string(needs), task.JobID, string(historyRows))
		if err != nil {
			return false, err
		}
		if added || canGenerate {
			res, err := tx.Exec(ctx, `UPDATE message_jobs SET status='pending',last_error_code='decision_resume',next_run_at=clock_timestamp(),
 claim_token=NULL,lease_expires_at=NULL,updated_at=clock_timestamp(),
 reply_input_state=reply_input_state||CASE WHEN $3 THEN jsonb_build_object('merged_into',$4::bigint) ELSE '{}'::jsonb END
 WHERE id=$1 AND status='processing' AND claim_token=$2::uuid AND lease_expires_at>clock_timestamp()`,
				task.JobID, task.ClaimToken, added, origin)
			if err != nil {
				return false, err
			}
			if res.RowsAffected() != 1 {
				return false, errors.New("intent: reply input lease lost")
			}
			return true, tx.Commit(ctx)
		}
		return false, tx.Commit(ctx)
	default:
		return false, errors.New("intent: invalid reply input decision")
	}
}

func cancelPendingReplyOrigin(ctx context.Context, tx *db.Tx, origin, evidence int64) error {
	_, err := tx.Exec(ctx, `WITH cancelled AS (
 UPDATE agent_outbound_messages SET status='cancelled',error_code=$3,updated_at=clock_timestamp()
 WHERE job_id=$1 AND status='prepared' RETURNING charge_chars
 ), refund AS (
 UPDATE agent_run_budgets b SET reserved_messages=b.reserved_messages-r.messages,
 reserved_chars=b.reserved_chars-r.chars,updated_at=clock_timestamp()
 FROM (SELECT count(*) AS messages,sum(charge_chars) AS chars FROM cancelled) r
 WHERE b.job_id=$1 AND r.messages>0
 )
 UPDATE message_jobs SET status='cancelled',claim_token=NULL,lease_expires_at=NULL,
 delivery_outcome='blocked',delivery_reason=$3,last_error_code=$3,denied_count=denied_count+1,updated_at=clock_timestamp(),
 reply_input_state=reply_input_state||jsonb_build_object('closed',true,'address_correction_message_id',$2::bigint)
 WHERE id=$1`, origin, evidence, outbound.GateAddressCorrected)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, contracts.FinalizeReplyInputsSQL, origin, "")
	return err
}

func (r *DecisionsRepo) FenceReplyWrite(ctx context.Context, task domain.Task, revision int) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := scope.LockPolicies(ctx, tx, false, scope.PolicyLockKey{BotID: task.BotID, Kind: task.Kind}); err != nil {
		return err
	}
	var conversation string
	if err := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE id=$1 AND bot_id=$2 AND kind='group' AND target_id=$3 FOR UPDATE`, task.ConversationID, task.BotID, task.TargetID).Scan(&conversation); err != nil {
		return err
	}
	var allowed bool
	if err := tx.QueryRow(ctx, contracts.ReplyInputPolicySQL, task.JobID).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return contracts.ErrReplyInputPolicyChanged
	}
	var job, version int
	var pending bool
	if err := tx.QueryRow(ctx, `SELECT id,jsonb_array_length(reply_input_state->'members'),EXISTS(`+contracts.ReplyInputCandidatesSQL+` LIMIT 1)
 FROM message_jobs WHERE id=$1 AND claim_token=$2 AND status='processing' AND NOT source_recalled AND lease_expires_at>clock_timestamp() FOR UPDATE`,
		task.JobID, task.ClaimToken).Scan(&job, &version, &pending); err != nil {
		return err
	}
	if revision != version {
		return outbound.ErrReplyInputsChanged
	}
	if pending {
		return outbound.ErrReplyInputsPending
	}
	if _, err := tx.Exec(ctx, `UPDATE message_jobs SET reply_input_state=reply_input_state||'{"closed":true,"tool_write":true}'::jsonb WHERE id=$1`, job); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *DecisionsRepo) WithReplyInputDisclosure(ctx context.Context, task domain.Task, write func() error) error {
	return r.withReplyDisclosure(ctx, task, true, write)
}

// WithReplyPlanDisclosure verifies the accepted task version and every history row before dispatch.
// WithReplyPlanDisclosure 在发送模型请求前复核已采纳的任务版本和每条历史消息。
func (r *DecisionsRepo) WithReplyPlanDisclosure(ctx context.Context, task domain.Task, write func() error) error {
	return r.withReplyDisclosure(ctx, task, false, write)
}

func (r *DecisionsRepo) withReplyDisclosure(ctx context.Context, task domain.Task, merged bool, write func() error) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	shared := slices.DeleteFunc(memory.ReadDependencies(ctx), func(read memory.ReadDependency) bool {
		return read.SharedPreference == nil && read.Person == nil
	})
	if len(shared) > 0 {
		if r.replyMemory == nil {
			return memory.ErrReadChanged
		}
		if err := r.replyMemory.LockDeliveryReads(ctx, tx, task.BotID); err != nil {
			return err
		}
	}
	if err := scope.LockPolicies(ctx, tx, false, scope.PolicyLockKey{BotID: task.BotID, Kind: task.Kind}); err != nil {
		return err
	}
	optional := task.ReplyPlan != nil && task.ReplyPlan.Participation == domain.ParticipationOptional
	if merged || optional || len(shared) > 0 {
		var conversation string
		if err := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE id=$1 AND bot_id=$2 AND kind=$3 AND target_id=$4 FOR SHARE`,
			task.ConversationID, task.BotID, task.Kind, task.TargetID).Scan(&conversation); err != nil {
			return err
		}
	}
	if optional {
		// Use the final send fence before spending a retrieval or generation slot as well.
		// 取材、生成前也按首发时的让话规则核对新增消息和当前领取权。
		var valid bool
		if task.ClaimToken == "" {
			return contracts.ErrReplyInputPolicyChanged
		}
		if err := tx.QueryRow(ctx, checkOpenGroupDeliverySQL, task.ConversationID, task.JobID, domain.ReasonOpenGroupReply, domain.GroupParticipationFreshness.Seconds(), task.ClaimToken).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return contracts.ErrReplyInputPolicyChanged
		}
	}
	if merged {
		var allowed bool
		q := `SELECT COALESCE((` + contracts.ReplyInputPolicySQL + `),false) AND EXISTS(SELECT 1 FROM message_jobs WHERE id=$1 AND claim_token=$2 AND status='processing' AND NOT source_recalled AND lease_expires_at>clock_timestamp())`
		if err := tx.QueryRow(ctx, q, task.JobID, task.ClaimToken).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return contracts.ErrReplyInputPolicyChanged
		}
	}
	if err := checkReplyPlanMaterials(ctx, tx, task); err != nil {
		return err
	}
	if len(shared) > 0 {
		allowed, err := r.replyMemory.ValidateDeliveryReads(ctx, tx, memory.DeliveryScope{
			BotID: task.BotID, Kind: task.Kind, TargetID: task.TargetID, ConversationID: task.ConversationID,
			InboundMessageID: task.Message.RowID,
		}, shared)
		if err != nil || !allowed {
			return errors.Join(memory.ErrReadChanged, err)
		}
	}
	return write()
}

func checkReplyPlanMaterials(ctx context.Context, tx *db.Tx, task domain.Task) error {
	plan := task.ReplyPlan
	if plan == nil || (plan.DigestID == "" && plan.Binding == nil && len(plan.TaskMaterials)+len(plan.HistoryMaterials)+len(plan.MemorySubjects) == 0) {
		return nil
	}
	if _, err := tx.Exec(ctx, contracts.LockInteractionSQL, task.ConversationID); err != nil {
		return err
	}
	if len(plan.MemorySubjects) > 0 {
		if err := checkReplySubjects(ctx, tx, task); err != nil {
			return err
		}
	}
	if plan.DigestID != "" {
		var valid bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_digests d JOIN conversations c ON c.id=d.conversation_id
 WHERE d.id=$1 AND d.revision=$2 AND d.speaker_id=$3 AND d.bot_id=$4 AND d.conversation_id=$5 AND `+conversation.DigestValidSQL+` FOR SHARE OF d)`, plan.DigestID, plan.DigestRevision, task.Message.SenderID, task.BotID, task.ConversationID).Scan(&valid)
		if err != nil || !valid {
			return errors.Join(contracts.ErrReplyInputPolicyChanged, err)
		}
	}
	if plan.DigestID == "" && plan.Binding == nil && len(plan.TaskMaterials)+len(plan.HistoryMaterials) == 0 {
		return nil
	}
	if plan.Binding != nil {
		var valid bool
		b := plan.Binding
		err := tx.QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM intent_interactions i JOIN intent_interaction_turns t
 ON t.interaction_id=i.id AND t.source_message_id=i.current_source_message_id
 WHERE i.id=$1 AND i.version=$2 AND i.state='open' AND i.conversation_id=$3 AND i.owner_sender_id=$4
 AND t.source_message_id=$5 AND t.state='claimed' AND t.claim_job_id=$6
 AND EXISTS(SELECT 1 FROM (`+contracts.InteractionReceiptSQL+`) receipt WHERE receipt.source_message_id=t.source_message_id AND receipt.reply_message_id=$7)
 )`, b.InteractionID, b.Version+1, task.ConversationID, task.Message.SenderID, b.SourceRowID, task.JobID, b.ReplyRowID).Scan(&valid)
		if err != nil {
			return err
		}
		if !valid {
			return contracts.ErrReplyInputPolicyChanged
		}
	}
	materials, err := json.Marshal(slices.Concat(plan.TaskMaterials, plan.HistoryMaterials))
	if err != nil {
		return err
	}
	var allowed bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (
 SELECT 1 FROM conversations c JOIN messages trigger ON trigger.conversation_id=c.id AND trigger.bot_id=c.bot_id
 JOIN message_jobs j ON j.incoming_message_id=trigger.id AND j.id=$1 AND j.claim_token=$2 AND j.status='processing'
  AND NOT j.source_recalled AND j.lease_expires_at>clock_timestamp()
 JOIN LATERAL (SELECT enabled,store_messages,allow_history_read,reply_mode,version,scope_id,updated_at
   FROM scope_policies WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id)
   ORDER BY scope_id DESC LIMIT 1) p ON p.enabled AND p.store_messages AND p.allow_history_read
 WHERE c.id=$3 AND c.bot_id=$4 AND c.kind=$5 AND c.target_id=$6 AND trigger.id=$7 AND trigger.sender_id=$8
  AND p.reply_mode='intent_based' AND p.updated_at<=trigger.created_at AND p.version=$9 AND (p.scope_id<>0 OR p.version=$10)
  AND NOT EXISTS(
   SELECT 1 FROM jsonb_to_recordset(COALESCE(NULLIF($11::jsonb,'null'::jsonb),'[]'::jsonb)) proof("RowID" bigint,"MessageID" bigint,"SenderID" bigint,"Role" text)
   WHERE NOT EXISTS(
     SELECT 1 FROM messages m WHERE m.id=proof."RowID" AND m.id<trigger.id AND m.created_at<=trigger.created_at
      AND m.conversation_id=c.id AND m.bot_id=c.bot_id AND m.control_kind=''
      AND `+replyHistoryRetainedSQL+`
      AND m.platform_message_id=proof."MessageID" AND m.sender_id=proof."SenderID"
      AND (m.sender_id IN(trigger.sender_id,c.bot_id) OR $12 AND c.kind='group' AND m.direction='incoming' AND proof."Role"='partial_answer'
       OR proof."Role"='topic_background' AND c.kind='group' AND m.direction='incoming' AND m.platform_message_id=ANY($13::bigint[])
 OR proof."Role"='quoted_message' AND
       EXISTS (SELECT 1 FROM jsonb_array_elements(trigger.segments) seg WHERE seg->>'type'='reply'
        AND seg#>>'{data,id}'=m.platform_message_id::text))
      AND (m.direction='incoming' OR m.sent_status='sent')
      AND NOT EXISTS(SELECT 1 FROM message_jobs src WHERE src.incoming_message_id=m.id AND src.source_recalled)
      AND (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM group_source_recalls x WHERE x.bot_id=c.bot_id AND x.group_id=c.target_id
       AND x.platform_message_id=m.platform_message_id AND x.sender_id=m.sender_id))
      AND (c.kind<>'private' OR NOT EXISTS(SELECT 1 FROM private_source_recalls x WHERE x.bot_id=c.bot_id AND x.peer_id=c.target_id
       AND x.platform_message_id=m.platform_message_id))
      AND NOT EXISTS(SELECT 1 FROM messages duplicate WHERE duplicate.conversation_id=c.id
       AND duplicate.bot_id=c.bot_id AND duplicate.platform_message_id=m.platform_message_id AND duplicate.id<>m.id)
   )
  )
 )`, task.JobID, task.ClaimToken, task.ConversationID, task.BotID, task.Kind, task.TargetID, task.Message.RowID,
		task.Message.SenderID, plan.PolicyVersion, plan.TemplateVersion, string(materials), plan.Participation == domain.ParticipationOptional, plan.TopicEvidence).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return contracts.ErrReplyInputPolicyChanged
	}
	return nil
}

func checkReplySubjects(ctx context.Context, tx *db.Tx, task domain.Task) error {
	plan := task.ReplyPlan
	subjects, err := json.Marshal(plan.MemorySubjects)
	if err != nil {
		return err
	}
	var valid bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(
  SELECT 1 FROM conversations c
  JOIN message_jobs j ON j.id=$1 AND j.claim_token=$2 AND j.status='processing'
    AND NOT j.source_recalled AND j.lease_expires_at>clock_timestamp()
  JOIN messages current ON current.id=j.incoming_message_id AND current.conversation_id=c.id AND current.bot_id=c.bot_id
  JOIN LATERAL (SELECT enabled,store_messages,allow_history_read,reply_mode,version,scope_id
    FROM scope_policies WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id)
    ORDER BY scope_id DESC LIMIT 1) p ON p.enabled AND p.store_messages AND p.reply_mode='intent_based'
  WHERE c.id=$3 AND c.bot_id=$4 AND c.kind=$5 AND c.target_id=$6
   AND current.id=$7 AND current.sender_id=$8 AND p.version=$9 AND (p.scope_id<>0 OR p.version=$10)
   AND NOT EXISTS(
    SELECT 1 FROM jsonb_to_recordset($11::jsonb) proof("UserID" bigint,"EvidenceRowID" bigint,"EvidenceMessageID" bigint,
      "EvidenceTriggerRowID" bigint,"EvidenceTriggerMessageID" bigint,"EvidenceKind" text,"OriginalEvidenceKind" text)
    WHERE NOT EXISTS(
      SELECT 1 FROM messages source JOIN messages evidence ON evidence.id=proof."EvidenceRowID"
      WHERE source.id=proof."EvidenceTriggerRowID" AND source.platform_message_id=proof."EvidenceTriggerMessageID"
       AND evidence.platform_message_id=proof."EvidenceMessageID" AND source.sender_id=current.sender_id
       AND source.bot_id=c.bot_id AND evidence.bot_id=c.bot_id AND source.conversation_id=c.id AND evidence.conversation_id=c.id
       AND source.control_kind='' AND evidence.control_kind='' AND source.direction='incoming' AND evidence.direction='incoming'
       AND ((source.id=current.id AND proof."EvidenceKind"<>'continuation')
         OR (p.allow_history_read AND (source.id<current.id AND proof."EvidenceKind"='continuation'
            OR source.id>current.id AND EXISTS(SELECT 1 FROM message_jobs member
              WHERE member.incoming_message_id=source.id AND NOT member.source_recalled
                AND member.reply_input_state @> jsonb_build_object('merged_into',j.id)))))
       AND (proof."OriginalEvidenceKind"='self' AND evidence.id=source.id AND proof."UserID"=current.sender_id
        OR proof."OriginalEvidenceKind"='mention' AND evidence.id=source.id AND EXISTS(
          SELECT 1 FROM jsonb_array_elements(source.segments) seg
          WHERE seg->>'type'='at' AND seg#>>'{data,qq}'=proof."UserID"::text)
        OR proof."OriginalEvidenceKind"='quote' AND p.allow_history_read AND evidence.id<source.id
          AND evidence.created_at<=source.created_at AND evidence.sender_id=proof."UserID" AND EXISTS(
          SELECT 1 FROM jsonb_array_elements(source.segments) seg
          WHERE seg->>'type'='reply' AND seg#>>'{data,id}'=evidence.platform_message_id::text))
       AND NOT EXISTS (SELECT 1 FROM messages duplicate WHERE duplicate.conversation_id=c.id AND duplicate.bot_id=c.bot_id
         AND duplicate.platform_message_id IN (source.platform_message_id,evidence.platform_message_id)
         AND duplicate.id NOT IN (source.id,evidence.id))
       AND NOT EXISTS (SELECT 1 FROM message_jobs recalled WHERE recalled.incoming_message_id IN (source.id,evidence.id) AND recalled.source_recalled)
       AND (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM group_source_recalls recalled
         WHERE recalled.bot_id=c.bot_id AND recalled.group_id=c.target_id
         AND ((recalled.platform_message_id=source.platform_message_id AND recalled.sender_id=source.sender_id)
           OR (recalled.platform_message_id=evidence.platform_message_id AND recalled.sender_id=evidence.sender_id))))
       AND (c.kind<>'private' OR NOT EXISTS(SELECT 1 FROM private_source_recalls recalled
         WHERE recalled.bot_id=c.bot_id AND recalled.peer_id=c.target_id
         AND recalled.platform_message_id IN (source.platform_message_id,evidence.platform_message_id)))
    )
   )
 )`, task.JobID, task.ClaimToken, task.ConversationID, task.BotID, task.Kind, task.TargetID, task.Message.RowID,
		task.Message.SenderID, plan.PolicyVersion, plan.TemplateVersion, string(subjects)).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return contracts.ErrReplyInputPolicyChanged
	}
	return nil
}
