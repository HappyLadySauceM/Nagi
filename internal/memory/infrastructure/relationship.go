package infrastructure

import (
	"context"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

// Only explicit mentions and replies identify a peer. Adjacency is not evidence.
// 只根据明确提及与引用确定交互对象，不从相邻发言推断关系。
const registerLinks = `), linked AS (
 SELECT s.*, CASE WHEN seg->>'type'='at' THEN
 CASE WHEN seg#>>'{data,qq}' ~ '^[1-9][0-9]{0,17}$' THEN (seg#>>'{data,qq}')::bigint END
 ELSE t.sender_id END AS peer,coalesce(t.id,0) AS original,seg->>'type' AS link
 FROM queued q JOIN (` + socialSources + `) s ON s.id=q.message_id JOIN messages m ON m.id=s.id
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(m.segments)='array' THEN m.segments ELSE '[]' END) seg
 LEFT JOIN messages t ON seg->>'type'='reply' AND t.conversation_id=m.conversation_id AND t.bot_id=m.bot_id
 AND t.direction='incoming' AND t.platform_message_id::text=seg#>>'{data,id}' AND t.id<m.id
 WHERE s.kind='group' AND seg->>'type' IN ('at','reply'))
 INSERT INTO memory_relationships
 SELECT DISTINCT ON (id,peer) gen_random_uuid(),bot_id,conversation_id,event_id,sender_id,peer,id,original,link,created_at
 FROM linked WHERE peer>0 AND peer<>sender_id ORDER BY id,peer,original DESC ON CONFLICT DO NOTHING`

// The console rates each pair across authorized groups. A group view only links
// to its own evidence. Runtime callers restrict the entire input to one conversation.
// 控制台汇总授权群的双向互动，群画像只定位本群证据。回复时输入限定为当前会话。
const relationQuery = `WITH live AS MATERIALIZED (SELECT id,conversation_id,sender_id,event_id,target_id,bot_id,created_at FROM (` + socialSources + `) a
 WHERE bot_id=$1 AND kind='group' AND created_at>now()-interval '90 days' AND ($4='' OR conversation_id::text=$4)),
 cues AS (SELECT x.message_id,o.trait FROM memory_observations o JOIN memory_observation_sources x ON x.observation_id=o.id
 JOIN live s ON s.id=x.message_id AND s.sender_id=o.user_id AND s.event_id=o.event_id
 WHERE o.bot_id=$1 AND o.state='active' AND o.observed_at>now()-interval '90 days'),
 links AS (
 SELECT s.target_id,s.conversation_id,s.sender_id,l.peer_id,s.created_at,s.id,
 EXISTS(SELECT FROM cues WHERE cues.message_id=s.id AND cues.trait='主动帮忙') AS helped,
 EXISTS(SELECT FROM cues WHERE cues.message_id=s.id AND cues.trait IN ('接梗','调侃','自嘲')) AS joked
 FROM memory_relationships l
 JOIN live s ON l.message_id=s.id AND s.event_id=l.event_id AND s.sender_id=l.sender_id AND l.bot_id=s.bot_id
 WHERE l.target_message_id=0 OR EXISTS(SELECT FROM live t WHERE t.id=l.target_message_id AND t.sender_id=l.peer_id AND t.conversation_id=s.conversation_id)
 UNION ALL
 SELECT DISTINCT s.target_id,s.conversation_id,s.bot_id,s.sender_id,s.created_at,s.id,false,false
 FROM live s JOIN message_jobs j ON j.incoming_message_id=s.id JOIN agent_outbound_messages o ON o.job_id=j.id
 JOIN messages m ON m.outbound_id=o.id AND m.conversation_id=s.conversation_id
 WHERE o.status='sent' AND o.bot_id=s.bot_id AND NOT j.source_recalled AND NOT COALESCE(` + contracts.SharedPreferenceOutputSQL + `,false)),
 pairs AS (
 SELECT *,CASE WHEN $2='personal' THEN $3 ELSE least(sender_id,peer_id) END AS person FROM links
 WHERE created_at>now()-interval '90 days' AND ($2='group' OR $3 IN(sender_id,peer_id)))
 , totals AS (
 SELECT person,CASE WHEN person=sender_id THEN peer_id ELSE sender_id END AS peer,
 count(*) FILTER(WHERE person=sender_id) AS sent,count(*) FILTER(WHERE person<>sender_id) AS received,
 count(distinct (created_at AT TIME ZONE 'Asia/Shanghai')::date) AS days,max(created_at) AS last_at,
 (array_agg(id ORDER BY created_at DESC,id DESC) FILTER (WHERE $2='personal' OR target_id=$3))[1] AS mid,
 count(*) FILTER(WHERE helped) AS help,count(*) FILTER(WHERE joked) AS humor,count(DISTINCT target_id) AS groups
 FROM pairs GROUP BY 1,2 HAVING $2='personal' OR bool_or(target_id=$3)
 ORDER BY last_at DESC,person,peer LIMIT 100)
 SELECT s.target_id::text,s.conversation_id::text,t.person::text,t.peer::text,t.sent,t.received,t.days,
 t.last_at,t.mid::text,t.help,t.humor,t.groups FROM totals t JOIN live s ON s.id=t.mid
 ORDER BY t.last_at DESC,t.person,t.peer`

func (r *Repo) relationships(ctx context.Context, q domain.ProfileConsoleQuery, conversation string) ([]domain.Relationship, error) {
	rows, err := r.pool.Query(ctx, relationQuery, q.BotID, q.Kind, q.ID, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Relationship
	for rows.Next() {
		var x domain.Relationship
		if err := rows.Scan(&x.Group, &x.Conversation, &x.User, &x.Peer, &x.Sent, &x.Received, &x.Days, &x.Last, &x.Message, &x.Help, &x.Humor, &x.Groups); err != nil {
			return nil, err
		}
		x.Level = "偶有互动"
		if x.Sent > 0 && x.Received > 0 {
			x.Level = "有来有往"
			if x.Days >= 3 && min(x.Sent, x.Received) >= 3 {
				x.Level = "经常互动"
			}
			if x.Days >= 7 && min(x.Sent, x.Received) >= 6 {
				x.Level = "较熟悉"
			}
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
