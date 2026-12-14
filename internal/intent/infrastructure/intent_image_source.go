package infrastructure

import (
	"context"
	"database/sql"
	"errors"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
)

// WithIntentImageSource binds current image disclosure to its retained incoming message and policy.
// WithIntentImageSource 将当前图片披露绑定到所留存的入站消息及其策略。
func (r *DecisionsRepo) WithIntentImageSource(ctx context.Context, in domain.Input, use func([]ob.Segment) error) error {
	task := in.Task
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := scope.LockPolicies(ctx, tx, false, scope.PolicyLockKey{BotID: task.BotID, Kind: task.Kind}); err != nil {
		return err
	}
	var conversationID string
	err = tx.QueryRow(ctx, `SELECT id FROM conversations
 WHERE id=$1 AND bot_id=$2 AND kind=$3 AND target_id=$4 FOR SHARE`,
		task.ConversationID, task.BotID, task.Kind, task.TargetID).Scan(&conversationID)
	if err != nil {
		return err
	}
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT m.segments FROM messages m
 WHERE m.id=$1 AND m.conversation_id=$2 AND m.bot_id=$3 AND m.direction='incoming' AND m.control_kind=''
 AND m.sender_id=$4 AND COALESCE(m.platform_message_id,0)=$5
 AND ($6<>'private' OR $4=$7)
 AND NOT EXISTS (SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=m.id AND j.source_recalled)
 AND COALESCE((SELECT enabled AND store_messages AND reply_mode='intent_based'
  FROM scope_policies WHERE bot_id=$3 AND scope_type=$6 AND scope_id IN(0,$7)
  ORDER BY scope_id DESC LIMIT 1),false)
 AND ($6<>'group' OR NOT EXISTS (SELECT 1 FROM group_source_recalls g
  WHERE g.bot_id=$3 AND g.group_id=$7 AND g.sender_id=$4 AND g.platform_message_id=$5))
 AND ($6<>'private' OR NOT EXISTS (SELECT 1 FROM private_source_recalls p
  WHERE p.bot_id=$3 AND p.peer_id=$7 AND p.platform_message_id=$5))
 FOR SHARE OF m`, task.Message.RowID, conversationID, task.BotID, task.Message.SenderID,
		task.Message.MessageID, task.Kind, task.TargetID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrParticipationReplaySourceUnavailable
	}
	if err != nil {
		return err
	}
	segments, err := ob.SegmentsFromWire(raw)
	if err != nil {
		return err
	}
	return use(segments)
}
