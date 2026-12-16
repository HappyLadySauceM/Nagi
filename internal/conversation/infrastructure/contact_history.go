package infrastructure

import (
	"context"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
)

// Share the live policy and recall filters between the picker and every page.
// Never trust the conversation id or a previously authorized page.
// 来源列表和每次翻页共用实时权限与撤回过滤，不信任传入的会话 ID 或上一页的授权。
const contactScope = ` FROM conversations c
 JOIN LATERAL (SELECT enabled,store_messages,allow_history_read FROM scope_policies
   WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id)
   ORDER BY scope_id DESC LIMIT 1) p ON p.enabled AND p.store_messages AND p.allow_history_read
 WHERE c.bot_id=$1 AND (
   ($2::bigint>0 AND $3::bigint=0 AND (c.kind='group' OR (c.kind='private' AND c.target_id=$2)))
   OR ($3>0 AND $2=0 AND c.kind='group' AND c.target_id=$3))`

const contactVisible = ` m.conversation_id=c.id AND m.bot_id=c.bot_id AND m.control_kind=''
 AND ((m.direction='incoming' AND ($2=0 OR m.sender_id=$2))
 OR (m.direction='outgoing' AND m.sent_status='sent' AND m.sender_id=c.bot_id AND EXISTS(
 SELECT 1 FROM agent_outbound_messages o JOIN message_jobs j ON j.id=o.job_id
 JOIN messages src ON src.id=j.incoming_message_id AND src.conversation_id=c.id AND src.bot_id=c.bot_id
 WHERE o.id=m.outbound_id AND o.status='sent' AND o.bot_id=c.bot_id AND o.conversation_id=c.id
 AND src.control_kind='' AND ($2=0 OR src.sender_id=$2)
 AND NOT j.source_recalled AND NOT COALESCE(` + memory.SharedPreferenceOutputSQL + `,false))))
 AND NOT EXISTS(SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=m.id AND j.source_recalled)
 AND (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM group_source_recalls x WHERE x.bot_id=c.bot_id AND x.group_id=c.target_id AND x.sender_id=m.sender_id AND x.platform_message_id=m.platform_message_id))
 AND (c.kind<>'private' OR NOT EXISTS(SELECT 1 FROM private_source_recalls x WHERE x.bot_id=c.bot_id AND x.peer_id=c.target_id AND x.platform_message_id=m.platform_message_id))
 AND (COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0)=0 OR
 m.created_at>statement_timestamp()-make_interval(days=>(SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1)))`

func (r *Repo) ContactSources(ctx context.Context, q domain.ContactHistoryQuery) ([]domain.ContactSource, error) {
	rows, err := r.pool.Query(ctx, `SELECT c.id::text,c.kind,c.target_id::text,
 COALESCE((SELECT name FROM qq_groups WHERE c.kind='group' AND bot_id=c.bot_id AND group_id=c.target_id),'')`+contactScope+`
 AND EXISTS(SELECT FROM messages m WHERE `+contactVisible+`) ORDER BY c.last_message_at DESC,c.id`, q.BotID, q.UserID, q.GroupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.ContactSource{}
	for rows.Next() {
		var s domain.ContactSource
		if err := rows.Scan(&s.ID, &s.Kind, &s.TargetID, &s.Name); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Never pass raw OneBot segments, attachment URLs or unverified transcripts to the console.
// 管理台不接收 OneBot 原始消息段、附件地址和未经验证的转写。
const contactText = ` CROSS JOIN LATERAL (SELECT COALESCE(NULLIF(projected.body,''),CASE
 WHEN m.segments @> '[{"type":"image"}]' THEN '[图片]'
 WHEN m.segments @> '[{"type":"record"}]' THEN '[语音]'
 WHEN m.segments @> '[{"type":"video"}]' THEN '[视频]'
 WHEN m.segments @> '[{"type":"file"}]' THEN '[文件]'
 ELSE '[非文本消息]' END) AS body) display`

func (r *Repo) ContactMessages(ctx context.Context, q domain.ContactHistoryQuery) (domain.ContactPage, error) {
	out := domain.ContactPage{Items: []domain.ContactMessage{}}
	rows, err := r.pool.Query(ctx, `WITH allowed AS (SELECT c.*`+contactScope+` AND c.id=$4)
 SELECT m.id::text,m.sender_id::text,COALESCE(NULLIF(g.card,''),g.nickname,''),m.direction='outgoing',display.body,m.created_at,
 CASE WHEN m.direction='incoming' THEN m.id::text ELSE (
   SELECT j.incoming_message_id::text FROM agent_outbound_messages o JOIN message_jobs j ON j.id=o.job_id WHERE o.id=m.outbound_id
 ) END
 FROM allowed c JOIN messages m ON `+contactVisible+contextProjection+contactText+`
 LEFT JOIN group_members g ON c.kind='group' AND g.bot_id=c.bot_id AND g.group_id=c.target_id AND g.user_id=m.sender_id
 WHERE ($5::bigint=0 OR m.id<$5) AND ($6::bigint=0 OR m.id<=$6)
 AND ($7::timestamptz IS NULL OR m.created_at>=$7) AND ($8::timestamptz IS NULL OR m.created_at<$8)
 AND ($9='' OR strpos(lower(display.body),lower($9))>0)
 ORDER BY m.id DESC LIMIT 41`, q.BotID, q.UserID, q.GroupID, q.ConversationID, q.Before, q.Anchor, q.From, q.Until, q.Search)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var m domain.ContactMessage
		if err := rows.Scan(&m.ID, &m.SenderID, &m.Name, &m.Outgoing, &m.Text, &m.CreatedAt, &m.SourceID); err != nil {
			return out, err
		}
		if len(out.Items) == 40 {
			out.More = true
			break
		}
		out.Items = append(out.Items, m)
	}
	return out, rows.Err()
}
