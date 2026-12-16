package infrastructure

import (
	"context"
	"encoding/json"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
)

// ConsoleActivity reads a recent snapshot (negative cursor) or the next ordered batch.
// ConsoleActivity 读取最近快照（负游标）或下一批有序事件。
func (r *DecisionsRepo) ConsoleActivity(ctx context.Context, bot, after int64) ([]contracts.Activity, int64, error) {
	var head int64
	if err := r.pool.QueryRow(ctx, "SELECT COALESCE(max(position),0) FROM console_activity WHERE bot_id=$1", bot).Scan(&head); err != nil {
		return nil, 0, err
	}
	if head == after {
		return nil, head, nil
	}
	order := "ASC"
	if after < 0 {
		order = "DESC"
	}
	rows, err := r.pool.Query(ctx, liveScope+`
 SELECT a.position,a.conversation_id::text,c.target_id::text,c.kind,COALESCE(g.name,NULLIF(f.remark,''),f.nickname,''),
 COALESCE(a.message_id::text,''),COALESCE(a.job_id::text,''),a.resource,a.kind,a.state,a.occurred_at,a.budget
 FROM console_activity a JOIN visible v ON v.id=a.conversation_id AND v.allow_history_read
 JOIN conversations c ON c.id=v.id
 LEFT JOIN contacts f ON c.kind='private' AND f.user_id=c.target_id AND f.bot_id=a.bot_id
 LEFT JOIN qq_groups g ON c.kind='group' AND g.group_id=c.target_id AND g.bot_id=a.bot_id
 LEFT JOIN messages m ON m.id=a.message_id AND m.conversation_id=c.id AND m.bot_id=a.bot_id`+sourceRecallJoins+`
 WHERE a.bot_id=$1 AND a.position>$2 AND a.position<=$3
 AND a.occurred_at>statement_timestamp()-interval '24 hours'
 AND (a.kind='message.recalled' OR a.message_id IS NULL OR (m.id IS NOT NULL AND NOT `+sourceRecalled+`))
 ORDER BY a.position `+order+` LIMIT 200`, bot, after, head)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []contracts.Activity
	for rows.Next() {
		var a contracts.Activity
		var budget []byte
		if err := rows.Scan(&a.Position, &a.Conversation, &a.Target, &a.Kind, &a.Name, &a.Message, &a.Job, &a.Resource, &a.Event, &a.State, &a.At, &budget); err != nil {
			return nil, 0, err
		}
		if len(budget) > 0 {
			if err := json.Unmarshal(budget, &a.Budget); err != nil {
				return nil, 0, err
			}
		}
		out = append(out, a)
	}
	if after >= 0 && len(out) == 200 {
		head = out[len(out)-1].Position
	}
	return out, head, rows.Err()
}
