package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

func (r *DecisionsRepo) StartReplyInputCheck(ctx context.Context, task domain.Task) (bool, error) {
	_, err := r.pool.Exec(ctx, `UPDATE message_jobs j SET reply_input_state=(CASE
 WHEN $8 AND p.allow_history_read AND p.updated_at<=m.created_at THEN jsonb_build_object(
  'checked_through',m.id,'policy_instance',p.send_permit_instance,'policy_version',p.version,
  'closed',false,'reply_path','','members','[]'::jsonb)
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

func (r *DecisionsRepo) ReplyInputState(ctx context.Context, task domain.Task) ([]domain.Message, domain.ReplyPath, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback(ctx)
	var authorized bool
	err = tx.QueryRow(ctx, contracts.ReplyInputPolicySQL, task.JobID).Scan(&authorized)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, "", err
	}
	if !authorized {
		return nil, "", contracts.ErrReplyInputPolicyChanged
	}
	var path domain.ReplyPath
	if err := tx.QueryRow(ctx, `SELECT reply_input_state->>'reply_path' FROM message_jobs WHERE id=$1`, task.JobID).Scan(&path); err != nil {
		return nil, "", err
	}
	rows, err := tx.Query(ctx, `SELECT m.id,m.platform_message_id,m.sender_id,m.text_content,m.segments,m.created_at
 FROM message_jobs origin CROSS JOIN LATERAL jsonb_array_elements_text(origin.reply_input_state->'members') member
 JOIN message_jobs j ON j.id=member.value::bigint AND j.reply_input_state @> jsonb_build_object('merged_into',origin.id)
 JOIN messages m ON m.id=j.incoming_message_id WHERE origin.id=$1 ORDER BY m.id`, task.JobID)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var accepted []domain.Message
	for rows.Next() {
		var m domain.Message
		var segments []byte
		if err := rows.Scan(&m.RowID, &m.MessageID, &m.SenderID, &m.Text, &segments, &m.CreatedAt); err != nil {
			return nil, "", err
		}
		m.Segments, err = ob.SegmentsFromWire(segments)
		if err != nil {
			return nil, "", err
		}
		accepted = append(accepted, m)
	}
	return accepted, path, rows.Err()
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
		_, err = tx.Exec(ctx, `UPDATE message_jobs SET reply_input_state=(reply_input_state - 'awaiting_job') || jsonb_build_object(
 'checked_through',$2::bigint,'closed',NOT $3 OR jsonb_array_length(reply_input_state->'members')>=3,
 'reply_path',CASE WHEN $3 AND $4<>'' THEN $4 ELSE reply_input_state->>'reply_path' END,
 'members_pending',$3 OR COALESCE((reply_input_state->>'members_pending')::boolean,false),
 'members',CASE WHEN $3 THEN reply_input_state->'members'||jsonb_build_array($5::bigint) ELSE reply_input_state->'members' END)
 || CASE WHEN status='pending' THEN jsonb_build_object('awaiting_job',$5::bigint) ELSE '{}'::jsonb END
 WHERE id=$1`, origin, task.Message.RowID, added, decision.Path, task.JobID)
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
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := scope.LockPolicies(ctx, tx, false, scope.PolicyLockKey{BotID: task.BotID, Kind: task.Kind}); err != nil {
		return err
	}
	var conversation string
	if err := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE id=$1 AND bot_id=$2 AND kind='group' AND target_id=$3 FOR SHARE`,
		task.ConversationID, task.BotID, task.TargetID).Scan(&conversation); err != nil {
		return err
	}
	var allowed bool
	q := `SELECT COALESCE((` + contracts.ReplyInputPolicySQL + `),false) AND EXISTS(SELECT 1 FROM message_jobs WHERE id=$1 AND claim_token=$2 AND status='processing' AND NOT source_recalled AND lease_expires_at>clock_timestamp())`
	if err := tx.QueryRow(ctx, q, task.JobID, task.ClaimToken).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return contracts.ErrReplyInputPolicyChanged
	}
	return write()
}
