package infrastructure

import (
	"context"
	"database/sql"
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

const groupMemoryRevision = `m.xmin::text||':'||COALESCE((
 SELECT md5(string_agg(f.id::text,',' ORDER BY f.id)) FROM memory_fact_sources f
 WHERE f.memory_id=m.memory_id
 ),'')`

const groupMemoryPinProtection = `(m.pinned OR m.origin='manual'
 OR m.content LIKE '本人自述：我叫%' OR m.content LIKE '本人自述：我希望被称为%')`

// groupMemorySourceAllowed also covers unstructured group extractions, which have no fact_sources row.
// groupMemorySourceAllowed 同时核对没有 fact_sources 行的非结构化群记忆抽取。
func groupMemorySourceAllowed(alias string) string {
	return groupMemorySourceWhere(alias, factSourceConditions)
}

func groupMemorySourceWhere(alias, sourceConditions string) string {
	return `(CASE WHEN ` + alias + `.origin='manual' THEN (
    (` + alias + `.source_message_id IS NULL AND ` + alias + `.source_sender_id IS NULL AND ` + alias + `.source NOT LIKE 'message:%')
    OR EXISTS(SELECT 1 FROM messages s JOIN conversations c ON c.id=s.conversation_id AND c.bot_id=s.bot_id
        WHERE s.id=` + alias + `.source_message_id AND c.bot_id=` + alias + `.bot_id
        AND c.kind='group' AND c.target_id::text=` + alias + `.owner_key
        AND s.direction='incoming' AND s.control_kind='' AND s.sender_id>0 AND s.sender_id<>s.bot_id
        AND (` + alias + `.source_sender_id IS NULL OR s.sender_id=` + alias + `.source_sender_id)
        AND NOT EXISTS(SELECT 1 FROM group_source_recalls recall WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id
            AND recall.platform_message_id=s.platform_message_id AND recall.sender_id=s.sender_id)))
 WHEN ` + alias + `.fact_key IS NOT NULL THEN ` + factSupportPredicateWhere(alias, "", "", sourceConditions) + ` ELSE EXISTS(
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
 SELECT gen_random_uuid(),'group',g.bot_id,g.group_id FROM (
   SELECT DISTINCT c.bot_id,c.target_id group_id FROM conversations c JOIN memories m
   ON m.bot_id=c.bot_id AND m.owner_key=c.target_id::text
   WHERE c.kind='group' AND m.visibility='group' AND m.status IN ('candidate','active','superseded')
     AND m.origin='extraction' AND NOT m.pinned
 ) g `+groupMaintenancePolicies+`
 WHERE `+groupMaintenanceReadable+`
 ON CONFLICT(kind,bot_id,group_id,user_id) DO NOTHING`); err != nil {
		return domain.MaintenanceBatch{}, err
	}
	if err := r.registerProfileMaintenance(ctx); err != nil {
		return domain.MaintenanceBatch{}, err
	}
	var out domain.MaintenanceBatch
	err := r.pool.QueryRow(ctx, `
 UPDATE memory_maintenance_runs SET claim=gen_random_uuid(),lease_until=clock_timestamp()+interval '2 minutes'
 WHERE id=(SELECT id FROM memory_maintenance_runs WHERE next_review_at<=clock_timestamp()
     AND (lease_until IS NULL OR lease_until<clock_timestamp())
     ORDER BY next_review_at,id FOR UPDATE SKIP LOCKED LIMIT 1)
 RETURNING kind,bot_id,group_id,user_id,claim::text`).Scan(&out.Scope.Kind, &out.Scope.BotID, &out.Scope.GroupID, &out.Scope.UserID, &out.Claim)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Scope.SourceKind = maintenanceGroup
	if sourceKind, ok := strings.CutPrefix(out.Scope.Kind, "profile_"); ok {
		out.Scope.Kind = maintenanceProfile
		out.Scope.SourceKind = sourceKind
		out.Limit = r.MaintenanceCapacity(maintenanceProfile)
		err = r.loadProfileMaintenance(ctx, &out)
		return out, err
	}
	out.Limit = r.MaintenanceCapacity(maintenanceGroup)
	err = r.loadGroupMaintenance(ctx, &out)
	return out, err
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
		err = r.loadGroupMaintenance(ctx, &current)
	}
	if err != nil {
		return err
	}
	revisions := make(map[string]string, len(current.Items))
	for _, item := range current.Items {
		revisions[item.ID] = item.Revision
	}
	for _, item := range batch.Items {
		if revisions[item.ID] != item.Revision {
			return fmt.Errorf("memory maintenance: evidence changed")
		}
	}
	return nil
}

func (r *Repo) loadGroupMaintenance(ctx context.Context, out *domain.MaintenanceBatch) error {
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM memories WHERE bot_id=$1 AND visibility='group' AND owner_key=$2 AND status IN ('candidate','active')
 AND (expires_at IS NULL OR expires_at>statement_timestamp())`,
		out.Scope.BotID, strconv.FormatInt(out.Scope.GroupID, 10)).Scan(&out.Count); err != nil {
		return err
	}
	rows, err := r.pool.Query(ctx, `
 SELECT m.memory_id::text,`+groupMemoryRevision+`,m.content,COALESCE(m.subject_type,'unknown'),m.status,
   CASE WHEN m.fact_key IS NULL THEN 1 ELSE (SELECT count(*) FROM memory_fact_sources f WHERE f.memory_id=m.memory_id) END,
   m.updated_at,m.expires_at,m.recall_count,m.last_recalled_at
 FROM memories m JOIN (SELECT $1::bigint bot_id,$2::bigint group_id) g ON g.bot_id=m.bot_id
 `+groupMaintenancePolicies+`
 WHERE m.visibility='group' AND m.owner_key=g.group_id::text AND m.status IN ('candidate','active','superseded')
 AND NOT `+groupMemoryPinProtection+` AND `+groupMaintenanceReadable+` AND `+groupMemorySourceAllowed("m")+`
 AND (m.maintenance_reviewed_at IS NULL OR m.maintenance_reviewed_at < statement_timestamp()-make_interval(secs=>$3))
 ORDER BY m.maintenance_reviewed_at NULLS FIRST,m.updated_at,m.memory_id LIMIT $4`, out.Scope.BotID, out.Scope.GroupID, r.maintenance.ReviewInterval.D().Seconds(), maintenanceBatchLimit)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item domain.MaintenanceItem
		var expires, lastUsed sql.NullTime
		if err := rows.Scan(&item.ID, &item.Revision, &item.Content, &item.Category, &item.State, &item.Evidence, &item.UpdatedAt, &expires, &item.UseCount, &lastUsed); err != nil {
			return err
		}
		item.ExpiresAt = expires.Time
		item.LastUsedAt = lastUsed.Time
		out.Items = append(out.Items, item)
	}
	return rows.Err()
}

func (r *Repo) FinishMemoryMaintenance(ctx context.Context, batch domain.MaintenanceBatch, decisions []domain.ArchiveDecision, succeeded bool) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = LockMemoryMutation(ctx, tx, batch.Scope.BotID); err != nil {
		return err
	}
	delay := r.maintenance.ReviewInterval.D()
	if !succeeded {
		delay = 5 * time.Minute
	} else if len(batch.Items) == maintenanceBatchLimit {
		delay = 15 * time.Second
	}
	result, err := tx.Exec(ctx, `
 UPDATE memory_maintenance_runs SET claim=NULL,lease_until=NULL,next_review_at=clock_timestamp()+make_interval(secs=>$2)
 WHERE claim=$1 AND lease_until>clock_timestamp()`, batch.Claim, delay.Seconds())
	if err != nil || result.RowsAffected() != 1 {
		return err
	}
	if succeeded && len(batch.Items) > 0 {
		if err = scopeinfra.LockMemoryAuthorization(ctx, tx, batch.Scope.BotID, batch.Scope.SourceKind, batch.Scope.GroupID); err != nil {
			return err
		}
		if batch.Scope.Kind == maintenanceProfile {
			err = r.finishProfileMaintenance(ctx, tx, batch, decisions)
		} else {
			err = r.finishGroupMaintenance(ctx, tx, batch, decisions)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (r *Repo) finishGroupMaintenance(ctx context.Context, tx *db.Tx, batch domain.MaintenanceBatch, decisions []domain.ArchiveDecision) error {
	selected := make(map[string]domain.ArchiveReason, len(decisions))
	for _, decision := range decisions {
		selected[decision.ID] = decision.Reason
	}
	for _, item := range batch.Items {
		reason := selected[item.ID]
		var changed bool
		err := tx.QueryRow(ctx, `
 UPDATE memories m SET maintenance_reviewed_at=clock_timestamp(),
   archive_previous_status=CASE WHEN $5='' THEN NULL ELSE m.status END,
   status=CASE WHEN $5='' THEN m.status ELSE 'archived' END,
   archived_at=CASE WHEN $5='' THEN NULL ELSE clock_timestamp() END,
   purge_after=CASE WHEN $5='' THEN NULL ELSE clock_timestamp()+make_interval(secs=>$6) END,
   archive_reason=NULLIF($5,''),
   updated_at=CASE WHEN $5='' THEN m.updated_at ELSE clock_timestamp() END,
   authorization_version=m.authorization_version+CASE WHEN $5='' THEN 0 ELSE 1 END
 FROM (SELECT $2::bigint bot_id,$3::bigint group_id) g `+groupMaintenancePolicies+`
 WHERE m.memory_id=$1 AND m.bot_id=g.bot_id AND m.visibility='group' AND m.owner_key=g.group_id::text
 AND (`+groupMemoryRevision+`)=$4 AND m.status IN ('candidate','active','superseded')
 AND NOT `+groupMemoryPinProtection+` AND `+groupMaintenanceReadable+` AND `+groupMemorySourceAllowed("m")+`
 RETURNING m.status='archived'`, item.ID, batch.Scope.BotID, batch.Scope.GroupID, item.Revision, reason, r.maintenance.ArchiveRetention.D().Seconds()).Scan(&changed)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if changed {
			if err = invalidateStaleConsent(ctx, tx, item.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func groupMemoryFingerprint(botID, ownerKey, subjectType, subjectID, content string) string {
	return "encode(sha256(convert_to(jsonb_build_array(" + botID + "::bigint::text, " + ownerKey + ", COALESCE(" + subjectType + ",''), COALESCE(" + subjectID + ",''), btrim(" + content + "))::text,'UTF8')),'hex')"
}

func (r *Repo) PurgeMemoryArchives(ctx context.Context) error {
	if err := r.archiveInactiveMemory(ctx); err != nil {
		return err
	}
	rows, err := r.pool.Query(ctx, `
 SELECT m.memory_id::text,m.bot_id FROM memories m WHERE m.visibility='group'
 AND m.status='archived' AND m.purge_after<=statement_timestamp() ORDER BY m.purge_after,m.memory_id LIMIT 100`)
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
		if err = r.purgeGroupMemory(ctx, item.botID, item.id); err != nil {
			return err
		}
	}
	return r.purgeProfileArchives(ctx)
}

func (r *Repo) purgeGroupMemory(ctx context.Context, botID int64, id string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = LockMemoryMutation(ctx, tx, botID); err != nil {
		return err
	}
	if err = forgetGroupMemory(ctx, tx, id, false); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func forgetGroupMemory(ctx context.Context, tx *db.Tx, id string, permanent bool) error {
	_, err := tx.Exec(ctx, `
 WITH gone AS (
   DELETE FROM memories m WHERE m.memory_id=$1 AND m.visibility='group'
     AND ($2 OR (m.status='archived' AND NOT m.pinned AND m.purge_after<=statement_timestamp()))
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
	id      string
	profile bool
}

func (r *Repo) EnableMemoryUsage() {
	r.recallUses = make(chan maintenanceUse, 1024)
}

func (r *Repo) NoteMemoryUse(memory domain.Memory) {
	if memory.Visibility == domain.VisibilityGroup {
		r.noteMaintenanceUse(maintenanceUse{id: memory.ID})
	}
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
		statement := `UPDATE memories SET recall_count=recall_count+$2,last_recalled_at=clock_timestamp()
 WHERE memory_id=$1 AND status='active'`
		if use.profile {
			statement = `UPDATE personal_profile_observations SET recall_count=recall_count+$2,last_recalled_at=clock_timestamp()
 WHERE id=$1 AND archived_at IS NULL AND superseded_at IS NULL AND NOT forget`
		}
		if _, err := r.pool.Exec(ctx, statement, use.id, n); err != nil {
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
 SELECT f.bot_id,f.created_at AS changed_at FROM personal_profile_observations f WHERE `+inactiveProfileMemory+`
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
 UPDATE personal_profile_observations f SET archived_at=clock_timestamp(),lifecycle_at=clock_timestamp(),
   purge_after=clock_timestamp()+make_interval(secs=>$2),
   archive_reason=CASE WHEN f.superseded_at IS NOT NULL THEN 'superseded' ELSE 'source_unavailable' END
 WHERE f.id IN (SELECT f.id FROM personal_profile_observations f WHERE f.bot_id=$1 AND `+inactiveProfileMemory+`
   ORDER BY f.created_at,f.id LIMIT 100)`, botID, r.maintenance.ArchiveRetention.D().Seconds()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
