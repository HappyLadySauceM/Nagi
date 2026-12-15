package infrastructure

import (
	"context"
	"database/sql"

	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

func memoryHasReadableFactSources(alias string) string {
	return `EXISTS (SELECT 1 FROM memory_fact_sources f` + factSourceJoins + `
 WHERE f.memory_id=` + alias + `.memory_id AND c.id=` + alias + `.source_conversation_id
 AND s.bot_id=` + alias + `.bot_id` + factSourceConditions + `)`
}

// AfterSourceRecall reapplies memory state after a recalled message.
// AfterSourceRecall 在消息撤回后重新核对关联记忆的状态。
func (r *Repo) AfterSourceRecall(ctx context.Context, tx *db.Tx, botID, sourceMessageID int64) error {
	if err := LockMemoryMutation(ctx, tx, botID); err != nil {
		return err
	}
	if err := refreshTermConsensus(ctx, tx, botID, sourceMessageID); err != nil {
		return err
	}
	if err := refreshLearningRefinements(ctx, tx, botID, sourceMessageID); err != nil {
		return err
	}
	if err := r.ReevaluateAfterCorrectionRecall(ctx, tx, botID, sourceMessageID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
 UPDATE memories m SET status='candidate',updated_at=clock_timestamp(),authorization_version=authorization_version+1,
   structured_content=COALESCE(m.structured_content,'{}'::jsonb) || '{"confirmation":"pending"}'::jsonb
 WHERE m.bot_id=$1 AND m.status='active' AND m.origin='extraction'
   AND NOT COALESCE((m.structured_content->>'profile')::boolean,false)
   AND EXISTS (SELECT 1 FROM memory_fact_sources f WHERE f.memory_id=m.memory_id AND f.message_id=$2)
   AND NOT `+memoryHasReadableFactSources("m"), botID, sourceMessageID)
	return err
}

func (r *Repo) ReevaluateAfterCorrectionRecall(ctx context.Context, tx *db.Tx, botID int64, sourceMessageID int64) error {
	if botID <= 0 || sourceMessageID <= 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
 WITH RECURSIVE correction_edges AS MATERIALIZED (
   SELECT edge.old_memory_id,edge.new_memory_id,newer.source_message_id,
     newer.structured_content->'learning_corrections'->edge.old_memory_id::text sources
   FROM memory_replacements edge JOIN memories newer ON newer.memory_id=edge.new_memory_id AND newer.bot_id=edge.bot_id
   WHERE edge.bot_id=$1 AND edge.actor='memory_learning' AND edge.reason='subject_correction'
 ), affected(old_memory_id) AS (
   SELECT edge.old_memory_id FROM correction_edges edge
   WHERE CASE WHEN edge.sources IS NULL THEN edge.source_message_id=$2 ELSE edge.sources ? $2::bigint::text END
   UNION
   SELECT edge.old_memory_id FROM correction_edges edge JOIN affected a ON a.old_memory_id=edge.new_memory_id
 ), successors(old_memory_id,predecessor,memory_id) AS (
   SELECT a.old_memory_id,a.old_memory_id,r.new_memory_id FROM affected a
   JOIN memory_replacements r ON r.old_memory_id=a.old_memory_id AND r.bot_id=$1
   UNION
   SELECT a.old_memory_id,a.memory_id,r.new_memory_id FROM successors a
   JOIN memory_replacements r ON r.old_memory_id=a.memory_id AND r.bot_id=$1
 ), living AS (
   SELECT s.old_memory_id,s.predecessor,s.memory_id,
     (edge.old_memory_id IS NULL OR EXISTS (SELECT 1 `+learningSupportFrom("newer", factSourceConditions, `
         AND CASE WHEN edge.sources IS NULL THEN f.message_id=edge.source_message_id ELSE edge.sources ? f.message_id::text END`)+`)) AS supports_correction
   FROM successors s JOIN memories newer ON newer.memory_id=s.memory_id AND newer.bot_id=$1
   LEFT JOIN correction_edges edge ON edge.old_memory_id=s.predecessor AND edge.new_memory_id=s.memory_id
   WHERE newer.status IN ('active','candidate','archived','superseded') AND `+memoryHasReadableFactSources("newer")+`
 ), restorable AS (
    SELECT old.memory_id FROM memories old
    WHERE old.bot_id=$1 AND old.status='superseded' AND old.memory_id IN (SELECT old_memory_id FROM affected)
    AND NOT EXISTS (SELECT 1 FROM living n WHERE n.old_memory_id=old.memory_id AND n.supports_correction)
    AND `+memoryHasReadableFactSources("old")+`
 ), competing AS MATERIALIZED (
    SELECT l.old_memory_id,l.memory_id FROM living l JOIN restorable r ON r.memory_id=l.old_memory_id
    JOIN memories newer ON newer.memory_id=l.memory_id
    WHERE l.predecessor=l.old_memory_id AND newer.status IN ('active','candidate')
 ), disputed AS (
    SELECT old_memory_id AS memory_id,memory_id AS other_id FROM competing
    UNION
    SELECT memory_id,old_memory_id FROM competing
 ), conflicts AS (
    SELECT memory_id,jsonb_object_agg(other_id::text,true) opponents FROM disputed GROUP BY memory_id
 ), reapplied AS (
    UPDATE memories old SET status='candidate',
      structured_content=(old.structured_content-'learning_before_correction') ||
       jsonb_build_object('confirmation','pending',
        'learning_conflicts',COALESCE(old.structured_content->'learning_conflicts','{}'::jsonb) || COALESCE(f.opponents,'{}'::jsonb)),
      updated_at=clock_timestamp(),authorization_version=authorization_version+1
    FROM restorable r LEFT JOIN conflicts f ON f.memory_id=r.memory_id WHERE old.memory_id=r.memory_id
    RETURNING old.memory_id
 ), opponents AS (
    UPDATE memories m SET status='candidate',structured_content=m.structured_content || jsonb_build_object(
      'confirmation','pending','learning_conflicts',COALESCE(m.structured_content->'learning_conflicts','{}'::jsonb) || f.opponents),
      updated_at=clock_timestamp(),authorization_version=authorization_version+1
    FROM conflicts f WHERE m.memory_id=f.memory_id AND m.status IN ('active','candidate')
    RETURNING m.memory_id
 )
 SELECT memory_id::text FROM reapplied UNION SELECT memory_id::text FROM opponents`, botID, sourceMessageID)
	if err != nil {
		return err
	}
	return invalidateChangedLearningConsent(ctx, tx, rows)
}

func invalidateChangedLearningConsent(ctx context.Context, tx *db.Tx, rows *sql.Rows) error {
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, id := range ids {
		if err := invalidateStaleConsent(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

func recordLearningDetail(ctx context.Context, tx *db.Tx, id, content, value, evidence string, sourceID int64, specificityChange int) error {
	_, err := tx.Exec(ctx, `
 UPDATE memories m SET structured_content=m.structured_content || jsonb_build_object(
   'learning_original',COALESCE(m.structured_content->'learning_original',jsonb_build_object(
      'content',m.content,'value',`+learningValue+`,'evidence',m.structured_content->>'evidence','specificity',0)),
   'learning_refinements',COALESCE(m.structured_content->'learning_refinements','{}'::jsonb) ||
      jsonb_build_object($2::bigint::text,jsonb_build_object(
        'content',CASE WHEN $6::int=0 THEN m.content ELSE $3::text END,
        'value',CASE WHEN $6::int=0 THEN `+learningValue+` ELSE $4::text END,
        'evidence',$5::text,'specificity',COALESCE((m.structured_content->>'learning_specificity')::int,0)+$6::int)))
 WHERE m.memory_id=$1
   AND NOT COALESCE(m.structured_content->'learning_refinements' ? $2::bigint::text,false)`,
		id, sourceID, content, value, evidence, specificityChange)
	return err
}

func refreshLearningRefinements(ctx context.Context, tx *db.Tx, botID, sourceID int64) error {
	rows, err := tx.Query(ctx, `
 WITH projected AS MATERIALIZED (
   SELECT m.memory_id,selected.message_id,selected.detail
   FROM memories m
   JOIN LATERAL (
      SELECT f.message_id,
        COALESCE(m.structured_content->'learning_refinements'->f.message_id::text,
          CASE WHEN f.message_id=m.source_message_id THEN m.structured_content->'learning_original'
            ELSE (m.structured_content->'learning_original')-'evidence' END) AS detail
      `+learningSupportFrom("m", currentFactSourceConditions, "")+`
      ORDER BY (COALESCE(m.structured_content->'learning_refinements'->f.message_id::text,
          m.structured_content->'learning_original')->>'specificity')::int DESC,
          (f.message_id=m.source_message_id) DESC,f.message_id LIMIT 1
   ) selected ON true
   WHERE m.bot_id=$1 AND m.structured_content ? 'learning_refinements'
     AND EXISTS (SELECT 1 FROM memory_fact_sources f WHERE f.memory_id=m.memory_id AND f.message_id=$2)
 )
 UPDATE memories m SET content=p.detail->>'content',
   structured_content=m.structured_content || jsonb_build_object(
      'value',p.detail->>'value','evidence',p.detail->>'evidence','learning_display_source',p.message_id,
      'learning_specificity',(p.detail->>'specificity')::int),
   authorization_version=m.authorization_version+1,updated_at=clock_timestamp()
 FROM projected p WHERE m.memory_id=p.memory_id
 AND (m.content,m.structured_content->>'value',m.structured_content->>'evidence',m.structured_content->>'learning_display_source')
     IS DISTINCT FROM (p.detail->>'content',p.detail->>'value',p.detail->>'evidence',p.message_id::text)
 RETURNING m.memory_id::text`, botID, sourceID)
	if err != nil {
		return err
	}
	return invalidateChangedLearningConsent(ctx, tx, rows)
}

func markLearningConflict(ctx context.Context, tx *db.Tx, id, other string) error {
	if other == "" || other == id {
		return nil
	}
	rows, err := tx.Query(ctx, `
 UPDATE memories m SET status='candidate',updated_at=clock_timestamp(),authorization_version=authorization_version+1,
   structured_content=COALESCE(m.structured_content,'{}'::jsonb) || jsonb_build_object(
    'confirmation','pending',
    'learning_before_conflict',COALESCE(m.structured_content->>'learning_before_conflict',m.status),
    'learning_conflicts',COALESCE(m.structured_content->'learning_conflicts','{}'::jsonb)
      || jsonb_build_object(CASE WHEN m.memory_id::text=$1 THEN $2::text ELSE $1::text END,true))
 WHERE m.memory_id::text IN ($1,$2) AND m.status IN ('active','candidate') AND NOT m.pinned
 AND NOT COALESCE(m.structured_content->'learning_conflicts' ?
    CASE WHEN m.memory_id::text=$1 THEN $2::text ELSE $1::text END,false)
 RETURNING m.memory_id::text`, id, other)
	if err != nil {
		return err
	}
	return invalidateChangedLearningConsent(ctx, tx, rows)
}
