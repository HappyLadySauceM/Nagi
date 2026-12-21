package infrastructure

import (
	"context"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
)

type ContextQuery struct {
	Bot, Target, Speaker, Trigger int64
	Conversation, Kind            string
	At                            time.Time
	Evidence                      []int64
	Budget                        int
	Meter                         contextbudget.Meter
}

// ContextHistory pages backwards from the trigger. Only explicitly cited peers
// and confirmed replies to this speaker may join the speaker's own history.
// ContextHistory 从触发消息向前分页，只补入有证据的群友发言和已送达给该发言人的回复。
func (r *Repo) ContextHistory(ctx context.Context, q ContextQuery) ([]domain.Message, error) {
	before := q.Trigger
	var out []domain.Message
	for q.Budget > 0 {
		rows, err := r.pool.Query(ctx, `SELECT m.id,m.sender_id,m.platform_message_id,projected.body,m.created_at
 FROM messages m JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
`+contextProjection+` JOIN LATERAL (SELECT enabled,store_messages,allow_history_read FROM scope_policies
 WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id) ORDER BY scope_id DESC LIMIT 1) p
 ON p.enabled AND p.store_messages AND p.allow_history_read
 WHERE c.id=$1 AND c.bot_id=$2 AND c.kind=$3 AND c.target_id=$4 AND m.id<$5 AND m.created_at<=$6
 AND m.control_kind='' AND m.platform_message_id<>0 AND projected.body<>''
 AND ((m.direction='incoming' AND (m.sender_id=$7 OR c.kind='group' AND m.platform_message_id=ANY($8::bigint[])))
 OR (m.direction='outgoing' AND m.sent_status='sent' AND m.sender_id=c.bot_id AND EXISTS(
 SELECT 1 FROM agent_outbound_messages o JOIN message_jobs j ON j.id=o.job_id
 JOIN messages src ON src.id=j.incoming_message_id AND src.conversation_id=c.id AND src.sender_id=$7
 WHERE o.id=m.outbound_id AND o.status='sent' AND NOT j.source_recalled AND NOT (`+memory.SharedPreferenceOutputSQL+`))))
 AND NOT EXISTS(SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=m.id AND j.source_recalled)
 AND NOT EXISTS(SELECT 1 FROM messages dup WHERE dup.conversation_id=c.id AND dup.platform_message_id=m.platform_message_id AND dup.id<>m.id)
 AND (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM group_source_recalls x WHERE x.bot_id=c.bot_id AND x.group_id=c.target_id AND x.sender_id=m.sender_id AND x.platform_message_id=m.platform_message_id))
 AND (c.kind<>'private' OR NOT EXISTS(SELECT 1 FROM private_source_recalls x WHERE x.bot_id=c.bot_id AND x.peer_id=c.target_id AND x.platform_message_id=m.platform_message_id))
 AND (COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0)=0 OR
 m.created_at>statement_timestamp()-make_interval(days=>(SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1)))
 ORDER BY m.id DESC LIMIT 128`, q.Conversation, q.Bot, q.Kind, q.Target, before, q.At, q.Speaker, q.Evidence)
		if err != nil {
			return nil, err
		}
		n := 0
		for rows.Next() {
			var m domain.Message
			if err := rows.Scan(&m.ID, &m.SenderID, &m.PlatformMessageID, &m.Text, &m.CreatedAt); err != nil {
				rows.Close()
				return nil, err
			}
			before = m.ID
			n++
			q.Budget -= q.Meter.Count(m.Text) + 32
			if q.Budget < 0 {
				break
			}
			m.BotID = q.Bot
			out = append(out, m)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if n < 128 {
			break
		}
	}
	return out, nil
}

const contextProjection = `CROSS JOIN LATERAL (
    SELECT btrim(CASE
        WHEN CASE WHEN jsonb_typeof(m.segments) = 'array' THEN
                      jsonb_array_length(m.segments) = 1 AND m.segments->0->>'type' = 'text'
                  ELSE false END
            THEN CASE WHEN jsonb_typeof(m.segments->0->'data'->'text') = 'string'
                      THEN m.segments->0->'data'->>'text' ELSE '' END
        WHEN m.segments IN ('[]'::jsonb, 'null'::jsonb) OR m.segments @> '[{"type":"record","data":{"` + media.TranscriptMarker + `":"true"}}]'::jsonb
            THEN regexp_replace(m.text_content, '\[CQ:[^]]*(\]|$)', '', 'g')
        WHEN jsonb_typeof(m.segments) <> 'array' THEN ''
        ELSE COALESCE((
            SELECT string_agg(segment.value->'data'->>'text', '' ORDER BY segment.position)
            FROM jsonb_array_elements(m.segments) WITH ORDINALITY AS segment(value, position)
            WHERE segment.value->>'type' = 'text' AND jsonb_typeof(segment.value->'data'->'text') = 'string'
        ), '') END, E' \t\n\r') AS body OFFSET 0
) projected
`

// GroupQuotesBefore resolves protocol quotes against the stored trigger without a recent-history limit.
// GroupQuotesBefore 按入站原段解析同群唯一引用，机器人消息还须核对出站台账和来源。
func (r *Repo) GroupQuotesBefore(ctx context.Context, botID, groupID int64, conversationID string, rowID int64) ([]domain.Message, error) {
	rows, err := r.pool.Query(ctx, `SELECT m.id,m.platform_message_id,m.sender_id,m.created_at,m.direction,
 COALESCE(m.sent_status,''),CASE WHEN `+memory.SharedPreferenceOutputSQL+` THEN '' ELSE m.text_content END,
 CASE WHEN `+memory.SharedPreferenceOutputSQL+` THEN '[]'::jsonb ELSE m.segments END
 FROM messages t JOIN conversations c ON c.id=t.conversation_id AND c.bot_id=t.bot_id
 JOIN LATERAL (SELECT enabled,store_messages,allow_history_read FROM scope_policies
  WHERE bot_id=c.bot_id AND scope_type='group' AND scope_id IN (0,c.target_id) ORDER BY scope_id DESC LIMIT 1) p
  ON p.enabled AND p.store_messages AND p.allow_history_read
 JOIN LATERAL (
  SELECT DISTINCT s#>>'{data,id}' AS id
  FROM jsonb_array_elements(CASE WHEN jsonb_typeof(t.segments)='array' THEN t.segments ELSE '[]'::jsonb END) s
  WHERE s->>'type'='reply'
 ) quote ON true
 JOIN messages m ON m.conversation_id=t.conversation_id AND m.bot_id=t.bot_id AND m.id<t.id AND m.created_at<=t.created_at
  AND m.platform_message_id=CASE WHEN pg_input_is_valid(quote.id,'bigint') THEN quote.id::bigint END
 LEFT JOIN agent_outbound_messages o ON o.id=m.outbound_id
 LEFT JOIN message_jobs j ON j.id=o.job_id
 LEFT JOIN messages src ON src.id=j.incoming_message_id
 WHERE t.id=$1 AND c.id=$2 AND c.bot_id=$3 AND c.target_id=$4 AND c.kind='group' AND t.direction='incoming'
 AND m.control_kind='' AND m.platform_message_id<>0
 AND m.platform_message_id::text=quote.id
 AND NOT EXISTS (SELECT 1 FROM messages dup WHERE dup.conversation_id=c.id AND dup.platform_message_id=m.platform_message_id AND dup.id<>m.id)
 AND NOT EXISTS (SELECT 1 FROM message_jobs x WHERE x.incoming_message_id IN (m.id,t.id) AND x.source_recalled)
 AND NOT EXISTS (SELECT 1 FROM group_source_recalls x WHERE x.bot_id=c.bot_id AND x.group_id=c.target_id
  AND (x.sender_id,x.platform_message_id) IN ((m.sender_id,m.platform_message_id),(src.sender_id,src.platform_message_id)))
 AND (COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0)=0 OR
  m.created_at>statement_timestamp()-make_interval(days=>(SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1)))
 AND ((m.direction='incoming' AND m.sender_id<>c.bot_id) OR
  (m.direction='outgoing' AND m.sender_id=c.bot_id AND m.sent_status='sent'
   AND o.status='sent' AND o.platform_message_id=m.platform_message_id AND o.bot_id=c.bot_id
   AND o.conversation_id=c.id AND o.target_kind='group' AND o.target_id=c.target_id
   AND NOT j.source_recalled AND src.conversation_id=c.id AND src.bot_id=c.bot_id AND src.direction='incoming'))
 ORDER BY m.created_at,m.id`, rowID, conversationID, botID, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Message
	for rows.Next() {
		m := domain.Message{BotID: botID, ConversationID: conversationID}
		var parts []byte
		if err := rows.Scan(&m.ID, &m.PlatformMessageID, &m.SenderID, &m.CreatedAt, &m.Direction, &m.SentStatus, &m.Text, &parts); err != nil {
			return nil, err
		}
		m.Segments, err = decodeSegments(parts)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
