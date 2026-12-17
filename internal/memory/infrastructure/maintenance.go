package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

const (
	maintenanceGroup      = "group"
	maintenanceProfile    = "profile"
	maintenanceBatchLimit = 24
)

const groupMaintenanceReadable = `COALESCE(direct.enabled,template.enabled,false)
 AND COALESCE(direct.store_messages,template.store_messages,false)
 AND COALESCE(direct.allow_memory_read,template.allow_memory_read,false)
 AND COALESCE(direct.reply_mode,template.reply_mode,'observe_only')<>'observe_only'`

const groupMaintenancePolicies = `LEFT JOIN scope_policies direct ON direct.bot_id=g.bot_id AND direct.scope_type='group' AND direct.scope_id=g.group_id
 LEFT JOIN scope_policies template ON template.bot_id=g.bot_id AND template.scope_type='group' AND template.scope_id=0`

const dreamScopePolicies = `LEFT JOIN scope_policies direct ON direct.bot_id=g.bot_id AND direct.scope_type=g.kind AND direct.scope_id=g.target_id
 LEFT JOIN scope_policies template ON template.bot_id=g.bot_id AND template.scope_type=g.kind AND template.scope_id=0`

const dreamMemoryScope = `m.bot_id=g.bot_id AND NOT COALESCE(m.structured_content @> '{"profile":true}',false)
 AND (
   (m.visibility='group' AND g.kind='group' AND m.owner_key=g.target_id::text AND
     (m.source_conversation_id IS NULL OR m.source_conversation_id=g.id))
   OR (m.source_conversation_id=g.id AND ((m.visibility='conversation' AND m.owner_key=g.id::text)
     OR (m.visibility='private_user' AND g.kind='private' AND m.owner_key=g.target_id::text))))`

func dreamMemorySourceAllowed() string {
	return `((m.visibility='group' AND ` + groupMemorySourceAllowed("m") + `)
 OR (m.visibility IN ('conversation','private_user') AND
 ` + localExtractionSourceAllowed("m") + ` AND (m.fact_key IS NULL OR ` + factSupportPredicate("m", "", "g.id") + `)))`
}

const groupMemoryRevision = `m.xmin::text||':'||COALESCE((
 SELECT md5(string_agg(f.id::text,',' ORDER BY f.id)) FROM memory_fact_sources f
 WHERE f.memory_id=m.memory_id
 ),'')`

const groupMemoryPinProtection = `(m.pinned OR m.origin='manual' OR COALESCE(m.structured_content @> '{"protected":true}',false)
 OR m.content LIKE '本人自述：我叫%' OR m.content LIKE '本人自述：我希望被称为%')`

// groupMemorySourceAllowed also covers unstructured group extractions, which have no fact_sources row.
// groupMemorySourceAllowed 同时核对没有 fact_sources 行的非结构化群记忆抽取。
func groupMemorySourceAllowed(alias string) string {
	return groupMemorySourceWhere(alias, factSourceConditions)
}

func groupMemorySourceWhere(alias, sourceConditions string) string {
	return `(CASE WHEN ` + alias + `.source='` + profileConsoleSource + `' THEN EXISTS(
  SELECT 1 FROM memory_fact_sources f` + factSourceJoins + `
  WHERE f.memory_id=` + alias + `.memory_id AND s.id=` + alias + `.source_message_id
  AND c.id=` + alias + `.source_conversation_id AND c.kind='group'
  AND c.bot_id=` + alias + `.bot_id AND c.target_id::text=` + alias + `.owner_key
  AND s.sender_id=` + alias + `.source_sender_id` + sourceConditions + `)
 WHEN ` + alias + `.origin='manual' THEN (
    (` + alias + `.source_message_id IS NULL AND ` + alias + `.source_sender_id IS NULL AND ` + alias + `.source NOT LIKE 'message:%')
    OR EXISTS(SELECT 1 FROM messages s JOIN conversations c ON c.id=s.conversation_id AND c.bot_id=s.bot_id
        WHERE s.id=` + alias + `.source_message_id AND c.bot_id=` + alias + `.bot_id
        AND c.kind='group' AND c.target_id::text=` + alias + `.owner_key
        AND s.direction='incoming' AND s.control_kind='' AND s.sender_id>0 AND s.sender_id<>s.bot_id
        AND (` + alias + `.source_sender_id IS NULL OR s.sender_id=` + alias + `.source_sender_id)
        AND NOT EXISTS(SELECT 1 FROM group_source_recalls recall WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id
            AND recall.platform_message_id=s.platform_message_id AND recall.sender_id=s.sender_id)))
 WHEN ` + alias + `.origin='extraction' AND ` + alias + `.category LIKE '群内词义/%' AND ` + alias + `.status='active' THEN
 (SELECT count(DISTINCT s.sender_id) ` + learningSupportFrom(alias, sourceConditions, "") + `) >= CASE WHEN COALESCE(` + alias + `.approved_by,'')='' THEN 2 ELSE 1 END
 WHEN ` + alias + `.fact_key IS NOT NULL THEN ` + factSupportPredicateWhere(alias, "", "", sourceConditions) + ` WHEN ` + learnedStrong(alias) + ` THEN ` + learningSupport(alias, sourceConditions+learningDisplaySourceAllowed(alias), "") + ` ELSE EXISTS(
 SELECT 1 FROM (SELECT id message_id,memory_authorization_event_id authorization_event_id,NULL::timestamptz expires_at FROM messages) f` + factSourceJoins + `
 WHERE s.id=` + alias + `.source_message_id AND c.bot_id=` + alias + `.bot_id AND c.kind='group' AND c.target_id::text=` + alias + `.owner_key
 AND s.sender_id=` + alias + `.source_sender_id` + sourceConditions + `) END)`
}

func (r *Repo) MaintenanceCapacity(kind string) int {
	if kind == maintenanceProfile {
		return r.maintenance.ProfileCapacity
	}
	return r.maintenance.GroupCapacity
}

func (r *Repo) ClaimMemoryMaintenance(ctx context.Context) (domain.MaintenanceBatch, error) {
	if err := r.flushMemoryUsage(ctx); err != nil {
		return domain.MaintenanceBatch{}, err
	}
	if _, err := r.pool.Exec(ctx, `
 INSERT INTO memory_maintenance_runs(id,kind,bot_id,group_id)
 SELECT gen_random_uuid(),g.kind,g.bot_id,g.target_id FROM conversations g `+dreamScopePolicies+`
 WHERE g.kind IN ('group','private') AND `+groupMaintenanceReadable+` AND EXISTS(
  SELECT 1 FROM memories m WHERE `+dreamMemoryScope+` AND m.status IN ('candidate','active','superseded')
    AND m.origin='extraction' AND NOT `+groupMemoryPinProtection+`)
 ON CONFLICT(kind,bot_id,group_id,user_id) DO NOTHING`); err != nil {
		return domain.MaintenanceBatch{}, err
	}
	if err := r.registerProfileMaintenance(ctx); err != nil {
		return domain.MaintenanceBatch{}, err
	}
	if _, err := r.pool.Exec(ctx, `UPDATE memory_maintenance_jobs j SET status='failed',error_code='lease_expired',finished_at=clock_timestamp()
 WHERE j.status='running' AND EXISTS(SELECT 1 FROM memory_maintenance_runs r
 WHERE r.id=j.run_id AND (r.claim IS DISTINCT FROM j.id OR r.lease_until<=clock_timestamp()))`); err != nil {
		return domain.MaintenanceBatch{}, err
	}
	return r.claimDueMemoryMaintenance(ctx, "")
}

func (r *Repo) claimDueMemoryMaintenance(ctx context.Context, runID string) (domain.MaintenanceBatch, error) {
	var out domain.MaintenanceBatch
	err := r.pool.QueryRow(ctx, `
 WITH next AS (
   SELECT id, COALESCE(NULLIF(requested_trigger,''),'periodic') trigger_kind
   FROM memory_maintenance_runs r WHERE (($1='' AND next_review_at<=clock_timestamp()) OR id::text=$1)
     AND (lease_until IS NULL OR lease_until<clock_timestamp())
   ORDER BY next_review_at,id FOR UPDATE SKIP LOCKED LIMIT 1
 ), claimed AS (
   UPDATE memory_maintenance_runs r SET claim=gen_random_uuid(),lease_until=clock_timestamp()+interval '6 minutes',requested_trigger=''
   FROM next WHERE next.id=r.id RETURNING r.id,r.kind,r.bot_id,r.group_id,r.user_id,r.claim,next.trigger_kind
 ), job AS (
   INSERT INTO memory_maintenance_jobs(id,run_id,bot_id,scope_kind,scope_id,trigger_kind,status)
   SELECT claim,id,bot_id,kind,group_id,trigger_kind,'running' FROM claimed RETURNING id
 )
 SELECT kind,bot_id,group_id,user_id,claim::text,trigger_kind FROM claimed JOIN job ON job.id=claimed.claim`, runID).
		Scan(&out.Scope.Kind, &out.Scope.BotID, &out.Scope.GroupID, &out.Scope.UserID, &out.Claim, &out.Trigger)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Scope.SourceKind = out.Scope.Kind
	out.MaxCharacters, out.MaxTokens = r.maintenance.StorageCharacters, r.maintenance.StorageTokens
	if sourceKind, ok := strings.CutPrefix(out.Scope.Kind, "profile_"); ok {
		out.Scope.Kind = maintenanceProfile
		out.Scope.SourceKind = sourceKind
		out.Limit = r.MaintenanceCapacity(maintenanceProfile)
		err = r.loadProfileMaintenance(ctx, &out)
		return r.finishMaintenanceLoad(ctx, out, err)
	}
	out.Limit = r.MaintenanceCapacity(maintenanceGroup)
	err = r.loadConversationMaintenance(ctx, &out)
	return r.finishMaintenanceLoad(ctx, out, err)
}

func (r *Repo) scheduleDreamAfterLearning(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope) error {
	_, err := tx.Exec(ctx, `
 WITH scopes AS (
 SELECT CASE WHEN COALESCE(m.structured_content @> '{"profile":true}',false) THEN 'profile_'||$3 ELSE $3 END AS kind,
   CASE WHEN COALESCE(m.structured_content @> '{"profile":true}',false) THEN COALESCE(m.source_sender_id,0) ELSE 0 END AS user_id,
   count(*) AS items,sum(char_length(m.content)) AS chars,sum(octet_length(m.content)) AS bytes,
   count(*) FILTER (WHERE m.maintenance_reviewed_at IS NULL) AS new_items
 FROM memories m WHERE m.bot_id=$1 AND m.source_conversation_id=$2 AND m.status IN ('active','candidate')
 GROUP BY 1,2
 ), trigger_scopes AS (
 SELECT kind,user_id,CASE WHEN items>=CASE WHEN user_id=0 THEN $5::bigint ELSE $6::bigint END OR chars>=$7::bigint OR bytes>=$8::bigint THEN 'capacity'
   WHEN new_items>=$9::bigint THEN 'accumulation' END AS trigger_kind
 FROM scopes
 )
 INSERT INTO memory_maintenance_runs(id,kind,bot_id,group_id,user_id,requested_trigger)
 SELECT gen_random_uuid(),kind,$1,$4,user_id,trigger_kind FROM trigger_scopes
 WHERE trigger_kind IS NOT NULL AND kind IN ('group','private','profile_group','profile_private')
 ON CONFLICT(kind,bot_id,group_id,user_id) DO UPDATE
 SET next_review_at=clock_timestamp(),requested_trigger=EXCLUDED.requested_trigger
 WHERE memory_maintenance_runs.requested_trigger='' AND memory_maintenance_runs.next_review_at>clock_timestamp()`,
		scope.BotID, scope.ConversationID, scope.ScopeType, scope.ScopeID, r.maintenance.GroupCapacity, r.maintenance.ProfileCapacity,
		r.maintenance.StorageCharacters, r.maintenance.StorageTokens, maintenanceBatchLimit)
	return err
}

func (r *Repo) finishMaintenanceLoad(ctx context.Context, batch domain.MaintenanceBatch, loadErr error) (domain.MaintenanceBatch, error) {
	if loadErr != nil {
		if err := r.FinishMemoryMaintenance(ctx, batch, nil, "apply_failed"); err != nil {
			return batch, err
		}
		return batch, loadErr
	}
	if batch.Trigger == "periodic" && (batch.Count >= batch.Limit || batch.Characters >= batch.MaxCharacters || batch.Tokens >= batch.MaxTokens) {
		batch.Trigger = "capacity"
	} else if batch.Trigger == "periodic" && len(batch.Items) == maintenanceBatchLimit {
		batch.Trigger = "accumulation"
	}
	if _, err := r.pool.Exec(ctx, `UPDATE memory_maintenance_jobs SET trigger_kind=$2,items_examined=$3
 WHERE id=$1 AND status='running'`, batch.Claim, batch.Trigger, len(batch.Items)); err != nil {
		return batch, err
	}
	return batch, nil
}

func (r *Repo) ReserveDreamTokens(ctx context.Context, claim string, bound int) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('memory-maintenance-budget',0))`); err != nil {
		return err
	}
	result, err := tx.Exec(ctx, `UPDATE memory_maintenance_jobs
 SET reserved_tokens=$2 WHERE id=$1 AND status='running' AND reserved_tokens=0
 AND (SELECT COALESCE(sum(COALESCE(input_tokens+output_tokens,reserved_tokens)),0) FROM memory_maintenance_jobs
  WHERE created_at>=date_trunc('day',clock_timestamp(),'UTC'))+$2<=$3`, claim, bound, r.maintenance.DailyTokens)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return fmt.Errorf("memory maintenance: daily model budget exhausted or claim unavailable")
	}
	return tx.Commit(ctx)
}

func (r *Repo) RecordDreamUsage(ctx context.Context, claim string, input, output int) error {
	_, err := r.pool.Exec(ctx, `UPDATE memory_maintenance_jobs SET input_tokens=$2,output_tokens=$3
 WHERE id=$1 AND status='running' AND reserved_tokens>0`, claim, input, output)
	return err
}

func (r *Repo) ValidateMaintenanceBatch(ctx context.Context, batch domain.MaintenanceBatch) error {
	var claimed bool
	if err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM memory_maintenance_runs
 WHERE claim=$1 AND lease_until>clock_timestamp())`, batch.Claim).Scan(&claimed); err != nil {
		return err
	}
	if !claimed {
		return fmt.Errorf("memory maintenance: claim expired")
	}
	current := domain.MaintenanceBatch{Scope: batch.Scope}
	var err error
	if batch.Scope.Kind == maintenanceProfile {
		err = r.loadProfileMaintenance(ctx, &current)
	} else {
		err = r.loadConversationMaintenance(ctx, &current)
	}
	if err != nil {
		return err
	}
	reviewable := make(map[string]domain.MaintenanceItem, len(current.Items))
	for _, item := range current.Items {
		reviewable[item.ID] = item
	}
	for _, item := range batch.Items {
		newest := reviewable[item.ID]
		if newest.Revision != item.Revision || newest.EvidenceText != item.EvidenceText {
			return fmt.Errorf("memory maintenance: evidence changed")
		}
	}
	return nil
}

func (r *Repo) loadConversationMaintenance(ctx context.Context, out *domain.MaintenanceBatch) error {
	if err := r.pool.QueryRow(ctx, `SELECT count(*),COALESCE(sum(char_length(content)),0),COALESCE(sum(octet_length(content)),0) FROM memories m JOIN conversations g ON g.bot_id=m.bot_id
 WHERE g.bot_id=$1 AND g.target_id=$2 AND g.kind=$3 AND `+dreamMemoryScope+` AND m.status IN ('candidate','active')
 AND (m.expires_at IS NULL OR m.expires_at>statement_timestamp())`,
		out.Scope.BotID, out.Scope.GroupID, out.Scope.SourceKind).Scan(&out.Count, &out.Characters, &out.Tokens); err != nil {
		return err
	}
	rows, err := r.pool.Query(ctx, `
 SELECT m.memory_id::text,`+groupMemoryRevision+`,m.content,`+learningValue+`,`+primaryLearningEvidence+`,COALESCE(m.category,''),m.status,
   COALESCE(m.subject_type,'unknown'),COALESCE(m.subject_id,''),COALESCE(m.evidence_kind,''),m.fact_key IS NULL,
   GREATEST(1,(SELECT count(*) FROM memory_fact_sources f WHERE f.memory_id=m.memory_id)),
   m.updated_at,m.expires_at,m.recall_count,m.effective_use_count,m.last_effective_use_at
 FROM memories m JOIN conversations g ON g.bot_id=m.bot_id `+dreamScopePolicies+`
 WHERE g.bot_id=$1 AND g.target_id=$2 AND g.kind=$3 AND `+dreamMemoryScope+` AND m.status IN ('candidate','active','superseded')
 AND NOT `+groupMemoryPinProtection+` AND `+groupMaintenanceReadable+` AND `+dreamMemorySourceAllowed()+`
 AND (m.maintenance_reviewed_at IS NULL OR m.maintenance_reviewed_at < statement_timestamp()-make_interval(secs=>$4))
 ORDER BY m.maintenance_reviewed_at NULLS FIRST,m.updated_at,m.memory_id LIMIT $5`, out.Scope.BotID, out.Scope.GroupID, out.Scope.SourceKind, r.maintenance.ReviewInterval.D().Seconds(), maintenanceBatchLimit)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item domain.MaintenanceItem
		var expires, lastUsed sql.NullTime
		if err := rows.Scan(&item.ID, &item.Revision, &item.Content, &item.Value, &item.EvidenceText, &item.Category, &item.State, &item.SubjectType, &item.SubjectID, &item.EvidenceKind, &item.Compressible, &item.Evidence, &item.UpdatedAt, &expires, &item.ReadCount, &item.UseCount, &lastUsed); err != nil {
			return err
		}
		item.ExpiresAt = expires.Time
		item.LastUsedAt = lastUsed.Time
		out.Items = append(out.Items, item)
	}
	return rows.Err()
}

func (r *Repo) FinishMemoryMaintenance(ctx context.Context, batch domain.MaintenanceBatch, decisions []domain.MaintenanceDecision, code string) error {
	err := r.settleDream(ctx, batch, decisions, code)
	if err != nil && code == "" && ctx.Err() == nil {
		if recordErr := r.settleDream(ctx, batch, nil, "apply_failed"); recordErr != nil {
			return errors.Join(err, recordErr)
		}
	}
	return err
}

func (r *Repo) settleDream(ctx context.Context, batch domain.MaintenanceBatch, decisions []domain.MaintenanceDecision, code string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = LockMemoryMutation(ctx, tx, batch.Scope.BotID); err != nil {
		return err
	}
	delay := r.maintenance.ReviewInterval.D()
	if code != "" {
		delay = 5 * time.Minute
	} else if len(batch.Items) == maintenanceBatchLimit {
		delay = 15 * time.Second
	}
	result, err := tx.Exec(ctx, `
 UPDATE memory_maintenance_runs SET claim=NULL,lease_until=NULL,
 next_review_at=CASE WHEN requested_trigger='' THEN clock_timestamp()+make_interval(secs=>$2) ELSE clock_timestamp() END
 WHERE claim=$1 AND lease_until>clock_timestamp()`, batch.Claim, delay.Seconds())
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return fmt.Errorf("memory maintenance: claim expired")
	}
	status, counts := "failed", map[domain.DreamOperation]int{}
	if code == "" {
		status = "succeeded"
		if len(batch.Items) > 0 {
			if err = scopeinfra.LockMemoryAuthorization(ctx, tx, batch.Scope.BotID, batch.Scope.SourceKind, batch.Scope.GroupID); err != nil {
				return err
			}
			if batch.Scope.Kind == maintenanceProfile {
				err = r.finishProfileMaintenance(ctx, tx, batch, decisions, counts)
			} else {
				err = r.finishConversationMaintenance(ctx, tx, batch, decisions, counts)
			}
			if err != nil {
				return err
			}
		}
	}
	raw, err := json.Marshal(counts)
	if err != nil {
		return err
	}
	var changed int
	for operation, count := range counts {
		if operation != domain.DreamKeep {
			changed += count
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE memory_maintenance_jobs SET status=$2,error_code=$3,finished_at=clock_timestamp(),
 items_changed=$4,action_counts=$5 WHERE id=$1 AND status='running'`, batch.Claim, status, code, changed, string(raw)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func dreamDecisions(decisions []domain.MaintenanceDecision) map[string]domain.MaintenanceDecision {
	selected := make(map[string]domain.MaintenanceDecision, len(decisions))
	for _, decision := range decisions {
		selected[decision.ID] = decision
	}
	return selected
}

func markDreamEvent(ctx context.Context, tx *db.Tx, batch domain.MaintenanceBatch, id string, decision domain.MaintenanceDecision, counts map[domain.DreamOperation]int) error {
	counts[decision.Operation]++
	if decision.Operation == domain.DreamKeep {
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO memory_events(id,job_id,bot_id,memory_id,related_memory_id,operation)
 VALUES(gen_random_uuid(),$1,$2,$3,NULLIF($4,'')::uuid,$5)`, batch.Claim, batch.Scope.BotID, id, decision.TargetID, decision.Operation); err != nil {
		return err
	}
	return nil
}

func (r *Repo) finishConversationMaintenance(ctx context.Context, tx *db.Tx, batch domain.MaintenanceBatch, decisions []domain.MaintenanceDecision, counts map[domain.DreamOperation]int) error {
	selected := dreamDecisions(decisions)
	if err := lockDreamConversationItems(ctx, tx, batch); err != nil {
		return err
	}
	for _, item := range batch.Items {
		decision := selected[item.ID]
		if decision.Operation == "" {
			decision.Operation = domain.DreamKeep
		}
		if err := r.applyConversationDream(ctx, tx, batch, item, decision); err != nil {
			return err
		}
		if err := markDreamEvent(ctx, tx, batch, item.ID, decision, counts); err != nil {
			return err
		}
	}
	return nil
}

func lockDreamConversationItems(ctx context.Context, tx *db.Tx, batch domain.MaintenanceBatch) error {
	for _, item := range batch.Items {
		var id string
		err := tx.QueryRow(ctx, `
 SELECT m.memory_id::text FROM memories m JOIN conversations g ON g.bot_id=m.bot_id `+dreamScopePolicies+`
 WHERE m.memory_id=$1 AND g.bot_id=$2 AND g.target_id=$3 AND g.kind=$4
 AND `+dreamMemoryScope+` AND (`+groupMemoryRevision+`)=$5
 AND m.status IN ('candidate','active','superseded') AND NOT `+groupMemoryPinProtection+`
 AND `+groupMaintenanceReadable+` AND `+dreamMemorySourceAllowed()+` FOR UPDATE OF m`,
			item.ID, batch.Scope.BotID, batch.Scope.GroupID, batch.Scope.SourceKind, item.Revision).Scan(&id)
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) applyConversationDream(ctx context.Context, tx *db.Tx, batch domain.MaintenanceBatch, item domain.MaintenanceItem, decision domain.MaintenanceDecision) error {
	if _, err := tx.Exec(ctx, `UPDATE memories SET maintenance_reviewed_at=clock_timestamp() WHERE memory_id=$1`, item.ID); err != nil {
		return err
	}
	switch decision.Operation {
	case domain.DreamKeep:
		return nil
	case domain.DreamArchive:
		if _, err := tx.Exec(ctx, `UPDATE memories SET archive_previous_status=status,status='archived',archived_at=clock_timestamp(),
 purge_after=clock_timestamp()+make_interval(secs=>$3),archive_reason=$2,updated_at=clock_timestamp(),authorization_version=authorization_version+1
 WHERE memory_id=$1`, item.ID, decision.Reason, r.maintenance.ArchiveRetention.D().Seconds()); err != nil {
			return err
		}
	case domain.DreamForget:
		return forgetDreamMemory(ctx, tx, item.ID, true)
	case domain.DreamUpdate, domain.DreamMerge:
		if err := supersedeDreamMemory(ctx, tx, batch, item.ID, decision); err != nil {
			return err
		}
	case domain.DreamCompress:
		if err := compressDreamMemory(ctx, tx, batch, item.ID, decision.Content); err != nil {
			return err
		}
	}
	return invalidateStaleConsent(ctx, tx, item.ID)
}

func supersedeDreamMemory(ctx context.Context, tx *db.Tx, batch domain.MaintenanceBatch, id string, decision domain.MaintenanceDecision) error {
	var sameScope bool
	if err := tx.QueryRow(ctx, `SELECT old.source_conversation_id IS NOT NULL AND old.source_conversation_id=next.source_conversation_id
   AND old.bot_id=next.bot_id AND old.visibility=next.visibility AND old.owner_key=next.owner_key
   AND old.subject_type=next.subject_type AND old.subject_id=next.subject_id
   AND ($3<>'UPDATE' OR old.subject_type NOT IN ('user','relationship'))
   AND old.evidence_kind IS NOT DISTINCT FROM next.evidence_kind
   AND old.fact_key IS NOT DISTINCT FROM next.fact_key
   AND COALESCE(old.structured_content @> '{"profile":true}',false)=COALESCE(next.structured_content @> '{"profile":true}',false)
   AND COALESCE(old.structured_content @> '{"portable":true}',false)=COALESCE(next.structured_content @> '{"portable":true}',false)
   AND (old.category IS NOT DISTINCT FROM next.category OR ($3='MERGE' AND
     `+learnedStrong("old")+` AND `+learnedStrong("next")+`))
 FROM memories old JOIN memories next ON next.memory_id=$2 WHERE old.memory_id=$1 AND next.status='active'`, id, decision.TargetID, decision.Operation).Scan(&sameScope); err != nil {
		return err
	}
	if !sameScope {
		return fmt.Errorf("memory maintenance: conflicting replacement scope")
	}
	if decision.Operation == domain.DreamMerge {
		if err := mergeDreamEvidence(ctx, tx, id, decision.TargetID); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(ctx, `INSERT INTO memory_replacements(replacement_id,bot_id,new_memory_id,old_memory_id,actor,reason,idempotency_key)
 VALUES(gen_random_uuid(),$1,$2,$3,'memory_maintenance',$4,$5)`, batch.Scope.BotID, decision.TargetID, id, string(decision.Operation), batch.Claim+":"+id); err != nil {
		return err
	}
	if err := recordDreamOrigins(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE memories SET status='superseded',updated_at=clock_timestamp(),authorization_version=authorization_version+1
 WHERE memory_id=$1`, id); err != nil {
		return err
	}
	if err := invalidateStaleConsent(ctx, tx, id); err != nil {
		return err
	}
	return invalidateStaleConsent(ctx, tx, decision.TargetID)
}

func mergeDreamEvidence(ctx context.Context, tx *db.Tx, id, target string) error {
	var contributed int
	err := tx.QueryRow(ctx, `
 WITH next_sources AS MATERIALIZED (
   SELECT f.message_id,f.authorization_event_id,f.expires_at,
     COALESCE(old.structured_content->'explicit_request_sources' @> jsonb_build_array(f.message_id),false) AS explicit
   FROM memories old JOIN memories next ON next.memory_id=$2
   JOIN LATERAL (
     SELECT link.message_id,link.authorization_event_id,link.expires_at FROM memory_fact_sources link WHERE link.memory_id=old.memory_id
     UNION ALL
     SELECT source.id,source.memory_authorization_event_id,old.expires_at
     FROM messages source WHERE old.fact_key IS NULL AND NOT COALESCE(old.structured_content @> '{"profile":true}',false)
     AND source.id=old.source_message_id AND source.conversation_id=old.source_conversation_id
     AND NOT EXISTS(SELECT 1 FROM memory_fact_sources link WHERE link.memory_id=old.memory_id AND link.message_id=source.id)
   ) f ON true`+factSourceJoins+`
   WHERE old.memory_id=$1 AND next.source_conversation_id=c.id AND old.bot_id=s.bot_id
   AND (old.subject_type='group' AND c.kind='group' AND c.target_id::text=old.subject_id
     OR old.subject_type='user' AND s.sender_id::text=old.subject_id
     OR old.subject_type='relationship' AND concat(s.bot_id,':',s.sender_id)=old.subject_id)`+factSourceConditions+`
 ), linked AS (
   INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id,expires_at)
   SELECT gen_random_uuid(),$2,message_id,authorization_event_id,expires_at FROM next_sources
   ON CONFLICT(memory_id,message_id) DO NOTHING
 ), updated AS (
   UPDATE memories m SET updated_at=clock_timestamp(),authorization_version=authorization_version+1,
     expires_at=CASE WHEN m.expires_at IS NULL OR EXISTS(SELECT 1 FROM next_sources WHERE expires_at IS NULL)
                    THEN NULL ELSE GREATEST(m.expires_at,(SELECT MAX(expires_at) FROM next_sources)) END,
     structured_content=COALESCE(m.structured_content,'{}'::jsonb) || jsonb_build_object('explicit_request_sources',
       (SELECT COALESCE(jsonb_agg(DISTINCT message_id),'[]'::jsonb) FROM (
          SELECT jsonb_array_elements(COALESCE(m.structured_content->'explicit_request_sources','[]'::jsonb)) AS message_id
          UNION ALL SELECT to_jsonb(message_id) FROM next_sources WHERE explicit
        ) sources))
   WHERE m.memory_id=$2 AND EXISTS(SELECT 1 FROM next_sources)
 )
 SELECT count(*) FROM next_sources`, id, target).Scan(&contributed)
	if err != nil {
		return err
	}
	if contributed == 0 {
		return fmt.Errorf("memory maintenance: merge has no current source evidence")
	}
	return nil
}

func compressDreamMemory(ctx context.Context, tx *db.Tx, batch domain.MaintenanceBatch, id string, content string) error {
	content = strings.TrimSpace(content)
	var memory domain.Memory
	var structured bool
	if err := tx.QueryRow(ctx, `SELECT visibility,owner_key,COALESCE(subject_type,''),COALESCE(subject_id,''),
 fact_key IS NOT NULL OR COALESCE(structured_content @> '{"profile":true}',false)
 FROM memories WHERE memory_id=$1`, id).Scan(&memory.Visibility, &memory.OwnerKey, &memory.SubjectType, &memory.SubjectID, &structured); err != nil {
		return err
	}
	if structured {
		return fmt.Errorf("memory maintenance: compression requires unstructured evidence")
	}
	if err := recordDreamOrigins(ctx, tx, id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE memories SET content=$2,dedupe_key=$3,updated_at=clock_timestamp(),authorization_version=authorization_version+1
 WHERE memory_id=$1`, id, content, domain.ComputeDedupeKey(batch.Scope.BotID, memory.Visibility, memory.OwnerKey, memory.SubjectType, memory.SubjectID, content))
	return err
}

func recordDreamOrigins(ctx context.Context, tx *db.Tx, id string) error {
	_, err := tx.Exec(ctx, `INSERT INTO forgotten_memory_origins(id,memory_id,message_id,category,subject_type,subject_id)
 SELECT gen_random_uuid(),m.memory_id,s.message_id,COALESCE(m.category,''),COALESCE(m.subject_type,''),COALESCE(m.subject_id,'')
 FROM memories m JOIN LATERAL (
   SELECT m.source_message_id AS message_id WHERE m.source_message_id IS NOT NULL
   UNION SELECT f.message_id FROM memory_fact_sources f WHERE f.memory_id=m.memory_id
 ) s ON true WHERE m.memory_id=$1 ON CONFLICT(memory_id,message_id) DO NOTHING`, id)
	return err
}

func groupMemoryFingerprint(botID, ownerKey, subjectType, subjectID, content string) string {
	return "encode(sha256(convert_to(jsonb_build_array(" + botID + "::bigint::text, " + ownerKey + ", COALESCE(" + subjectType + ",''), COALESCE(" + subjectID + ",''), btrim(" + content + "))::text,'UTF8')),'hex')"
}

func (r *Repo) PurgeMemoryArchives(ctx context.Context) error {
	if err := r.archiveInactiveMemory(ctx); err != nil {
		return err
	}
	rows, err := r.pool.Query(ctx, `
 SELECT m.memory_id::text,m.bot_id FROM memories m WHERE m.visibility IN ('group','conversation','private_user')
 AND NOT COALESCE(m.structured_content @> '{"profile":true}',false) AND m.status='archived' AND m.purge_after<=statement_timestamp() ORDER BY m.purge_after,m.memory_id LIMIT 100`)
	if err != nil {
		return err
	}
	type expired struct {
		id    string
		botID int64
	}
	var entries []expired
	for rows.Next() {
		var item expired
		if err = rows.Scan(&item.id, &item.botID); err != nil {
			rows.Close()
			return err
		}
		entries = append(entries, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range entries {
		if err = r.purgeDreamMemory(ctx, item.botID, item.id); err != nil {
			return err
		}
	}
	return r.purgeProfileArchives(ctx)
}

func (r *Repo) purgeDreamMemory(ctx context.Context, botID int64, id string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = LockMemoryMutation(ctx, tx, botID); err != nil {
		return err
	}
	if err = forgetDreamMemory(ctx, tx, id, false); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func forgetDreamMemory(ctx context.Context, tx *db.Tx, id string, permanent bool) error {
	var visibility domain.Visibility
	err := tx.QueryRow(ctx, `SELECT visibility FROM memories WHERE memory_id=$1 AND NOT pinned
 AND ($2 OR (status='archived' AND purge_after<=statement_timestamp()))`, id, permanent).Scan(&visibility)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if visibility == domain.VisibilityGroup {
		return forgetGroupMemory(ctx, tx, id, permanent)
	}
	if err := recordDreamOrigins(ctx, tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM memories WHERE memory_id=$1`, id); err != nil {
		return err
	}
	return invalidateStaleConsent(ctx, tx, id)
}

func forgetGroupMemory(ctx context.Context, tx *db.Tx, id string, permanent bool) error {
	_, err := tx.Exec(ctx, `
 WITH candidates AS (
   SELECT * FROM memories m WHERE m.memory_id=$1 AND m.visibility='group'
     AND ($2 OR (m.status='archived' AND NOT m.pinned AND m.purge_after<=statement_timestamp()))
 ), sealed AS (
   INSERT INTO forgotten_memory_origins(id,memory_id,message_id,category,subject_type,subject_id)
   SELECT gen_random_uuid(),m.memory_id,s.message_id,COALESCE(m.category,''),COALESCE(m.subject_type,''),COALESCE(m.subject_id,'')
   FROM candidates m JOIN LATERAL (
      SELECT m.source_message_id AS message_id WHERE m.source_message_id IS NOT NULL
      UNION SELECT f.message_id FROM memory_fact_sources f WHERE f.memory_id=m.memory_id
   ) s ON true ON CONFLICT(memory_id,message_id) DO NOTHING
 ), gone AS (
   DELETE FROM memories m WHERE m.memory_id IN (SELECT memory_id FROM candidates)
   RETURNING `+groupMemoryFingerprint("m.bot_id", "m.owner_key", "m.subject_type", "m.subject_id", "m.content")+` AS fingerprint,m.archive_reason
 )
 INSERT INTO forgotten_memories(id,kind,fingerprint,reason,permanent)
 SELECT gen_random_uuid(),'group',fingerprint,CASE WHEN $2 THEN 'manual' ELSE COALESCE(archive_reason,'manual') END,$2 FROM gone
 ON CONFLICT(kind,fingerprint) DO UPDATE SET permanent=forgotten_memories.permanent OR EXCLUDED.permanent,
   forgotten_at=clock_timestamp(),reason=EXCLUDED.reason`, id, permanent)
	if err != nil {
		return err
	}
	return invalidateStaleConsent(ctx, tx, id)
}

func (r *Repo) GroupMemoryLifecycle(ctx context.Context, botID, groupID int64, id string, expectedUpdatedAt time.Time, action domain.MemoryAction) error {
	if _, err := uuid.Parse(id); err != nil {
		return memoryapp.ErrInvalidID
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = LockMemoryMutation(ctx, tx, botID); err != nil {
		return err
	}
	if err = scopeinfra.LockMemoryAuthorization(ctx, tx, botID, "group", groupID); err != nil {
		return err
	}
	var status, previous string
	var pinned, restorable bool
	var updated time.Time
	err = tx.QueryRow(ctx, `
 SELECT m.status,COALESCE(m.archive_previous_status,''),m.pinned,m.updated_at,
   (m.expires_at IS NULL OR m.expires_at>statement_timestamp()) AND
   (m.purge_after IS NULL OR m.purge_after>statement_timestamp())
 FROM memories m JOIN (SELECT $2::bigint bot_id,$3::bigint group_id) g ON g.bot_id=m.bot_id `+groupMaintenancePolicies+`
 WHERE m.memory_id=$1 AND m.visibility='group' AND m.owner_key=g.group_id::text
 AND `+groupMaintenanceReadable+` AND `+groupMemorySourceAllowed("m")+` FOR UPDATE OF m`, id, botID, groupID).Scan(&status, &previous, &pinned, &updated, &restorable)
	if errors.Is(err, sql.ErrNoRows) {
		return memoryapp.ErrMemoryNotFound
	}
	if err != nil {
		return err
	}
	if !expectedUpdatedAt.Equal(updated) {
		return memoryapp.ErrMemoryStatusConflict
	}
	switch action {
	case domain.MemoryPin, domain.MemoryUnpin:
		if status != "active" && status != "candidate" {
			return memoryapp.ErrMemoryStatusConflict
		}
		if pinned == (action == domain.MemoryPin) {
			return tx.Commit(ctx)
		}
		_, err = tx.Exec(ctx, `UPDATE memories SET pinned=$2,updated_at=clock_timestamp() WHERE memory_id=$1 AND pinned<>$2`, id, action == domain.MemoryPin)
	case domain.MemoryArchive:
		if pinned || status != "active" && status != "candidate" && status != "superseded" {
			return memoryapp.ErrMemoryStatusConflict
		}
		_, err = tx.Exec(ctx, `UPDATE memories SET archive_previous_status=status,status='archived',archive_reason='manual',
   archived_at=clock_timestamp(),purge_after=clock_timestamp()+make_interval(secs=>$2),updated_at=clock_timestamp(),
   authorization_version=authorization_version+1 WHERE memory_id=$1`, id, r.maintenance.ArchiveRetention.D().Seconds())
	case domain.MemoryRestore:
		if status != "archived" || !restorable || previous != "active" && previous != "candidate" && previous != "superseded" {
			return memoryapp.ErrMemoryStatusConflict
		}
		if previous == "active" || previous == "candidate" {
			if err = r.checkGroupCapacityForMove(ctx, tx, domain.Memory{
				BotID: botID, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(groupID, 10),
			}, domain.Memory{}); err != nil {
				return err
			}
		}
		var conflict bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM memories current JOIN memories archived ON archived.memory_id=$1
   WHERE current.bot_id=archived.bot_id AND current.visibility=archived.visibility AND current.owner_key=archived.owner_key
   AND current.status IN ('candidate','active') AND
   (current.dedupe_key=archived.dedupe_key OR current.fact_key=archived.fact_key))`, id).Scan(&conflict)
		if err != nil {
			return err
		}
		if conflict {
			return memoryapp.ErrMemoryStatusConflict
		}
		_, err = tx.Exec(ctx, `UPDATE memories SET status=archive_previous_status,archive_previous_status=NULL,archive_reason=NULL,
   archived_at=NULL,purge_after=NULL,maintenance_reviewed_at=clock_timestamp(),updated_at=clock_timestamp(),
   authorization_version=authorization_version+1 WHERE memory_id=$1`, id)
	case domain.MemoryForget:
		if err = forgetProfileCopyOfGroupMemory(ctx, tx, id); err != nil {
			return err
		}
		err = forgetGroupMemory(ctx, tx, id, true)
	default:
		return memoryapp.ErrMemoryInvalid
	}
	if err != nil {
		return err
	}
	if action == domain.MemoryArchive {
		if err = invalidateStaleConsent(ctx, tx, id); err != nil {
			return err
		}
	}
	if err := recordConsoleMemoryEvent(ctx, tx, botID, id, strings.ToUpper(string(action))); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *Repo) checkGroupCapacityForMove(ctx context.Context, tx *db.Tx, memory, previous domain.Memory) error {
	if memory.Visibility != domain.VisibilityGroup || previous.Visibility == memory.Visibility && previous.OwnerKey == memory.OwnerKey {
		return nil
	}
	var allowed bool
	err := tx.QueryRow(ctx, `SELECT count(*)<$3 FROM memories m
 WHERE bot_id=$1 AND visibility='group' AND owner_key=$2 AND status IN ('active','candidate')
 AND (expires_at IS NULL OR expires_at>statement_timestamp())`,
		memory.BotID, memory.OwnerKey, r.maintenance.GroupCapacity).Scan(&allowed)
	if err == nil && !allowed {
		return memoryapp.ErrMemoryStatusConflict
	}
	return err
}

func (r *Repo) memoryStorageAllows(ctx context.Context, tx *db.Tx, botID int64, conversationID, content string) (bool, error) {
	var allowed bool
	err := tx.QueryRow(ctx, `
 SELECT COALESCE(sum(octet_length(content)),0)+octet_length($3)<=$4
 AND COALESCE(sum(char_length(content)) FILTER (WHERE source_conversation_id=$2 AND status IN ('active','candidate')),0)+char_length($3)<=$5
 AND COALESCE(sum(octet_length(content)) FILTER (WHERE source_conversation_id=$2 AND status IN ('active','candidate')),0)+octet_length($3)<=$6
 FROM memories WHERE bot_id=$1`, botID, conversationID, content,
		r.maintenance.BotStorageTokens, r.maintenance.StorageCharacters, r.maintenance.StorageTokens).Scan(&allowed)
	return allowed, err
}

func groupMaintenanceAdmission(ctx context.Context, tx *db.Tx, memory domain.Memory, capacity int) (bool, error) {
	if memory.Visibility != domain.VisibilityGroup {
		return true, nil
	}
	var canInsert bool
	err := tx.QueryRow(ctx, `
 SELECT NOT EXISTS (
  SELECT 1 FROM forgotten_memories x JOIN messages s ON s.id=$6
  WHERE x.kind='group' AND x.fingerprint=`+groupMemoryFingerprint("$1", "$2::text", "$3::text", "$4::text", "$5::text")+`
  AND (x.permanent OR s.created_at<=x.forgotten_at)
 ) AND NOT EXISTS(
  SELECT 1 FROM memories m WHERE m.bot_id=$1::bigint AND m.visibility='group' AND m.owner_key=$2 AND m.status='archived'
  AND m.subject_type=$3 AND m.subject_id=$4 AND m.content=$5
 ) AND (
  SELECT count(*) FROM memories m WHERE m.bot_id=$1::bigint AND m.visibility='group' AND m.owner_key=$2 AND m.status IN ('candidate','active')
 AND (m.expires_at IS NULL OR m.expires_at>statement_timestamp())
 ) < $7`, memory.BotID, memory.OwnerKey, memory.SubjectType, memory.SubjectID, memory.Content, memory.SourceMessageID, capacity).Scan(&canInsert)
	return canInsert, err
}

type maintenanceUse struct {
	id        string
	effective bool
}

func (r *Repo) EnableMemoryUsage() {
	r.recallUses = make(chan maintenanceUse, 1024)
}

func (r *Repo) NoteMemoryRead(id string) {
	r.noteMaintenanceUse(maintenanceUse{id: id})
}

func (r *Repo) NoteEffectiveMemoryUse(id string) {
	r.noteMaintenanceUse(maintenanceUse{id: id, effective: true})
}

func (r *Repo) noteMaintenanceUse(use maintenanceUse) {
	select {
	case r.recallUses <- use:
	default:
	}
}

func (r *Repo) flushMemoryUsage(ctx context.Context) error {
	counts := make(map[maintenanceUse]int64)
collect:
	for range 1024 {
		select {
		case use := <-r.recallUses:
			counts[use]++
		default:
			break collect
		}
	}
	for use, n := range counts {
		if _, err := r.pool.Exec(ctx, `UPDATE memories SET
 recall_count=recall_count+CASE WHEN $3 THEN 0 ELSE $2 END,
 last_recalled_at=CASE WHEN $3 THEN last_recalled_at ELSE clock_timestamp() END,
 effective_use_count=effective_use_count+CASE WHEN $3 THEN $2 ELSE 0 END,
 last_effective_use_at=CASE WHEN $3 THEN clock_timestamp() ELSE last_effective_use_at END
 WHERE memory_id=$1 AND status='active'`, use.id, n, use.effective); err != nil {
			return fmt.Errorf("memory maintenance: record recall count: %w", err)
		}
	}
	return nil
}

const inactiveGroupMemory = `m.visibility='group' AND m.origin='extraction' AND NOT m.pinned
 AND m.status IN ('active','candidate','superseded')
 AND (m.status='superseded' OR NOT `

func inactiveGroupMemoryPredicate() string {
	return inactiveGroupMemory + groupMemorySourceWhere("m", currentFactSourceConditions) + ")"
}

const inactiveProfileMemory = `f.archived_at IS NULL AND NOT f.pinned AND NOT f.forget
 AND (f.superseded_at IS NOT NULL OR NOT EXISTS (
    SELECT 1 FROM messages s` + memoryEvidenceScopeJoins + `
    WHERE s.id=f.source_message_id AND s.bot_id=f.bot_id AND s.sender_id=f.user_id
    AND s.memory_authorization_event_id=f.authorization_event_id` + currentFactSourceConditions + `
 ))`

func (r *Repo) archiveInactiveMemory(ctx context.Context) error {
	var botID int64
	err := r.pool.QueryRow(ctx, `
 SELECT bot_id FROM (
 SELECT m.bot_id,m.updated_at AS changed_at FROM memories m WHERE `+inactiveGroupMemoryPredicate()+`
 UNION ALL
 SELECT f.bot_id,f.created_at AS changed_at FROM `+profileRows+` f WHERE `+inactiveProfileMemory+`
 ) inactive ORDER BY changed_at,bot_id LIMIT 1`).Scan(&botID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = LockMemoryMutation(ctx, tx, botID); err != nil {
		return err
	}
	// Source authorization generations never become valid again once revoked.
	// 既有证据的授权代际被撤销后，即使重新授权也不会恢复有效。
	rows, err := tx.Query(ctx, `
 UPDATE memories m SET archive_previous_status=m.status,status='archived',
   archived_at=clock_timestamp(),purge_after=clock_timestamp()+make_interval(secs=>$2),
   archive_reason=CASE WHEN m.status='superseded' THEN 'superseded' ELSE 'source_unavailable' END,
   updated_at=clock_timestamp(),authorization_version=m.authorization_version+1
 WHERE m.memory_id IN (SELECT m.memory_id FROM memories m WHERE m.bot_id=$1 AND `+inactiveGroupMemoryPredicate()+`
   ORDER BY m.updated_at,m.memory_id LIMIT 100)
 RETURNING m.memory_id::text`, botID, r.maintenance.ArchiveRetention.D().Seconds())
	if err != nil {
		return err
	}
	var changed []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		changed = append(changed, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range changed {
		if err = invalidateStaleConsent(ctx, tx, id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `
 UPDATE memories m SET archived_at=clock_timestamp(),updated_at=clock_timestamp(),archive_previous_status=status,status='archived',authorization_version=authorization_version+1,
   purge_after=clock_timestamp()+make_interval(secs=>$2),
   archive_reason=CASE WHEN m.status='superseded' THEN 'superseded' ELSE 'source_unavailable' END
 WHERE m.memory_id IN (SELECT f.id FROM `+profileRows+` f WHERE f.bot_id=$1 AND `+inactiveProfileMemory+`
   ORDER BY f.created_at,f.id LIMIT 100)`, botID, r.maintenance.ArchiveRetention.D().Seconds()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
