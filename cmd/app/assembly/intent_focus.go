package assembly

import (
	"context"
	"database/sql"
	"errors"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

type confirmedFocusReader struct{ pool *db.Pool }

// ConfirmedFocus selects one still-open turn from confirmed source-conversation deliveries.
// ConfirmedFocus 从已确认发往原会话的回复中选取唯一仍可承接的回合。
func (r confirmedFocusReader) ConfirmedFocus(ctx context.Context, task intentdomain.Task) (*intentdomain.FocusTurn, error) {
	var turn intentdomain.FocusTurn
	err := r.pool.QueryRow(ctx, `WITH current_input AS (
 SELECT m.*, i.topic_id FROM messages m JOIN conversations c ON c.id=m.conversation_id
 LEFT JOIN group_topic_inputs i ON i.route_id=m.id
 WHERE m.id=$1 AND m.conversation_id=$2 AND m.direction='incoming' AND m.control_kind=''
 AND m.bot_id=$3 AND m.sender_id=$4 AND c.bot_id=$3 AND c.kind='group' AND c.target_id=$5
), latest AS (
 SELECT DISTINCT ON (i.topic_id)
   i.topic_id, src.sender_id, left(src.text_content, 512) AS source_text, sent.id, sent.created_at, sent.platform_message_id, sent.text_content
 FROM current_input cur JOIN messages sent ON sent.conversation_id=cur.conversation_id AND sent.bot_id=cur.bot_id
 JOIN agent_outbound_messages o ON o.id=sent.outbound_id AND o.conversation_id=cur.conversation_id
   AND o.bot_id=cur.bot_id AND o.target_kind='group' AND o.target_id=$5 AND o.status='sent'
   AND o.platform_message_id=sent.platform_message_id AND o.platform_message_id<>0
 JOIN message_jobs j ON j.id=o.job_id AND j.source_kind='incoming'
 JOIN messages src ON src.id=j.incoming_message_id AND src.bot_id=cur.bot_id AND src.conversation_id=cur.conversation_id
 LEFT JOIN group_topic_inputs i ON i.route_id=src.id
 LEFT JOIN group_topics t ON t.id=i.topic_id
 WHERE sent.direction='outgoing' AND sent.sent_status='sent' AND sent.control_kind='' AND src.control_kind=''
 AND sent.created_at>=cur.created_at-interval '5 minutes' AND (sent.created_at,sent.id)<(cur.created_at,cur.id)
 AND o.action IN ('send_group_msg','send_msg','qq.send_voice_current')
 AND src.sender_id=cur.sender_id AND src.id<cur.id AND (cur.topic_id IS NULL OR cur.topic_id=i.topic_id)
 AND (i.topic_id IS NULL OR (NOT t.closed AND t.expires_at>cur.created_at))
 ORDER BY i.topic_id, src.id DESC, sent.created_at DESC, sent.id DESC
), candidates AS (
 SELECT latest.* FROM latest, current_input cur WHERE latest.sender_id=cur.sender_id AND NOT EXISTS (
  SELECT 1 FROM messages m LEFT JOIN group_topic_inputs i ON i.route_id=m.id
  WHERE m.conversation_id=cur.conversation_id AND m.bot_id=cur.bot_id AND m.direction='incoming'
    AND m.sender_id=cur.sender_id AND (m.created_at,m.id)>(latest.created_at,latest.id)
    AND (m.created_at,m.id)<(cur.created_at,cur.id) AND m.id<cur.id
    AND (i.topic_id IS NULL OR latest.topic_id IS NULL OR i.topic_id=latest.topic_id)
 )
) SELECT source_text,text_content,created_at,platform_message_id FROM candidates WHERE (SELECT count(*) FROM candidates)=1`,
		task.Message.RowID, task.ConversationID, task.BotID, task.Message.SenderID, task.TargetID).Scan(&turn.SourceText, &turn.Text, &turn.SentAt, &turn.MessageID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &turn, nil
}
