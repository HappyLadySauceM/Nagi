package infrastructure

import (
	"context"
	"database/sql"
	"errors"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
)

var ErrParticipationReplaySourceUnavailable = errors.New("intent: participation replay source unavailable")

// WithParticipationReplaySource checks every frozen source under the same
// conversation and policy locks used by group source recall.
// WithParticipationReplaySource 在群来源撤回使用的会话锁和作用域锁内核验全部冻结来源。
func (r *DecisionsRepo) WithParticipationReplaySource(ctx context.Context, in domain.Input, use func([]ob.Segment) error) error {
	task, freeze := in.Task, in.FrozenParticipation
	if freeze == nil || task.Kind != "group" && task.Kind != "private" ||
		task.Kind == "private" && task.TargetID != task.Message.SenderID {
		return ErrParticipationReplaySourceUnavailable
	}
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
 WHERE id=$1 AND bot_id=$2 AND kind=$3 AND target_id=$4 FOR SHARE`, task.ConversationID, task.BotID, task.Kind, task.TargetID).Scan(&conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrParticipationReplaySourceUnavailable
	}
	if err != nil {
		return err
	}
	var authorized bool
	err = tx.QueryRow(ctx, `SELECT COALESCE((SELECT enabled AND store_messages AND reply_mode='intent_based' AND updated_at<=$5
 AND (NOT $3 OR (allow_history_read AND version=$4))
 FROM scope_policies WHERE bot_id=$1 AND scope_type=$6 AND scope_id IN (0,$2)
 ORDER BY scope_id DESC LIMIT 1), false)`, task.BotID, task.TargetID, in.Policy.AllowHistoryRead,
		max(in.Policy.Version, in.Policy.TemplateVersion), in.Now, task.Kind).Scan(&authorized)
	if err != nil {
		return err
	}
	if !authorized {
		return ErrParticipationReplaySourceUnavailable
	}
	rowIDs := make([]int64, 0, len(freeze.Messages))
	for _, message := range freeze.Messages {
		rowIDs = append(rowIDs, message.RowID)
	}
	rows, err := tx.Query(ctx, `SELECT m.id,COALESCE(m.platform_message_id,0),m.sender_id,
 CASE WHEN m.id=$5 AND $6 THEN m.segments ELSE '[]'::jsonb END
 FROM messages m WHERE m.id=ANY($1) AND m.conversation_id=$2 AND m.bot_id=$3 AND m.control_kind=''
 AND (m.direction='incoming' OR (m.direction='outgoing' AND m.sent_status='sent'))
 AND ($7 <> 'group' OR NOT EXISTS (SELECT 1 FROM group_source_recalls g WHERE g.bot_id=m.bot_id AND g.group_id=$4
   AND g.sender_id=m.sender_id AND g.platform_message_id=m.platform_message_id))
 AND ($7 <> 'private' OR NOT EXISTS (SELECT 1 FROM private_source_recalls p WHERE p.bot_id=m.bot_id AND p.peer_id=$4
   AND p.platform_message_id=m.platform_message_id))
 AND NOT EXISTS (SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=m.id AND j.source_recalled)
 FOR SHARE OF m`, rowIDs, conversationID, task.BotID, task.TargetID, task.Message.RowID, len(freeze.Images) != 0, task.Kind)
	if err != nil {
		return err
	}
	defer rows.Close()
	type identity struct{ platform, sender int64 }
	present := make(map[int64]identity, len(rowIDs))
	var trigger []byte
	for rows.Next() {
		var id int64
		var key identity
		var payload []byte
		if err := rows.Scan(&id, &key.platform, &key.sender, &payload); err != nil {
			return err
		}
		present[id] = key
		if id == task.Message.RowID {
			trigger = payload
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if len(present) != len(rowIDs) || present[task.Message.RowID].sender != task.Message.SenderID {
		return ErrParticipationReplaySourceUnavailable
	}
	for _, message := range freeze.Messages {
		key := present[message.RowID]
		if key.sender != message.SenderID || message.PlatformMessageID != 0 && key.platform != message.PlatformMessageID {
			return ErrParticipationReplaySourceUnavailable
		}
	}
	var segments []ob.Segment
	if len(freeze.Images) != 0 {
		segments, err = ob.SegmentsFromWire(trigger)
		if err != nil {
			return err
		}
	}
	return use(segments)
}
