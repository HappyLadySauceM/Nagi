package infrastructure

import (
	"context"
	"database/sql"
	"errors"

	ordering "github.com/HappyLadySauceM/Nagi/internal/conversation/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
)

// RecallGroupSource serializes withdrawal with ingest, claim, sending and receipt projection.
// RecallGroupSource 让来源撤回与入站、认领、发送提交和回执投影按同一个顺序执行。
func (r *Repo) RecallGroupSource(ctx context.Context, in domain.GroupRecall) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := scope.LockPolicies(ctx, tx, false, scope.PolicyLockKey{BotID: in.BotID, Kind: "group"}); err != nil {
		return err
	}
	var allowUnseen bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT enabled AND store_messages FROM scope_policies
 WHERE bot_id=$1 AND scope_type='group' AND scope_id IN (0,$2) ORDER BY scope_id DESC LIMIT 1),false)`,
		in.BotID, in.GroupID).Scan(&allowUnseen); err != nil {
		return err
	}
	if allowUnseen {
		if _, err := tx.Exec(ctx, `INSERT INTO bot_accounts(bot_id) VALUES ($1) ON CONFLICT (bot_id) DO NOTHING`, in.BotID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO conversations(id,bot_id,kind,target_id,last_message_at)
 VALUES(gen_random_uuid(),$1,'group',$2,$3) ON CONFLICT (bot_id,kind,target_id) DO NOTHING`,
			in.BotID, in.GroupID, in.ReceivedAt); err != nil {
			return err
		}
	}
	var conversation string
	err = tx.QueryRow(ctx, `SELECT id FROM conversations WHERE bot_id=$1 AND kind='group' AND target_id=$2 FOR UPDATE`, in.BotID, in.GroupID).Scan(&conversation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var source, sender int64
	err = tx.QueryRow(ctx, `SELECT id,sender_id FROM messages WHERE conversation_id=$1 AND bot_id=$2
 AND direction='incoming' AND platform_message_id=$3
 AND NOT EXISTS(SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=messages.id AND j.last_error_code='archive_only')`, conversation, in.BotID, in.PlatformMessageID).Scan(&source, &sender)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if !allowUnseen {
			return nil
		}
	case err != nil:
		return err
	case sender != in.SenderID:
		return nil
	}
	result, err := tx.Exec(ctx, `INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id,received_at)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (bot_id,group_id,platform_message_id,sender_id) DO NOTHING`,
		in.BotID, in.GroupID, in.PlatformMessageID, in.SenderID, in.OperatorID, in.ReceivedAt)
	if err != nil {
		return err
	}
	if result.RowsAffected() > 0 && source > 0 {
		if _, err := tx.Exec(ctx, intent.LockInteractionSQL, conversation); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, recallSourceSQL, conversation, source, in.SenderID, in.OperatorID, in.ReceivedAt, ordering.SourceRecalled); err != nil {
			return err
		}
		if r.sourceRecallMemory != nil {
			if err := r.sourceRecallMemory.AfterSourceRecall(ctx, tx, in.BotID, source); err != nil {
				return err
			}
		}
	}
	if result.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, recallAuditRevisionSQL, in.BotID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// RecallPrivateSource fences withdrawing the peer's stored inbound message against delivery.
// RecallPrivateSource 将私聊对端已存入站消息的撤回与发送提交串行化。
func (r *Repo) RecallPrivateSource(ctx context.Context, in domain.PrivateRecall) error {
	if in.BotID <= 0 || in.PeerID <= 0 || in.BotID == in.PeerID || in.PlatformMessageID == 0 {
		return nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := scope.LockPolicies(ctx, tx, false, scope.PolicyLockKey{BotID: in.BotID, Kind: "private"}); err != nil {
		return err
	}
	var allowUnseen bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT enabled AND store_messages FROM scope_policies
 WHERE bot_id=$1 AND scope_type='private' AND scope_id IN (0,$2) ORDER BY scope_id DESC LIMIT 1),false)`,
		in.BotID, in.PeerID).Scan(&allowUnseen); err != nil {
		return err
	}
	if allowUnseen {
		if _, err := tx.Exec(ctx, `INSERT INTO bot_accounts(bot_id) VALUES ($1) ON CONFLICT (bot_id) DO NOTHING`, in.BotID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO conversations(id,bot_id,kind,target_id,last_message_at)
 VALUES(gen_random_uuid(),$1,'private',$2,$3) ON CONFLICT (bot_id,kind,target_id) DO NOTHING`,
			in.BotID, in.PeerID, in.ReceivedAt); err != nil {
			return err
		}
	}
	var conversation string
	err = tx.QueryRow(ctx, `SELECT id FROM conversations
 WHERE bot_id=$1 AND kind='private' AND target_id=$2 FOR UPDATE`, in.BotID, in.PeerID).Scan(&conversation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var source int64
	var alreadyRecalled bool
	err = tx.QueryRow(ctx, `SELECT m.id,j.source_recalled FROM messages m
 JOIN message_jobs j ON j.incoming_message_id=m.id AND j.source_kind='incoming'
 WHERE m.conversation_id=$1 AND m.bot_id=$2 AND m.direction='incoming' AND m.sender_id=$3
  AND m.platform_message_id=$4 AND m.control_kind=''
  AND COALESCE(j.last_error_code,'')<>'archive_only'`, conversation, in.BotID, in.PeerID, in.PlatformMessageID).Scan(&source, &alreadyRecalled)
	if errors.Is(err, sql.ErrNoRows) {
		if !allowUnseen {
			return nil
		}
		result, err := tx.Exec(ctx, `INSERT INTO private_source_recalls(bot_id,peer_id,platform_message_id,received_at)
 VALUES($1,$2,$3,$4) ON CONFLICT (bot_id,peer_id,platform_message_id) DO NOTHING`,
			in.BotID, in.PeerID, in.PlatformMessageID, in.ReceivedAt)
		if err != nil {
			return err
		}
		if result.RowsAffected() > 0 {
			if _, err := tx.Exec(ctx, recallAuditRevisionSQL, in.BotID); err != nil {
				return err
			}
		}
		return tx.Commit(ctx)
	}
	if err != nil || alreadyRecalled {
		return err
	}
	if _, err := tx.Exec(ctx, intent.LockInteractionSQL, conversation); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, recallSourceSQL, conversation, source, in.PeerID, in.PeerID, in.ReceivedAt, ordering.SourceRecalled); err != nil {
		return err
	}
	if r.sourceRecallMemory != nil {
		if err := r.sourceRecallMemory.AfterSourceRecall(ctx, tx, in.BotID, source); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, recallAuditRevisionSQL, in.BotID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// recallAuditRevisionSQL invalidates cached source projections without removing decisions.
// recallAuditRevisionSQL 使已缓存的来源投影失效，并保留原决策。
const recallAuditRevisionSQL = `WITH changed AS (
 INSERT INTO intent_stream_heads(bot_id,position,retained_after,retention_revision) VALUES($1,0,0,1)
 ON CONFLICT(bot_id) DO UPDATE SET retention_revision=intent_stream_heads.retention_revision+1 RETURNING bot_id
) SELECT pg_notify('intent_live',bot_id::text) FROM changed`

// In-flight jobs keep their lease so a platform call already started can settle.
// 在途任务保留其租约，让已开始的平台调用仍可按回执结算。
const recallSourceSQL = `WITH bound_turn AS MATERIALIZED (
 SELECT t.id AS turn_id,i.id,t.claim_job_id FROM intent_interactions i
 JOIN intent_interaction_turns t ON t.interaction_id=i.id AND t.source_message_id=i.current_source_message_id
 WHERE i.conversation_id=$1 AND i.owner_sender_id=$3 AND i.state='open' AND i.current_source_message_id=$2
  AND t.state IN ('open','collecting','claimed','frozen') FOR UPDATE OF t
), closed_turn AS (
 UPDATE intent_interaction_turns t SET state='closed',claim_job_id=NULL,claim_anchor=NULL,transitions=t.transitions||
 jsonb_build_array(jsonb_build_object('Previous',t.state,'State','closed','Reason',$6::text,'MessageRowID',$2::bigint,
 'OperatorID',$4::bigint,'At',$5::timestamptz))
 FROM bound_turn b WHERE t.id=b.turn_id RETURNING b.id,b.claim_job_id
), closed_interaction AS (
 UPDATE intent_interactions i SET state='closed',version=version+1 FROM closed_turn t WHERE i.id=t.id
), source_job AS (
 SELECT id,reply_input_state FROM message_jobs WHERE incoming_message_id=$2 AND source_kind='incoming'
), affected AS (
 SELECT id FROM source_job UNION SELECT claim_job_id FROM closed_turn WHERE claim_job_id IS NOT NULL
 UNION SELECT o.focus_claim_job_id FROM source_job s JOIN agent_outbound_messages o ON o.job_id=s.id
 WHERE o.conversation_id=$1 AND o.target_kind='group' AND o.status='sent' AND o.focus_claim_job_id IS NOT NULL
  AND o.focus_consumed_by IS NULL AND NOT EXISTS(SELECT 1 FROM intent_interaction_turns t WHERE t.source_message_id=$2)
 UNION SELECT j.id FROM source_job s JOIN message_jobs j ON s.reply_input_state @> jsonb_build_object('merged_into',j.id)
  AND j.reply_input_state @> '{"members_pending":true}' AND j.reply_input_state->'members' @> jsonb_build_array(s.id)
), stopped_route AS (
 UPDATE group_topic_routes SET status='unavailable',claim_token=NULL,lease_expires_at=NULL
 WHERE id=$2 AND conversation_id=$1 AND status IN ('pending','routing')
), marked AS (
 UPDATE message_jobs j SET source_recalled=true,status=CASE WHEN j.status='pending' AND NOT EXISTS(
  SELECT 1 FROM agent_outbound_messages o WHERE o.job_id=j.id AND o.status='sending')
  THEN 'cancelled' ELSE j.status END,
 last_error_code=CASE WHEN j.status='pending' THEN $6 ELSE j.last_error_code END,updated_at=clock_timestamp()
 FROM affected a WHERE j.id=a.id AND NOT j.source_recalled AND (j.status IN ('pending','processing')
  OR EXISTS (SELECT 1 FROM source_job s WHERE s.id=j.id)) RETURNING j.id
), cancelled_delivery AS (
 UPDATE agent_outbound_messages o SET status='cancelled',error_code=$6,updated_at=clock_timestamp()
 FROM marked j WHERE o.job_id=j.id AND o.status='prepared' RETURNING o.job_id,o.charge_chars
), cancelled_refunded AS (
 UPDATE agent_outbound_messages o SET error_code=$6,updated_at=clock_timestamp()
 FROM marked j WHERE o.job_id=j.id AND o.status='cancelled' AND o.error_code='lease_recovered'
), refund AS (
 SELECT job_id,count(*) AS messages,sum(charge_chars) AS chars FROM cancelled_delivery GROUP BY job_id
)
UPDATE agent_run_budgets b SET reserved_messages=GREATEST(0,b.reserved_messages-r.messages),
 reserved_chars=GREATEST(0,b.reserved_chars-r.chars),updated_at=clock_timestamp()
FROM refund r WHERE b.job_id=r.job_id`
