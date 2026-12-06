package infrastructure

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

const researchMinimumCell = 10

// Research snapshots read ordinary memory through MVCC without its mutation lock.
// 研究快照通过 MVCC 读取普通记忆，不占用其变更锁。
func lockResearchStudy(ctx context.Context, tx *db.Tx, botID int64) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('nagi:memory:research:'||$1::bigint::text,0))`, botID)
	return err
}

func (r *Repo) CreateResearchStudy(ctx context.Context, in contracts.ResearchStudyInput) (string, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if err := lockResearchStudy(ctx, tx, in.BotID); err != nil {
		return "", err
	}
	id := uuid.NewString()
	out, err := tx.Exec(ctx, `INSERT INTO memory_research_studies(id,bot_id,protocol_hash,starts_at,ends_at)
 SELECT $1::uuid,$2,$3,$4,$5 WHERE $4>clock_timestamp()
 AND NOT EXISTS(SELECT 1 FROM memory_research_studies existing WHERE existing.bot_id=$2
   AND existing.starts_at<$5 AND existing.ends_at>$4)`, id, in.BotID, in.ProtocolHash, in.StartsAt, in.EndsAt)
	if err != nil {
		return "", err
	}
	if out.RowsAffected() != 1 {
		return "", memoryapp.ErrResearchConflict
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return id, nil
}

func (r *Repo) InviteResearchParticipant(ctx context.Context, botID int64, studyID string, subjectID int64, hash string) (time.Time, string, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return time.Time{}, "", err
	}
	defer tx.Rollback(ctx)
	if err := lockResearchStudy(ctx, tx, botID); err != nil {
		return time.Time{}, "", err
	}
	var expires time.Time
	var protocolHash string
	err = tx.QueryRow(ctx, `INSERT INTO memory_research_participants(id,study_id,subject_id,challenge_hash,expires_at)
 SELECT $1::uuid,s.id,$2,$3,LEAST(s.starts_at,clock_timestamp()+interval '48 hours')
 FROM memory_research_studies s
 WHERE s.id=$4::uuid AND s.bot_id=$5 AND s.starts_at>clock_timestamp()
 ON CONFLICT(study_id,subject_id) DO UPDATE SET challenge_hash=EXCLUDED.challenge_hash,expires_at=EXCLUDED.expires_at
 WHERE memory_research_participants.confirmed_at IS NULL AND memory_research_participants.revoked_at IS NULL
 RETURNING expires_at,(SELECT protocol_hash FROM memory_research_studies WHERE id=study_id)`, uuid.NewString(), subjectID, hash, studyID, botID).Scan(&expires, &protocolHash)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, "", memoryapp.ErrResearchUnavailable
	}
	if err != nil {
		return time.Time{}, "", err
	}
	return expires, protocolHash, tx.Commit(ctx)
}

// ApplyResearchProof records direct proof without retaining the command or credential.
// ApplyResearchProof 记录本人证明，控制命令和挑战密钥不落库。
func (r *Repo) ApplyResearchProof(ctx context.Context, proof contracts.ResearchProof, hash string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockResearchStudy(ctx, tx, proof.BotID); err != nil {
		return err
	}
	if proof.Control.Withdraw {
		_, err = tx.Exec(ctx, `UPDATE memory_research_participants p
 SET revoked_at=clock_timestamp(),baseline=NULL,follow_up=NULL
 FROM memory_research_studies s
 WHERE p.study_id=s.id AND s.bot_id=$1 AND p.subject_id=$2 AND p.challenge_hash=$3 AND p.revoked_at IS NULL`, proof.BotID, proof.SubjectID, hash)
	} else {
		_, err = tx.Exec(ctx, `UPDATE memory_research_participants p
 SET confirmed_at=clock_timestamp(),confirmation_message_id=$4
 FROM memory_research_studies s
 WHERE p.study_id=s.id AND s.bot_id=$1 AND p.subject_id=$2 AND p.challenge_hash=$3
 AND s.protocol_hash=$5 AND p.revoked_at IS NULL AND p.confirmation_message_id IS NULL AND LEAST(s.starts_at,p.expires_at)>clock_timestamp()
 AND NOT EXISTS(SELECT 1 FROM memory_research_participants same
   JOIN memory_research_studies previous ON previous.id=same.study_id
   WHERE previous.bot_id=s.bot_id AND same.subject_id=p.subject_id AND same.confirmation_message_id=$4)`,
			proof.BotID, proof.SubjectID, hash, proof.PlatformMessageID, proof.Control.ProtocolHash)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *Repo) CaptureResearchCheckpoint(ctx context.Context, botID int64, studyID string, phase contracts.ResearchCheckpoint) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockResearchStudy(ctx, tx, botID); err != nil {
		return err
	}
	var captured time.Time
	err = tx.QueryRow(ctx, `UPDATE memory_research_studies
 SET baseline_at=CASE WHEN $3 THEN statement_timestamp() ELSE baseline_at END,
     follow_up_at=CASE WHEN $3 THEN follow_up_at ELSE statement_timestamp() END
 WHERE id=$1::uuid AND bot_id=$2 AND CASE WHEN $3
 THEN baseline_at IS NULL AND statement_timestamp()>=starts_at AND statement_timestamp()<starts_at+interval '24 hours'
 ELSE baseline_at IS NOT NULL AND follow_up_at IS NULL AND statement_timestamp()>=ends_at
   AND statement_timestamp()<ends_at+interval '24 hours' END
 RETURNING statement_timestamp()`, studyID, botID, phase == contracts.ResearchBaseline).Scan(&captured)
	if errors.Is(err, sql.ErrNoRows) {
		return memoryapp.ErrResearchConflict
	}
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, researchCaptureSQL, studyID, botID, phase == contracts.ResearchBaseline, captured); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

var researchCaptureSQL = `
WITH metrics AS (
 SELECT p.id,jsonb_build_object('version',1,'active_items', items.total,'facts',items.facts,
   'self_reports',items.self_reports,'observations',items.observations,'inferences',items.inferences,
   'interactions', interactions.total) AS snapshot
 FROM memory_research_participants p JOIN memory_research_studies study ON study.id=p.study_id
 CROSS JOIN LATERAL (
   SELECT count(*) AS total, count(*) FILTER(WHERE m.evidence_kind='fact') AS facts,
     count(*) FILTER(WHERE m.evidence_kind='self_report') AS self_reports,
     count(*) FILTER(WHERE m.evidence_kind='observation') AS observations,
     count(*) FILTER(WHERE m.evidence_kind='inference') AS inferences
   FROM memories m
   WHERE m.bot_id=study.bot_id AND m.subject_type='user' AND m.subject_id=p.subject_id::text
   AND m.status='active' AND m.created_at<=$4 AND (m.expires_at IS NULL OR m.expires_at>$4)
   AND ` + FactSupportPredicate("m") + `
 ) items
 CROSS JOIN LATERAL (
   SELECT count(*) AS total FROM messages s` + memoryEvidenceScopeJoins + `
   CROSS JOIN LATERAL (SELECT s.memory_authorization_event_id AS authorization_event_id,
                              NULL::timestamptz AS expires_at) f
   WHERE s.bot_id=study.bot_id AND s.sender_id=p.subject_id AND s.platform_message_id<>0
   AND s.created_at>=study.starts_at AND s.created_at<=LEAST(study.ends_at,$4)` + factSourceConditions + `
 ) interactions
 WHERE study.id=$1::uuid AND study.bot_id=$2 AND p.revoked_at IS NULL
   AND p.confirmed_at IS NOT NULL AND p.confirmed_at<study.starts_at AND ($3 OR p.baseline IS NOT NULL)
)
UPDATE memory_research_participants p
 SET baseline=CASE WHEN $3 THEN metrics.snapshot ELSE p.baseline END,
     follow_up=CASE WHEN $3 THEN p.follow_up ELSE metrics.snapshot END
 FROM metrics WHERE p.id=metrics.id`

func (r *Repo) ResearchExport(ctx context.Context, botID int64, studyID string) (contracts.ResearchExport, error) {
	out := contracts.ResearchExport{Version: 1, Bins: []contracts.ResearchBin{}}
	rows, err := r.pool.Query(ctx, researchExportSQL, studyID, botID, researchMinimumCell)
	if err != nil {
		return contracts.ResearchExport{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var item contracts.ResearchBin
		if err := rows.Scan(&out.ProtocolHash, &item.Checkpoint, &item.Metric, &item.Bin, &item.Count); err != nil {
			return contracts.ResearchExport{}, err
		}
		out.Bins = append(out.Bins, item)
	}
	return out, rows.Err()
}

const researchExportSQL = `
WITH eligible AS MATERIALIZED (
 SELECT p.baseline, p.follow_up, study.protocol_hash
 FROM memory_research_studies study JOIN memory_research_participants p ON p.study_id=study.id
 WHERE study.id=$1::uuid AND study.bot_id=$2 AND study.follow_up_at IS NOT NULL
 AND p.confirmation_message_id IS NOT NULL AND p.baseline IS NOT NULL AND p.follow_up IS NOT NULL
 AND NOT EXISTS(SELECT 1 FROM memory_research_participants revoked
   WHERE revoked.study_id=study.id AND revoked.confirmed_at IS NOT NULL AND revoked.revoked_at>=study.baseline_at)
), counts AS (
 SELECT e.protocol_hash, checkpoint, key AS metric,
   CASE WHEN value::bigint=0 THEN '0' WHEN value::bigint<5 THEN '1-4'
        WHEN value::bigint<20 THEN '5-19' ELSE '20+' END AS bin
 FROM eligible e
 CROSS JOIN LATERAL (VALUES ('baseline',e.baseline),('follow_up',e.follow_up)) phases(checkpoint,metrics)
 CROSS JOIN LATERAL jsonb_each_text(phases.metrics) stats(key,value)
 WHERE key IN ('active_items','facts','self_reports','observations','inferences','interactions')
 UNION ALL
 SELECT protocol_hash,'follow_up','active_change',
   CASE WHEN (follow_up->>'active_items')::bigint>(baseline->>'active_items')::bigint THEN 'increase'
        WHEN (follow_up->>'active_items')::bigint<(baseline->>'active_items')::bigint THEN 'decrease' ELSE 'stable' END
 FROM eligible
 UNION ALL
 SELECT protocol_hash,'follow_up','interaction_by_active_items',
   (CASE WHEN (follow_up->>'interactions')::bigint=0 THEN '0' WHEN (follow_up->>'interactions')::bigint<20 THEN '1-19' ELSE '20+' END)
   || ' / ' ||
   (CASE WHEN (follow_up->>'active_items')::bigint=0 THEN '0' WHEN (follow_up->>'active_items')::bigint<20 THEN '1-19' ELSE '20+' END)
 FROM eligible
)
SELECT protocol_hash, checkpoint, metric, bin, count(*)/5*5 AS rounded_count FROM counts
GROUP BY protocol_hash,checkpoint,metric,bin HAVING count(*) >= $3 ORDER BY checkpoint,metric,bin`
