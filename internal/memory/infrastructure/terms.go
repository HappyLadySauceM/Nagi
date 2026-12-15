package infrastructure

import (
	"context"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

const termPrefix = "群内词义/"

// Match literal definitions within one authorization. Semantic similarity alone
// must never count as independent corroboration.
// 同一授权内仅合并相同释义，语义相似不能当作独立佐证。
func txTermDuplicate(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, category, value string) (string, domain.Status, error) {
	var id string
	var status domain.Status
	err := tx.QueryRow(ctx, `SELECT m.memory_id,m.status FROM memories m WHERE m.bot_id=$1 AND m.source_conversation_id=$2
 AND m.origin='extraction' AND m.subject_type='group' AND m.category=$3 AND m.status IN ('active','candidate')
 AND lower(m.structured_content->>'value')=lower($4) AND `+learningSupport("m", currentFactSourceConditions, "$5")+`
 ORDER BY m.created_at LIMIT 1`, scope.BotID, scope.ConversationID, category, value, scope.AuthorizationEventID).Scan(&id, &status)
	return id, status, err
}

// Called under LockMemoryMutation. Competing live definitions suspend automatic activation.
// 在记忆写锁中重算，存在有效的不同解释时暂停自动采纳。
func refreshTermConsensus(ctx context.Context, tx *db.Tx, bot, source int64) error {
	_, err := tx.Exec(ctx, `WITH affected AS (
 SELECT DISTINCT x.source_conversation_id,x.category FROM memories x JOIN memory_fact_sources f ON f.memory_id=x.memory_id
 WHERE x.bot_id=$1 AND f.message_id=$2 AND x.category LIKE '群内词义/%'
), votes AS (
 SELECT m.memory_id,m.source_conversation_id,m.category,
 (SELECT count(DISTINCT s.sender_id) `+learningSupportFrom("m", currentFactSourceConditions, "")+`) AS votes
 FROM memories m JOIN affected a USING(source_conversation_id,category)
 WHERE m.bot_id=$1 AND m.origin='extraction' AND m.subject_type='group' AND m.status IN ('candidate','active')
), decisions AS (
 SELECT memory_id, CASE WHEN votes>=2 AND count(*) FILTER(WHERE votes>0) OVER(PARTITION BY source_conversation_id,category)=1
 THEN 'active' ELSE 'candidate' END AS desired FROM votes
)
UPDATE memories m SET status=d.desired,authorization_version=m.authorization_version+1,updated_at=clock_timestamp()
FROM decisions d WHERE d.memory_id=m.memory_id AND COALESCE(m.approved_by,'')='' AND m.status<>d.desired`, bot, source)
	return err
}
