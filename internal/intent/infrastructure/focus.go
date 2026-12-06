package infrastructure

import (
	"context"
	"database/sql"
	"time"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
)

// ConfirmedFocus selects one still-open turn from confirmed source-conversation deliveries.
// ConfirmedFocus 从已确认发往原会话的回复中选取唯一仍可承接的回合。
func (r *DecisionsRepo) ConfirmedFocus(ctx context.Context, task intentdomain.Task) (*intentdomain.FocusTurn, error) {
	candidates, err := readFocusCandidates(ctx, r.pool, task, false)
	if err != nil || len(candidates) != 1 {
		return nil, err
	}
	return &candidates[0], nil
}

// ConfirmedFocusCandidates reads at most three eligible, owner-scoped deliveries.
// ConfirmedFocusCandidates 最多读取三个已送达且归属当前用户的候选。
func (r *DecisionsRepo) ConfirmedFocusCandidates(ctx context.Context, task intentdomain.Task) ([]intentdomain.FocusTurn, error) {
	return readFocusCandidates(ctx, r.pool, task, true)
}

type focusQuery interface {
	Query(context.Context, string, ...any) (*sql.Rows, error)
}

func readFocusCandidates(ctx context.Context, reader focusQuery, task intentdomain.Task, includeInvitations bool) ([]intentdomain.FocusTurn, error) {
	rows, err := reader.Query(ctx, `WITH current_input AS (
 SELECT m.*, i.topic_id FROM messages m JOIN conversations c ON c.id=m.conversation_id
 LEFT JOIN group_topic_inputs i ON i.route_id=m.id
 WHERE m.id=$1 AND m.conversation_id=$2 AND m.direction='incoming' AND m.control_kind=''
 AND m.bot_id=$3 AND m.sender_id=$4 AND c.bot_id=$3 AND c.kind='group' AND c.target_id=$5
), latest AS (
 SELECT DISTINCT ON (i.topic_id)
   EXISTS(SELECT 1 FROM group_source_recalls recall WHERE recall.bot_id=src.bot_id AND recall.group_id=$5
     AND recall.platform_message_id=src.platform_message_id AND recall.sender_id=src.sender_id) OR j.source_recalled AS recalled,
   i.topic_id, src.sender_id, src.created_at AS source_at, src.platform_message_id AS source_message_id, o.id AS outbound_id,o.focus_claim_job_id, o.payload->'interaction_focus' AS suggestion, left(src.text_content, 512) AS source_text, sent.id, sent.created_at, sent.platform_message_id, sent.text_content
 FROM current_input cur JOIN messages sent ON sent.conversation_id=cur.conversation_id AND sent.bot_id=cur.bot_id
 JOIN agent_outbound_messages o ON o.id=sent.outbound_id AND o.conversation_id=cur.conversation_id
   AND o.bot_id=cur.bot_id AND o.target_kind='group' AND o.target_id=$5 AND o.status='sent'
   AND o.platform_message_id=sent.platform_message_id AND o.platform_message_id<>0
 JOIN message_jobs j ON j.id=o.job_id AND j.source_kind='incoming'
 JOIN messages src ON src.id=j.incoming_message_id AND src.bot_id=cur.bot_id AND src.conversation_id=cur.conversation_id
 LEFT JOIN group_topic_inputs i ON i.route_id=src.id
 LEFT JOIN group_topics t ON t.id=i.topic_id
 WHERE sent.direction='outgoing' AND sent.sent_status='sent' AND sent.control_kind='' AND src.control_kind=''
 AND sent.created_at>=cur.created_at-interval '10 minutes' AND (sent.created_at,sent.id)<(cur.created_at,cur.id)
 AND o.action IN ('send_group_msg','send_msg','qq.send_voice_current')
 AND src.sender_id=cur.sender_id AND src.id<cur.id
 AND (i.topic_id IS NULL OR (NOT t.closed AND t.expires_at>cur.created_at))
 ORDER BY i.topic_id, src.id DESC, sent.created_at DESC, sent.id DESC
), candidates AS (
 SELECT latest.* FROM latest, current_input cur WHERE NOT latest.recalled AND (cur.topic_id IS NULL OR cur.topic_id=latest.topic_id OR
   ($8 AND latest.topic_id IS NOT NULL AND latest.suggestion @> '{"kind":"invitation","topic_switch_allowed":true}'::jsonb))
 AND latest.focus_claim_job_id IS NULL AND latest.sender_id=cur.sender_id AND NOT EXISTS (
   SELECT 1 FROM message_jobs closed_job JOIN messages closer ON closer.id=closed_job.incoming_message_id
   JOIN intent_decisions d ON d.job_id=closed_job.id AND d.reason_code=$7 AND d.decision='silent'
   JOIN intent_decision_snapshots snapshot ON snapshot.decision_id=d.id
   WHERE closer.conversation_id=cur.conversation_id AND closer.bot_id=cur.bot_id AND closer.sender_id=cur.sender_id
   AND snapshot.input->'Focus'->>'OutboundID'=latest.outbound_id::text
   AND d.created_at<=cur.created_at AND closer.id<cur.id
 ) AND NOT EXISTS (
  SELECT 1 FROM messages m LEFT JOIN group_topic_inputs i ON i.route_id=m.id
  WHERE m.conversation_id=cur.conversation_id AND m.bot_id=cur.bot_id AND m.direction='incoming'
    AND m.sender_id=cur.sender_id AND (m.created_at,m.id)>(latest.created_at,latest.id)
    AND (m.created_at,m.id)<(cur.created_at,cur.id) AND m.id<cur.id
    AND (i.topic_id IS NULL OR latest.topic_id IS NULL OR i.topic_id=latest.topic_id)
    AND NOT EXISTS (
      SELECT 1 FROM intent_requests r JOIN LATERAL (
        SELECT decision,reason_code FROM intent_decisions WHERE job_id=r.origin_job_id AND created_at<=cur.created_at
        ORDER BY created_at DESC,id DESC LIMIT 1
      ) d ON true
      WHERE i.topic_id=latest.topic_id AND cur.topic_id=i.topic_id AND m.control_kind=''
        AND r.bot_id=cur.bot_id AND r.conversation_id=cur.conversation_id AND r.origin_sender_id=cur.sender_id
        AND r.thread_key='topic:' || i.topic_id AND r.state='open' AND r.wait_expires_at>=cur.created_at
        AND r.merged_message_ids @> jsonb_build_array(m.id)
        AND d.decision='defer' AND d.reason_code=$6
        AND NOT EXISTS (SELECT 1 FROM agent_outbound_messages attempted WHERE attempted.job_id=r.origin_job_id
                        AND attempted.status IN ('sending','unknown','sent'))
    )
 )
) SELECT f.source_text,f.text_content,f.created_at,f.platform_message_id,f.outbound_id,COALESCE(f.source_message_id,0),f.sender_id,COALESCE(f.topic_id,0),f.suggestion,cur.created_at,f.source_at,progress.at,COALESCE(f.topic_id<>cur.topic_id,false)
 FROM candidates f CROSS JOIN current_input cur
 LEFT JOIN LATERAL (
 SELECT max(m.created_at) AS at FROM intent_requests r JOIN message_jobs origin ON origin.id=r.origin_job_id
 JOIN intent_decisions d ON d.job_id=r.origin_job_id AND d.decision='defer' AND d.reason_code=$6
 JOIN intent_decision_snapshots s ON s.decision_id=d.id AND s.input->'Focus'->>'OutboundID'=f.outbound_id::text
 JOIN messages m ON m.id=origin.incoming_message_id AND m.bot_id=cur.bot_id AND m.conversation_id=cur.conversation_id
 JOIN group_topic_inputs mi ON mi.route_id=m.id AND mi.topic_id=f.topic_id
 WHERE r.bot_id=cur.bot_id AND r.scope_type='group' AND r.scope_id=$5 AND r.origin_sender_id=cur.sender_id
 AND r.thread_key='topic:' || f.topic_id AND r.conversation_id=cur.conversation_id AND r.state='open' AND r.wait_expires_at>=cur.created_at
 AND d.created_at<=cur.created_at AND m.created_at>f.created_at AND m.created_at<cur.created_at
 ) progress ON true ORDER BY COALESCE(f.topic_id<>cur.topic_id,false),f.created_at DESC,f.id DESC LIMIT 6`, task.Message.RowID, task.ConversationID, task.BotID, task.Message.SenderID, task.TargetID, intentdomain.ReasonWaitMerge, intentdomain.ReasonFocusClosed, includeInvitations)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var turns []intentdomain.FocusTurn
	for rows.Next() {
		var turn intentdomain.FocusTurn
		var raw []byte
		var arrived, sourceAt time.Time
		var progress sql.NullTime
		var crossTopic bool
		if err := rows.Scan(&turn.SourceText, &turn.Text, &turn.SentAt, &turn.MessageID, &turn.OutboundID, &turn.SourceMessageID, &turn.OwnerSenderID, &turn.TopicID, &raw, &arrived, &sourceAt, &progress, &crossTopic); err != nil {
			return nil, err
		}
		turn.InteractionKind = "general"
		lifetime := 90 * time.Second
		hint, valid := outbound.ParseInteractionFocus(raw, turn.Text)
		if crossTopic && (!valid || hint.Kind != "invitation") {
			continue
		}
		if crossTopic {
			turn.InvitationSourceAt = sourceAt
		}
		if valid {
			turn.InteractionKind = hint.Kind
			turn.ExpectedSlots = hint.ExpectedSlots
			lifetime = 5 * time.Minute
		}
		turn.HardDeadline = turn.SentAt.Add(10 * time.Minute)
		turn.ExpiresAt = turn.SentAt.Add(lifetime)
		if progress.Valid && progress.Time.Before(turn.ExpiresAt) {
			turn.ExpiresAt = progress.Time.Add(lifetime)
			if turn.ExpiresAt.After(turn.HardDeadline) {
				turn.ExpiresAt = turn.HardDeadline
			}
		}
		if arrived.Before(turn.ExpiresAt) {
			turns = append(turns, turn)
			if len(turns) == 3 {
				break
			}
		}
	}
	return turns, rows.Err()
}
