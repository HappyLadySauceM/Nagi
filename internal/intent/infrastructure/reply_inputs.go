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
)

func (r *DecisionsRepo) StartReplyInputCheck(ctx context.Context, task domain.Task) (bool, error) {
	_, err := r.pool.Exec(ctx, `UPDATE message_jobs j SET reply_input_state=jsonb_build_object(
  'checked_through',m.id,'policy_instance',p.send_permit_instance,'policy_version',p.version,
  'closed',false,'reply_path','','members','[]'::jsonb)
 FROM messages m
 JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
 JOIN LATERAL (
  SELECT enabled,store_messages,allow_history_read,reply_mode,send_permit_instance,version,updated_at FROM scope_policies
  WHERE bot_id=c.bot_id AND scope_type='group' AND scope_id IN(c.target_id,0) ORDER BY scope_id DESC LIMIT 1
 ) p ON p.enabled AND p.store_messages AND p.allow_history_read AND p.reply_mode='intent_based' AND p.updated_at<=m.created_at
 WHERE j.id=$1 AND j.incoming_message_id=m.id AND j.claim_token=$2::uuid AND j.status='processing' AND NOT j.source_recalled AND j.lease_expires_at>clock_timestamp()
   AND c.id=$3 AND c.bot_id=$4 AND c.kind='group' AND c.target_id=$5 AND m.id=$6 AND m.sender_id=$7
   AND m.direction='incoming' AND m.control_kind=''
 AND j.reply_input_state='{}'::jsonb`, task.JobID, task.ClaimToken, task.ConversationID, task.BotID, task.TargetID, task.Message.RowID, task.Message.SenderID)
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

func (r *DecisionsRepo) CommitReplyInput(ctx context.Context, task domain.Task, candidate contracts.ReplyInputCandidate, accept bool, path domain.ReplyPath) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := scope.LockPolicies(ctx, tx, false, scope.PolicyLockKey{BotID: task.BotID, Kind: task.Kind}); err != nil {
		return false, err
	}
	var id string
	if err := tx.QueryRow(ctx, `SELECT id FROM conversations WHERE id=$1 AND bot_id=$2 AND kind='group' AND target_id=$3 FOR UPDATE`, task.ConversationID, task.BotID, task.TargetID).Scan(&id); err != nil {
		return false, err
	}
	var job int64
	if err := tx.QueryRow(ctx, `SELECT id FROM message_jobs WHERE id=$1 AND claim_token=$2 AND status='processing'
 AND NOT delivery_continuation AND NOT source_recalled AND lease_expires_at>clock_timestamp() FOR UPDATE`, task.JobID, task.ClaimToken).Scan(&job); err != nil {
		return false, err
	}
	var authorized bool
	if err := tx.QueryRow(ctx, contracts.ReplyInputPolicySQL, task.JobID).Scan(&authorized); err != nil {
		return false, err
	}
	if !authorized {
		return false, contracts.ErrReplyInputPolicyChanged
	}
	observed, err := nextReplyInput(ctx, tx, task.JobID)
	if err != nil || observed.JobID != candidate.JobID || observed.Message.RowID != candidate.Message.RowID {
		return false, err
	}
	if accept {
		moved, err := tx.Exec(ctx, `UPDATE message_jobs SET updated_at=clock_timestamp(),
 reply_input_state=reply_input_state||jsonb_build_object('merged_into',$2::bigint) WHERE id=$1 AND status='pending' AND NOT delivery_continuation
 AND NOT (reply_input_state ? 'merged_into')`, candidate.JobID, job)
		if err != nil || moved.RowsAffected() != 1 {
			return false, err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE message_jobs SET reply_input_state=reply_input_state || jsonb_build_object(
 'checked_through',$2::bigint,
 'closed',NOT $3 OR jsonb_array_length(reply_input_state->'members')>=3,
 'reply_path',CASE WHEN $3 THEN $4 ELSE reply_input_state->>'reply_path' END,
 'members_pending',$3 OR COALESCE((reply_input_state->>'members_pending')::boolean,false),
 'members',CASE WHEN $3 THEN reply_input_state->'members'||jsonb_build_array($5::bigint) ELSE reply_input_state->'members' END)
 WHERE id=$1`, job, candidate.Message.RowID, accept, path, candidate.JobID)
	if err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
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
