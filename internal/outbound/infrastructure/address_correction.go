package infrastructure

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

// replyAddressCorrection runs under the same conversation lock as OneBot ingestion.
// replyAddressCorrection 与 OneBot 入站共用同一把会话锁。
func replyAddressCorrection(ctx context.Context, tx *db.Tx, delivery preparedDelivery) (int64, error) {
	var evidence, bot, sender int64
	var segments []byte
	err := tx.QueryRow(ctx, `SELECT later.id, original.bot_id, original.sender_id, later.segments
 FROM messages original
 JOIN LATERAL (
  SELECT d.decision,d.reason_code,s.input FROM intent_decisions d
  LEFT JOIN intent_decision_snapshots s ON s.decision_id=d.id
  WHERE d.job_id=$1 ORDER BY d.id DESC LIMIT 1
 ) decided ON decided.decision='reply' AND decided.reason_code='scene_directed'
  AND decided.input @> '{"ReviewAddresseeBeforeSend":true}'
 JOIN LATERAL (
  SELECT m.* FROM messages m WHERE m.conversation_id=original.conversation_id AND m.direction='incoming'
   AND m.id>original.id ORDER BY m.id LIMIT 1
 ) later ON later.sender_id=original.sender_id AND later.bot_id=original.bot_id
  AND later.control_kind='' AND later.created_at BETWEEN original.created_at AND original.created_at+interval '3 seconds'
 JOIN message_jobs correction ON correction.incoming_message_id=later.id AND correction.source_kind='incoming'
  AND NOT correction.source_recalled AND correction.status IN ('pending','processing','done')
  AND correction.last_error_code IS DISTINCT FROM 'archive_only'
  AND NOT (correction.reply_input_state ? 'merged_into')
 WHERE original.id=$2 AND original.platform_message_id<>0 AND later.platform_message_id<>0
 AND original.sender_id>0 AND original.sender_id<>original.bot_id
 AND NOT (original.segments @> '[{"type":"at"}]' OR original.segments @> '[{"type":"reply"}]')
 AND NOT EXISTS(SELECT 1 FROM group_topic_inputs i WHERE i.route_id=later.id AND NOT EXISTS(
  SELECT 1 FROM group_topic_inputs source WHERE source.route_id=original.id AND source.topic_id=i.topic_id
 ))
 AND NOT EXISTS(
  SELECT 1 FROM messages next
  WHERE next.conversation_id=original.conversation_id AND next.direction='incoming'
   AND next.sender_id=original.sender_id AND next.id>later.id
   AND next.created_at BETWEEN original.created_at AND original.created_at+interval '3 seconds'
 )
 AND NOT EXISTS(
  SELECT 1 FROM messages preceding JOIN message_jobs j ON j.incoming_message_id=preceding.id
  WHERE preceding.conversation_id=original.conversation_id AND preceding.direction='incoming'
   AND preceding.sender_id=original.sender_id AND preceding.id<original.id
   AND preceding.created_at>=original.created_at-interval '3 seconds'
   AND j.status IN ('pending','processing')
 )
 AND NOT EXISTS(SELECT 1 FROM agent_outbound_messages o WHERE o.job_id=$1 AND
  (o.platform_message_id IS NOT NULL OR o.status IN ('sending','sent','unknown','failed')))
 AND NOT EXISTS(SELECT 1 FROM message_jobs j WHERE j.id=$1 AND
  (j.reply_input_state @> '{"tool_write":true}' OR j.reply_input_state @> '{"members_pending":true}'))`, delivery.job, delivery.input).Scan(&evidence, &bot, &sender, &segments)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	parts, err := ob.SegmentsFromWire(segments)
	if err != nil {
		return 0, err
	}
	var recipient int64
	for _, part := range parts {
		switch part.Type {
		case ob.SegText:
			if strings.TrimSpace(part.Data["text"]) != "" {
				return 0, nil
			}
		case ob.SegAt:
			qq, err := strconv.ParseInt(part.Data["qq"], 10, 64)
			if err != nil || qq <= 0 || qq == bot || qq == sender || recipient != 0 || strconv.FormatInt(qq, 10) != part.Data["qq"] {
				return 0, nil
			}
			recipient = qq
		default:
			return 0, nil
		}
	}
	if recipient == 0 {
		return 0, nil
	}
	return evidence, nil
}

func cancelCorrectedReply(ctx context.Context, tx *db.Tx, job int64, claim string, evidence int64) error {
	res, err := tx.Exec(ctx, `WITH eligible AS (
 SELECT o.id,o.status='prepared' AS reserved FROM agent_outbound_messages o JOIN message_jobs j ON j.id=o.job_id
 WHERE j.id=$1 AND j.claim_token=$2 AND j.lease_expires_at>clock_timestamp()
 AND (o.status='prepared' OR (o.status='cancelled' AND o.error_code='lease_recovered'))
 ), cancelled AS (
 UPDATE agent_outbound_messages o SET status='cancelled',error_code=$3,updated_at=clock_timestamp()
 FROM eligible e WHERE o.id=e.id RETURNING e.reserved,o.charge_chars
 ), refund AS (
 UPDATE agent_run_budgets b SET reserved_messages=b.reserved_messages-r.messages,
  reserved_chars=b.reserved_chars-r.chars,updated_at=clock_timestamp()
 FROM (SELECT count(*) AS messages,sum(charge_chars) AS chars FROM cancelled WHERE reserved) r
 WHERE b.job_id=$1 AND r.messages>0
 )
 UPDATE message_jobs SET status='cancelled',delivery_continuation=false,claim_token=NULL,lease_expires_at=NULL,
  delivery_outcome='blocked',delivery_reason=$3,last_error_code=$3,denied_count=denied_count+1,updated_at=clock_timestamp(),
  reply_input_state=reply_input_state||jsonb_build_object('closed',true,'address_correction_message_id',$4::bigint)
 WHERE id=$1 AND claim_token=$2 AND EXISTS(SELECT 1 FROM cancelled)`, job, claim, domain.GateAddressCorrected, evidence)
	if err != nil {
		return err
	}
	if res.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return nil
}
