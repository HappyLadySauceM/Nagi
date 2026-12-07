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
			if err := r.sourceRecallMemory.AfterGroupSourceRecall(ctx, tx, in.BotID, source); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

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
), waiting_round AS (
 SELECT r.origin_job_id AS job_id FROM intent_requests r
 JOIN message_jobs j ON j.id=r.origin_job_id
 JOIN messages input ON input.id=j.incoming_message_id AND input.sender_id=$3 AND input.conversation_id=$1
 JOIN conversations c ON c.id=input.conversation_id AND c.bot_id=input.bot_id
 WHERE r.conversation_id=c.id AND r.bot_id=c.bot_id AND r.scope_type='group' AND r.scope_id=c.target_id AND r.origin_sender_id=$3
   AND r.state IN ('open','done') AND EXISTS(SELECT 1 FROM closed_turn)
   AND EXISTS(SELECT 1 FROM (` + intent.InteractionReceiptSQL + `) receipt
    JOIN messages h ON h.id=receipt.reply_message_id AND h.conversation_id=c.id AND h.bot_id=c.bot_id
     AND h.sender_id=c.bot_id AND h.direction='outgoing' AND h.sent_status='sent' AND h.control_kind='' AND h.platform_message_id<>0
    JOIN agent_outbound_messages o ON o.id=h.outbound_id AND o.bot_id=c.bot_id AND o.conversation_id=c.id
     AND o.target_kind='group' AND o.target_id=c.target_id AND o.status='sent' AND o.platform_message_id=h.platform_message_id
    WHERE receipt.source_message_id=$2 AND h.id<input.id AND r.scores->'participation_wait_reply_id'=to_jsonb(h.platform_message_id)
     AND NOT EXISTS(SELECT 1 FROM messages other WHERE other.conversation_id=c.id AND other.bot_id=c.bot_id
       AND other.platform_message_id=h.platform_message_id AND other.id<>h.id))
), cancelled_wait AS (
 UPDATE intent_requests r SET state='cancelled',reason_code=$6,state_version=state_version+1,updated_at=clock_timestamp()
 FROM message_jobs origin WHERE r.origin_job_id=origin.id AND r.conversation_id=$1 AND r.origin_sender_id=$3 AND r.state='open'
  AND (origin.incoming_message_id=$2 OR r.merged_message_ids @> jsonb_build_array($2::bigint)
  OR EXISTS (SELECT 1 FROM waiting_round w WHERE w.job_id=origin.id))
 RETURNING r.origin_job_id
), source_job AS (
 SELECT id,reply_input_state FROM message_jobs WHERE incoming_message_id=$2 AND source_kind='incoming'
), affected AS (
 SELECT r.origin_job_id AS id FROM intent_requests r JOIN message_jobs origin ON origin.id=r.origin_job_id
 WHERE r.conversation_id=$1 AND r.origin_sender_id=$3 AND r.state='done'
  AND (origin.incoming_message_id=$2 OR r.merged_message_ids @> jsonb_build_array($2::bigint)
  OR EXISTS (SELECT 1 FROM waiting_round w WHERE w.job_id=origin.id))
 UNION SELECT id FROM source_job UNION SELECT claim_job_id FROM closed_turn WHERE claim_job_id IS NOT NULL
 UNION SELECT origin_job_id FROM cancelled_wait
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
