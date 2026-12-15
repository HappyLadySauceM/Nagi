package infrastructure

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
)

const historyQuery = `
WITH visible AS NOT MATERIALIZED (SELECT m.id, m.sender_id, m.created_at, projected.body, phrase.full_match, score.matched
FROM messages m
CROSS JOIN LATERAL (
    SELECT left(btrim(CASE
        WHEN CASE WHEN jsonb_typeof(m.segments) = 'array' THEN
                      jsonb_array_length(m.segments) = 1 AND m.segments->0->>'type' = 'text'
                  ELSE false END
            THEN CASE WHEN jsonb_typeof(m.segments->0->'data'->'text') = 'string'
                      THEN m.segments->0->'data'->>'text' ELSE '' END
        WHEN m.segments IN ('[]'::jsonb, 'null'::jsonb) OR m.segments @> $8::jsonb
            THEN regexp_replace(m.text_content, '\[CQ:[^]]*(\]|$)', '', 'g')
        WHEN jsonb_typeof(m.segments) <> 'array' THEN ''
        ELSE COALESCE((
            SELECT string_agg(segment.value->'data'->>'text', '' ORDER BY segment.position)
            FROM jsonb_array_elements(m.segments) WITH ORDINALITY AS segment(value, position)
            WHERE segment.value->>'type' = 'text' AND jsonb_typeof(segment.value->'data'->'text') = 'string'
        ), '') END, E' \t\n\r'), 4096) AS body OFFSET 0
) projected
CROSS JOIN LATERAL (SELECT lower(projected.body) AS normalized OFFSET 0) text
CROSS JOIN LATERAL (SELECT strpos(text.normalized, lower($6)) > 0 AS full_match OFFSET 0) phrase
CROSS JOIN LATERAL (
    SELECT CASE WHEN phrase.full_match THEN cardinality($7::text[])
                WHEN cardinality($7::text[]) = 1 THEN 0
                ELSE (SELECT count(*) FROM unnest($7::text[]) AS term(value)
                      WHERE strpos(text.normalized, lower(term.value)) > 0)
           END AS matched OFFSET 0
) score
WHERE m.conversation_id = $1::uuid AND m.bot_id = $2
  AND m.created_at >= $3 AND (m.created_at, m.id) < ($4, $5) AND m.id < $5
  AND m.control_kind = '' AND (m.direction = 'incoming' OR (m.direction = 'outgoing' AND m.sent_status = 'sent'))
  AND NOT EXISTS (SELECT 1 FROM agent_outbound_messages o WHERE o.id=m.outbound_id AND ` + memory.SharedPreferenceOutputSQL + `)
  AND ($9::bigint IS NULL OR m.sender_id = $9) AND projected.body <> ''
  AND ($11::timestamptz IS NULL OR m.created_at < $11)
  AND NOT EXISTS (SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=m.id AND j.source_recalled)
  AND NOT EXISTS (SELECT 1 FROM conversations c WHERE c.id=m.conversation_id AND (
    (c.kind='group' AND EXISTS(SELECT 1 FROM group_source_recalls x WHERE x.bot_id=m.bot_id AND x.group_id=c.target_id AND x.sender_id=m.sender_id AND x.platform_message_id=m.platform_message_id))
    OR (c.kind='private' AND EXISTS(SELECT 1 FROM private_source_recalls x WHERE x.bot_id=m.bot_id AND x.peer_id=c.target_id AND x.platform_message_id=m.platform_message_id))))
)
`

const rankedHistory = `SELECT id,sender_id,created_at,body,false FROM visible WHERE matched>0
ORDER BY full_match DESC, matched DESC, created_at DESC, id DESC LIMIT $10`

// Limit expansion to a nearby message on either side from the same speaker.
// 仅补同一发言人在命中前后的相邻发言，所有来源共用同一可见性过滤。
const adjacentHistory = `, numbered AS (
 SELECT *,row_number() OVER (PARTITION BY sender_id ORDER BY created_at,id) AS pos FROM visible
), hits AS (
 SELECT * FROM numbered WHERE matched>0
 ORDER BY full_match DESC, matched DESC, created_at DESC, id DESC LIMIT $10
)
SELECT n.id,n.sender_id,n.created_at,n.body,bool_and(n.id<>h.id) AS adjacent
FROM numbered n JOIN hits h ON n.sender_id=h.sender_id AND abs(n.pos-h.pos)<=1
 AND n.created_at BETWEEN h.created_at-interval '5 min' AND h.created_at+interval '5 min'
GROUP BY n.id,n.sender_id,n.created_at,n.body
ORDER BY adjacent, max(h.full_match::int) DESC,max(h.matched) DESC,n.created_at DESC,n.id DESC LIMIT $10`

func (r *Repo) SearchHistory(ctx context.Context, search domain.HistorySearch) ([]contracts.HistoryHit, error) {
	terms := strings.Fields(search.Query)
	unique := make([]string, 0, len(terms))
	seen := make(map[string]bool, len(terms))
	for _, term := range terms {
		key := strings.ToLower(term)
		if !seen[key] {
			unique = append(unique, term)
			seen[key] = true
		}
	}
	sender := sql.NullInt64{Int64: search.SenderID, Valid: search.SenderID > 0}
	transcript := `[{"type":"record","data":{"` + media.TranscriptMarker + `":"true"}}]`
	order := rankedHistory
	if search.WithContext {
		order = adjacentHistory
	}
	until := sql.NullTime{Time: search.Until, Valid: !search.Until.IsZero()}
	rows, err := r.pool.Query(ctx, historyQuery+order, search.ConversationID, search.BotID, search.After, search.Before,
		search.BeforeID, search.Query, unique, transcript, sender, search.Limit, until)
	if err != nil {
		return nil, fmt.Errorf("conversation: query history: %w", err)
	}
	defer rows.Close()
	var hits []contracts.HistoryHit
	for rows.Next() {
		var hit contracts.HistoryHit
		if err := rows.Scan(&hit.ID, &hit.SenderID, &hit.CreatedAt, &hit.Text, &hit.Adjacent); err != nil {
			return nil, fmt.Errorf("conversation: scan history: %w", err)
		}
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("conversation: read history: %w", err)
	}
	return hits, nil
}
