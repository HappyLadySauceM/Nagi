package infrastructure

import (
	"context"
	"slices"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

// Rebuild thread membership from live evidence, including the root, on each read.
// 每次读取都重新核验话题根消息和后续证据的授权。
const threadSources = `WITH valid AS MATERIALIZED (
 SELECT s.*,j.learning_report->>'topic' AS title,(j.learning_report->>'root')::bigint AS root
 FROM (` + socialSources + `) s JOIN memory_extraction_jobs j ON j.message_id=s.id AND j.bot_id=s.bot_id
 WHERE s.bot_id=$1 AND j.status='done' AND j.learning_report->>'root' IS NOT NULL
 AND NOT EXISTS(SELECT FROM memories m LEFT JOIN memory_shared_preferences p ON p.memory_id=m.memory_id WHERE m.source_message_id=s.id AND (p.disabled OR EXISTS(SELECT FROM memory_consent_grants c WHERE c.memory_id=m.memory_id AND c.revoked_at IS NOT NULL)))
 ), threads AS (SELECT v.* FROM valid v JOIN valid r ON r.id=v.root AND r.root=r.id) `

func threadHistory(ctx context.Context, tx *db.Tx, b domain.ExtractionBatch, ids []int64) ([]domain.TopicLine, error) {
	rows, err := tx.Query(ctx, threadSources+`SELECT t.id,t.sender_id,t.body,t.root,t.title,extract(epoch from t.created_at)::bigint FROM threads t WHERE t.id<$2 ORDER BY t.id DESC`, b.Scope.BotID, slices.Min(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lines []domain.TopicLine
	for rows.Next() {
		var l domain.TopicLine
		if err := rows.Scan(&l.ID, &l.Sender, &l.Text, &l.Thread, &l.Topic, &l.At); err != nil {
			return nil, err
		}
		if !confidential.MatchString(l.Text) && !credentialEvidence.MatchString(l.Text) {
			lines = append(lines, l)
		}
	}
	return lines, rows.Err()
}

// TopicStep identifies a live source without copying the message into a new store.
// 话题节点引用有效原文，不另存聊天正文。
func (r *Repo) topicTimeline(ctx context.Context, q domain.ProfileConsoleQuery) ([]domain.TopicStep, error) {
	rows, err := r.pool.Query(ctx, threadSources+`SELECT root::text,title,id::text,conversation_id::text,sender_id::text,kind,target_id::text,created_at,body FROM threads WHERE root IN (SELECT root FROM threads WHERE kind='group' AND target_id=$2) ORDER BY id DESC`, q.BotID, q.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var steps []domain.TopicStep
	for rows.Next() {
		var step domain.TopicStep
		if err := rows.Scan(&step.Root, &step.Title, &step.Message, &step.Conversation, &step.Sender, &step.Kind, &step.Target, &step.At, &step.Text); err != nil {
			return nil, err
		}
		if credentialEvidence.MatchString(step.Text) || confidential.MatchString(step.Text) {
			continue
		}
		steps = append(steps, step)
	}
	return steps, rows.Err()
}
