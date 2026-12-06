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

const portableProfileScope = "00000000-0000-0000-0000-000000000000"

const profileMaintenanceCandidates = `
 SELECT DISTINCT ON (f.predicate,lower(btrim(f.value)),f.portable)
   f.id::text, f.predicate, f.value,f.portable,f.status,
   GREATEST(f.created_at,f.lifecycle_at) AS changed_at,
   f.expires_at, f.maintenance_reviewed_at,
   count(*) OVER item AS evidence,
   sum(f.recall_count) OVER item AS read_count,
   sum(f.effective_use_count) OVER item AS use_count,
   max(f.last_effective_use_at) OVER item AS last_use,
   string_agg(f.id::text||':'||f.xmin::text,',' ) OVER item_revision AS revision
 FROM ` + profileRows + ` f` + profileEvidenceJoins + `
 WHERE f.bot_id=$1 AND f.user_id=$2 AND c.kind=$3 AND c.target_id=$4
 AND f.bot_id=s.bot_id AND f.user_id=s.sender_id
 AND NOT f.protected AND NOT f.pinned AND NOT f.forget
 AND f.archived_at IS NULL AND f.superseded_at IS NULL` + factSourceConditions + `
 WINDOW item AS (PARTITION BY f.predicate,lower(btrim(f.value)),f.portable),
 item_revision AS (PARTITION BY f.predicate,lower(btrim(f.value)),f.portable ORDER BY f.id RANGE BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)
 ORDER BY f.predicate,lower(btrim(f.value)),f.portable,changed_at DESC,f.id
`

func (r *Repo) registerProfileMaintenance(ctx context.Context) error {
	_, err := r.pool.Exec(ctx, `
 INSERT INTO memory_maintenance_runs(id,kind,bot_id,group_id,user_id)
 SELECT gen_random_uuid(),'profile_'||source_kind,bot_id,target_id,user_id FROM (
   SELECT DISTINCT f.bot_id,c.kind AS source_kind,c.target_id,f.user_id
   FROM `+profileRows+` f`+profileEvidenceJoins+`
   WHERE f.bot_id=s.bot_id AND f.user_id=s.sender_id AND NOT f.protected
   AND NOT f.forget AND NOT f.pinned AND f.superseded_at IS NULL AND f.archived_at IS NULL
   AND (c.kind='group' OR c.kind='private')`+factSourceConditions+`
 ) scopes
 ON CONFLICT(kind,bot_id,group_id,user_id) DO NOTHING`)
	return err
}

func (r *Repo) loadProfileMaintenance(ctx context.Context, batch *domain.MaintenanceBatch) error {
	if err := r.pool.QueryRow(ctx, `
 SELECT count(*),COALESCE(sum(char_length(value)),0),COALESCE(sum(octet_length(value)),0) FROM (
 SELECT DISTINCT f.predicate,lower(btrim(f.value)) AS value,f.portable,c.id
 FROM `+profileRows+` f`+profileEvidenceJoins+`
 WHERE f.bot_id=$1 AND f.user_id=$2 AND s.bot_id=f.bot_id AND s.sender_id=f.user_id
 AND f.archived_at IS NULL AND f.superseded_at IS NULL AND NOT f.forget`+factSourceConditions+`) items`,
		batch.Scope.BotID, batch.Scope.UserID).Scan(&batch.Count, &batch.Characters, &batch.Tokens); err != nil {
		return err
	}
	rows, err := r.pool.Query(ctx, `
 WITH candidates AS (`+profileMaintenanceCandidates+`)
 SELECT id,predicate,value,status,changed_at,expires_at,evidence,revision,read_count,use_count,last_use
 FROM candidates WHERE maintenance_reviewed_at IS NULL OR maintenance_reviewed_at < statement_timestamp()-make_interval(secs=>$5)
 ORDER BY maintenance_reviewed_at NULLS FIRST,changed_at,id LIMIT $6`,
		batch.Scope.BotID, batch.Scope.UserID, batch.Scope.SourceKind, batch.Scope.GroupID, r.maintenance.ReviewInterval.D().Seconds(), maintenanceBatchLimit)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var item domain.MaintenanceItem
		var expires, lastUsed sql.NullTime
		item.Profile, item.SubjectType, item.SubjectID, item.EvidenceKind = true, domain.SubjectUser, strconv.FormatInt(batch.Scope.UserID, 10), domain.EvidenceSelfReport
		if err = rows.Scan(&item.ID, &item.Category, &item.Content, &item.State, &item.UpdatedAt, &expires, &item.Evidence, &item.Revision, &item.ReadCount, &item.UseCount, &lastUsed); err != nil {
			return err
		}
		item.ExpiresAt = expires.Time
		item.LastUsedAt = lastUsed.Time
		batch.Items = append(batch.Items, item)
	}
	return rows.Err()
}

func (r *Repo) finishProfileMaintenance(ctx context.Context, tx *db.Tx, batch domain.MaintenanceBatch, decisions []domain.MaintenanceDecision, counts map[domain.DreamOperation]int) error {
	selected := dreamDecisions(decisions)
	keys := make(map[string]profileLifecycleKeyValue, len(batch.Items))
	for _, item := range batch.Items {
		key, err := readProfileLifecycle(ctx, tx, batch.Scope.BotID, batch.Scope.UserID, batch.Scope.SourceKind, batch.Scope.GroupID, item.ID)
		if err != nil {
			return err
		}
		if key.archived || key.protected || key.pinned {
			return fmt.Errorf("memory maintenance: protected profile memory")
		}
		var current string
		err = tx.QueryRow(ctx, `SELECT revision FROM (`+profileMaintenanceCandidates+`) candidates WHERE id=$5`,
			batch.Scope.BotID, batch.Scope.UserID, batch.Scope.SourceKind, batch.Scope.GroupID, item.ID).Scan(&current)
		if err != nil {
			return err
		}
		if current != item.Revision {
			return fmt.Errorf("memory maintenance: profile revision changed")
		}
		keys[item.ID] = key
	}
	for _, item := range batch.Items {
		key := keys[item.ID]
		decision := selected[item.ID]
		if decision.Operation == "" {
			decision.Operation = domain.DreamKeep
		}
		switch decision.Operation {
		case domain.DreamKeep:
			if _, err := tx.Exec(ctx, `UPDATE memories SET maintenance_reviewed_at=clock_timestamp() WHERE memory_id IN
 (SELECT f.id FROM `+profileRows+` f WHERE `+profileLifecycleKey+`)`, key.args()...); err != nil {
				return err
			}
		case domain.DreamArchive:
			if err := r.archiveProfile(ctx, tx, key, decision.Reason); err != nil {
				return err
			}
		case domain.DreamForget:
			if err := forgetDreamProfile(ctx, tx, key, decision.Reason); err != nil {
				return err
			}
		case domain.DreamUpdate, domain.DreamMerge:
			if err := supersedeDreamMemory(ctx, tx, batch, item.ID, decision); err != nil {
				return err
			}
			target := keys[decision.TargetID]
			if target.portable != key.portable || target.conversation != key.conversation {
				return fmt.Errorf("memory maintenance: profile replacement scope changed")
			}
			if _, err := tx.Exec(ctx, `UPDATE memories SET status='superseded',updated_at=clock_timestamp(),authorization_version=authorization_version+1
 WHERE memory_id IN (SELECT f.id FROM `+profileRows+` f WHERE `+profileLifecycleKey+` AND NOT f.pinned AND NOT f.protected AND f.superseded_at IS NULL)`,
				key.args()...); err != nil {
				return err
			}
			if err := invalidateStaleConsent(ctx, tx, item.ID); err != nil {
				return err
			}
		}
		if err := markDreamEvent(ctx, tx, batch, item.ID, decision, counts); err != nil {
			return err
		}
	}
	return nil
}

func forgetDreamProfile(ctx context.Context, tx *db.Tx, key profileLifecycleKeyValue, reason domain.ArchiveReason) error {
	_, err := tx.Exec(ctx, `
 WITH candidates AS (
   SELECT f.id,f.source_message_id FROM `+profileRows+` f WHERE `+profileLifecycleKey+`
   AND NOT f.forget AND NOT f.pinned AND NOT f.protected
 ), sealed AS (
   INSERT INTO forgotten_memory_origins(id,memory_id,message_id,category,subject_type,subject_id)
   SELECT gen_random_uuid(),id,source_message_id,$3,'user',$2::bigint::text FROM candidates
   ON CONFLICT(memory_id,message_id) DO NOTHING
 ), gone AS (
   DELETE FROM memories WHERE memory_id IN (SELECT id FROM candidates) RETURNING memory_id
 )
 INSERT INTO forgotten_memories(id,kind,fingerprint,reason,permanent)
 SELECT gen_random_uuid(),'profile',`+profileFingerprint("$1", "$2", "$3::text", "$4::text", "$6::uuid")+`,$7,false
 FROM gone LIMIT 1 ON CONFLICT(kind,fingerprint) DO UPDATE SET forgotten_at=clock_timestamp(),reason=EXCLUDED.reason`,
		append(key.args(), reason)...)
	return err
}

type profileLifecycleKeyValue struct {
	botID        int64
	userID       int64
	conversation string
	predicate    string
	value        string
	portable     bool
	pinned       bool
	protected    bool
	archived     bool
	restorable   bool
	updatedAt    time.Time
	archivedAt   time.Time
}

const profileLifecycleKey = `
 f.bot_id=$1 AND f.user_id=$2 AND f.predicate=$3 AND lower(btrim(f.value))=$4 AND f.portable=$5
 AND EXISTS(SELECT 1 FROM messages source WHERE source.id=f.source_message_id AND source.conversation_id=$6::uuid)
`

func (v profileLifecycleKeyValue) args() []any {
	return []any{v.botID, v.userID, v.predicate, v.value, v.portable, v.conversation}
}

func readProfileLifecycle(ctx context.Context, tx *db.Tx, botID, userID int64, scopeKind string, scopeID int64, id string) (profileLifecycleKeyValue, error) {
	out := profileLifecycleKeyValue{botID: botID, userID: userID}
	var archivedAt sql.NullTime
	err := tx.QueryRow(ctx, `
 SELECT c.id::text,f.predicate,lower(btrim(f.value)),f.portable,f.pinned,f.protected,
   f.archived_at IS NOT NULL,f.purge_after IS NULL OR f.purge_after>statement_timestamp(),
   GREATEST(f.created_at,f.lifecycle_at),f.archived_at
 FROM `+profileRows+` f`+profileEvidenceJoins+`
 WHERE f.id=$1 AND f.bot_id=$2 AND f.user_id=$3 AND c.kind=$4 AND c.target_id=$5 AND s.bot_id=f.bot_id AND s.sender_id=f.user_id
 AND NOT f.forget AND f.superseded_at IS NULL`+factSourceConditions+``, id, botID, userID, scopeKind, scopeID).
		Scan(&out.conversation, &out.predicate, &out.value, &out.portable, &out.pinned, &out.protected, &out.archived, &out.restorable, &out.updatedAt, &archivedAt)
	out.archivedAt = archivedAt.Time
	if errors.Is(err, sql.ErrNoRows) {
		return out, memoryapp.ErrMemoryNotFound
	}
	return out, err
}

func (r *Repo) archiveProfile(ctx context.Context, tx *db.Tx, key profileLifecycleKeyValue, reason domain.ArchiveReason) error {
	archiveAt := time.Now().UTC().Truncate(time.Microsecond)
	purgeAfter := archiveAt.Add(r.maintenance.ArchiveRetention.D())
	_, err := tx.Exec(ctx, `
 UPDATE memories SET archived_at=$7,updated_at=$7,purge_after=$8,archive_reason=$9,archive_previous_status=status,status='archived',authorization_version=authorization_version+1
 WHERE memory_id IN (SELECT f.id FROM `+profileRows+` f WHERE `+profileLifecycleKey+` AND NOT f.pinned AND NOT f.protected AND NOT f.forget AND f.archived_at IS NULL AND f.superseded_at IS NULL)`,
		append(key.args(), archiveAt, purgeAfter, reason)...)
	if err != nil {
		return err
	}
	copies, err := legacyProfileCopies(ctx, tx, domain.ExtractionScope{BotID: key.botID, ConversationID: key.conversation},
		key.userID, domain.ProfileObservation{Predicate: key.predicate, Value: key.value})
	if err != nil {
		return err
	}
	for _, copy := range copies {
		if copy.Visibility != domain.VisibilityGroup {
			continue
		}
		result, err := tx.Exec(ctx, `
 UPDATE memories SET archive_previous_status=status,status='archived',archived_at=$2,purge_after=$3,archive_reason=$4,
   updated_at=$2,authorization_version=authorization_version+1
 WHERE memory_id=$1 AND NOT pinned AND status IN ('active','candidate','superseded')`, copy.ID, archiveAt, purgeAfter, reason)
		if err != nil {
			return err
		}
		if result.RowsAffected() != 0 {
			if err = invalidateStaleConsent(ctx, tx, copy.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *Repo) restoreProfileCopies(ctx context.Context, tx *db.Tx, key profileLifecycleKeyValue) error {
	copies, err := legacyProfileCopies(ctx, tx, domain.ExtractionScope{BotID: key.botID, ConversationID: key.conversation},
		key.userID, domain.ProfileObservation{Predicate: key.predicate, Value: key.value})
	if err != nil {
		return err
	}
	for _, copy := range copies {
		if copy.Visibility != domain.VisibilityGroup {
			continue
		}
		_, err = tx.Exec(ctx, `
 UPDATE memories m SET status=m.archive_previous_status,archived_at=NULL,purge_after=NULL,archive_reason=NULL,
   archive_previous_status=NULL,updated_at=clock_timestamp(),maintenance_reviewed_at=clock_timestamp(),
   authorization_version=authorization_version+1
 WHERE m.memory_id=$1 AND m.status='archived' AND m.archived_at=$2 AND m.purge_after>statement_timestamp()
 AND (m.expires_at IS NULL OR m.expires_at>statement_timestamp()) AND `+groupMemorySourceAllowed("m")+`
 AND NOT EXISTS(SELECT 1 FROM memories live WHERE live.bot_id=m.bot_id AND live.status IN ('candidate','active')
  AND ((m.dedupe_key IS NOT NULL AND live.dedupe_key=m.dedupe_key)
    OR (m.fact_key IS NOT NULL AND live.fact_key=m.fact_key AND live.visibility=m.visibility AND live.owner_key=m.owner_key)))
 AND (m.archive_previous_status='superseded' OR (SELECT count(*) FROM memories live
  WHERE live.bot_id=m.bot_id AND live.visibility=m.visibility AND live.owner_key=m.owner_key AND live.status IN ('candidate','active'))<$3)`,
			copy.ID, key.archivedAt, r.maintenance.GroupCapacity)
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) ProfileLifecycle(ctx context.Context, botID, userID int64, sourceKind string, sourceID int64, id string, expectedUpdatedAt time.Time, action domain.MemoryAction) error {
	if _, err := uuid.Parse(id); err != nil {
		return memoryapp.ErrInvalidID
	}
	if botID <= 0 || userID <= 0 || sourceID <= 0 || sourceKind != "group" && sourceKind != "private" || sourceKind == "private" && userID != sourceID {
		return memoryapp.ErrMemoryInvalid
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = LockMemoryMutation(ctx, tx, botID); err != nil {
		return err
	}
	if err = scopeinfra.LockMemoryAuthorization(ctx, tx, botID, sourceKind, sourceID); err != nil {
		return err
	}
	key, err := readProfileLifecycle(ctx, tx, botID, userID, sourceKind, sourceID, id)
	if err != nil {
		return err
	}
	if !expectedUpdatedAt.Equal(key.updatedAt) {
		return memoryapp.ErrMemoryStatusConflict
	}
	switch action {
	case domain.MemoryArchive:
		if key.archived || key.pinned || key.protected {
			return memoryapp.ErrMemoryStatusConflict
		}
		err = r.archiveProfile(ctx, tx, key, domain.ArchiveManual)
	case domain.MemoryRestore:
		if !key.archived || !key.restorable {
			return memoryapp.ErrMemoryStatusConflict
		}
		var allowed bool
		allowed, err = profileHasCapacity(ctx, tx, botID, userID, r.maintenance.ProfileCapacity)
		if err != nil {
			return err
		}
		if !allowed {
			return memoryapp.ErrMemoryStatusConflict
		}
		_, err = tx.Exec(ctx, `
 UPDATE memories SET archived_at=NULL,purge_after=NULL,archive_reason=NULL,
   updated_at=clock_timestamp(),maintenance_reviewed_at=clock_timestamp(),status=COALESCE(archive_previous_status,'active'),archive_previous_status=NULL,authorization_version=authorization_version+1
 WHERE memory_id IN (SELECT f.id FROM `+profileRows+` f WHERE `+profileLifecycleKey+` AND f.archived_at IS NOT NULL AND f.purge_after>statement_timestamp())`, key.args()...)
		if err == nil {
			err = r.restoreProfileCopies(ctx, tx, key)
		}
	case domain.MemoryPin, domain.MemoryUnpin:
		if key.archived {
			return memoryapp.ErrMemoryStatusConflict
		}
		result, pinErr := tx.Exec(ctx, `UPDATE memories SET pinned=$7,updated_at=clock_timestamp(),authorization_version=authorization_version+1
   WHERE memory_id IN (SELECT f.id FROM `+profileRows+` f WHERE `+profileLifecycleKey+` AND f.archived_at IS NULL AND f.superseded_at IS NULL AND NOT f.forget AND f.pinned<>$7)`,
			append(key.args(), action == domain.MemoryPin)...)
		if pinErr != nil {
			return pinErr
		}
		if result.RowsAffected() == 0 {
			return tx.Commit(ctx)
		}
	case domain.MemoryForget:
		err = forgetProfile(ctx, tx, key, true)
		if err == nil {
			err = forgetLegacyProfileCopies(ctx, tx, domain.ExtractionScope{
				BotID: botID, ConversationID: key.conversation,
			}, userID, domain.ProfileObservation{Predicate: key.predicate, Value: key.value})
		}
	default:
		return memoryapp.ErrMemoryInvalid
	}
	if err != nil {
		return err
	}
	if err := recordConsoleMemoryEvent(ctx, tx, botID, id, strings.ToUpper(string(action))); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func profileFingerprint(botID, userID, predicate, value, conversation string) string {
	return "encode(sha256(convert_to(jsonb_build_array(" + botID + "::bigint::text, " + userID + "::bigint::text, " + predicate + ", lower(btrim(" + value + ")), " + conversation + "::text)::text,'UTF8')),'hex')"
}

func forgetProfile(ctx context.Context, tx *db.Tx, key profileLifecycleKeyValue, permanent bool) error {
	group := profileLifecycleKey
	if permanent {
		group = strings.Replace(group, " AND f.portable=$5", " AND ($5::boolean OR NOT $5::boolean)", 1)
	}
	_, err := tx.Exec(ctx, `
 WITH gone AS (
   DELETE FROM memories WHERE memory_id IN (SELECT f.id FROM `+profileRows+` f WHERE `+group+`
   AND NOT f.forget AND ($7 OR (f.archived_at IS NOT NULL AND NOT f.pinned AND f.purge_after<=statement_timestamp())))
   RETURNING archive_reason
 )
 INSERT INTO forgotten_memories(id,kind,fingerprint,reason,permanent)
 SELECT gen_random_uuid(),'profile',`+profileFingerprint("$1", "$2", "$3::text", "$4::text", "$6::uuid")+`,
   CASE WHEN $7 THEN 'manual' ELSE COALESCE(gone.archive_reason,'manual') END,$7 FROM gone LIMIT 1
 ON CONFLICT(kind,fingerprint) DO UPDATE SET permanent=forgotten_memories.permanent OR EXCLUDED.permanent,
   forgotten_at=clock_timestamp(),reason=EXCLUDED.reason`, append(key.args(), permanent)...)
	return err
}

func (r *Repo) purgeProfileArchives(ctx context.Context) error {
	rows, err := r.pool.Query(ctx, `
 SELECT DISTINCT f.bot_id,f.user_id,c.id::text,f.predicate,lower(btrim(f.value)),f.portable
 FROM `+profileRows+` f JOIN messages s ON s.id=f.source_message_id JOIN conversations c ON c.id=s.conversation_id
 WHERE f.archived_at IS NOT NULL AND NOT f.pinned AND f.purge_after<=statement_timestamp()
 ORDER BY f.bot_id,f.user_id,c.id::text,f.predicate,lower(btrim(f.value)),f.portable LIMIT 100`)
	if err != nil {
		return err
	}
	var keys []profileLifecycleKeyValue
	for rows.Next() {
		var key profileLifecycleKeyValue
		if err = rows.Scan(&key.botID, &key.userID, &key.conversation, &key.predicate, &key.value, &key.portable); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, key)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err = r.purgeProfileArchive(ctx, key); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) purgeProfileArchive(ctx context.Context, key profileLifecycleKeyValue) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = LockMemoryMutation(ctx, tx, key.botID); err != nil {
		return err
	}
	if err = forgetProfile(ctx, tx, key, false); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func profileHasCapacity(ctx context.Context, tx *db.Tx, botID, userID int64, capacity int) (bool, error) {
	var allowed bool
	err := tx.QueryRow(ctx, `
 SELECT count(*)<$3 FROM (
   SELECT DISTINCT f.predicate,lower(btrim(f.value)),f.portable,s.conversation_id
   FROM `+profileRows+` f`+profileEvidenceJoins+`
   WHERE f.bot_id=$1 AND f.user_id=$2 AND NOT f.forget AND f.archived_at IS NULL AND f.superseded_at IS NULL
   AND f.bot_id=s.bot_id AND f.user_id=s.sender_id`+factSourceConditions+`
 ) items`, botID, userID, capacity).Scan(&allowed)
	return allowed, err
}

func (r *Repo) canStoreProfileObservation(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, messageID, userID int64, observation domain.ProfileObservation) (bool, error) {
	if observation.Forget {
		return true, nil
	}
	blocked, err := profileCopyBlocked(ctx, tx, scope, messageID, userID, observation)
	if err != nil || blocked {
		return false, err
	}
	var allowed bool
	err = tx.QueryRow(ctx, `
 SELECT count(*)<8 FROM `+profileRows+` f WHERE `+profileLifecycleKey+`
 AND f.archived_at IS NULL AND f.superseded_at IS NULL AND NOT f.forget`,
		scope.BotID, userID, observation.Predicate, strings.ToLower(strings.TrimSpace(observation.Value)), observation.Portable, scope.ConversationID).Scan(&allowed)
	if err != nil || !allowed {
		return allowed, err
	}
	if allowed, err := r.memoryStorageAllows(ctx, tx, scope.BotID, scope.ConversationID, observation.Value); err != nil || !allowed {
		return allowed, err
	}
	if observation.Predicate == "address" || observation.Predicate == "reply_style" {
		return true, nil
	}
	var exists bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+profileRows+` f WHERE `+profileLifecycleKey+`
   AND f.archived_at IS NULL AND f.superseded_at IS NULL AND NOT f.forget)`,
		scope.BotID, userID, observation.Predicate, strings.ToLower(strings.TrimSpace(observation.Value)), observation.Portable, scope.ConversationID).Scan(&exists)
	if err != nil || exists {
		return exists, err
	}
	return profileHasCapacity(ctx, tx, scope.BotID, userID, r.maintenance.ProfileCapacity)
}

// legacyProfileIdentity identifies the same typed fact in the pre-profile memory catalogue.
// legacyProfileIdentity 识别旧长期记忆目录中的同一类型化事实。
func legacyProfileIdentity(memory domain.Memory) (domain.ProfileObservation, bool) {
	if memory.Origin != domain.OriginExtraction || memory.SubjectType != domain.SubjectUser {
		return domain.ProfileObservation{}, false
	}
	return domain.LegacyProfileIdentity(memory.Content)
}

func profileCopyBlocked(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, messageID, userID int64, observation domain.ProfileObservation) (bool, error) {
	var blocked bool
	err := tx.QueryRow(ctx, `
 SELECT EXISTS (
   SELECT 1 FROM forgotten_memories x JOIN messages s ON s.id=$6
   WHERE x.kind='profile' AND (
   x.fingerprint=`+profileFingerprint("$1", "$2", "$3::text", "$4::text", "$5::uuid")+`
   OR ($7 AND x.fingerprint=`+profileFingerprint("$1", "$2", "$3::text", "$4::text", "'"+portableProfileScope+"'::uuid")+`))
     AND (x.permanent OR s.created_at<=x.forgotten_at)
 ) OR EXISTS (
   SELECT 1 FROM `+profileRows+` f JOIN messages s ON s.id=f.source_message_id
   WHERE f.bot_id=$1 AND f.user_id=$2 AND f.predicate=$3 AND lower(btrim(f.value))=$4 AND s.conversation_id=$5::uuid
     AND f.archived_at IS NOT NULL
 )`, scope.BotID, userID, observation.Predicate, strings.ToLower(strings.TrimSpace(observation.Value)), scope.ConversationID, messageID, observation.Portable).Scan(&blocked)
	return blocked, err
}

func legacyProfileCopies(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, userID int64, observation domain.ProfileObservation) ([]domain.Memory, error) {
	rows, err := tx.Query(ctx, `
 SELECT m.memory_id::text,m.visibility,m.content FROM memories m
 WHERE EXISTS(SELECT 1 FROM messages s JOIN conversations c ON c.id=s.conversation_id AND c.bot_id=s.bot_id
   WHERE (s.conversation_id=$3::uuid OR ($4 AND c.kind='group' AND NOT EXISTS(
       SELECT 1 FROM `+profileRows+` local
       WHERE local.source_message_id=s.id AND local.predicate=$5 AND lower(btrim(local.value))=$6 AND NOT local.portable
   ))) AND s.sender_id=$2 AND s.bot_id=m.bot_id
   AND (s.id=m.source_message_id OR EXISTS(SELECT 1 FROM memory_fact_sources f WHERE f.memory_id=m.memory_id AND f.message_id=s.id)))
 AND m.bot_id=$1 AND m.subject_id=$2::bigint::text AND m.subject_type='user' AND m.origin='extraction'
 AND NOT COALESCE(m.structured_content @> '{"profile":true}',false)
 AND m.visibility IN ('group','private_user','conversation') ORDER BY m.memory_id FOR UPDATE OF m`, scope.BotID, userID, scope.ConversationID, observation.Portable, observation.Predicate, strings.ToLower(strings.TrimSpace(observation.Value)))
	if err != nil {
		return nil, err
	}
	var copies []domain.Memory
	for rows.Next() {
		memory := domain.Memory{Origin: domain.OriginExtraction, SubjectType: domain.SubjectUser}
		if err = rows.Scan(&memory.ID, &memory.Visibility, &memory.Content); err != nil {
			rows.Close()
			return nil, err
		}
		if identity, ok := legacyProfileIdentity(memory); ok && identity.Predicate == observation.Predicate && strings.EqualFold(identity.Value, observation.Value) {
			copies = append(copies, memory)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return copies, nil
}

func forgetLegacyProfileCopies(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, userID int64, observation domain.ProfileObservation) error {
	copies, err := legacyProfileCopies(ctx, tx, scope, userID, observation)
	if err != nil {
		return err
	}
	for _, copy := range copies {
		if copy.Visibility == domain.VisibilityGroup {
			err = forgetGroupMemory(ctx, tx, copy.ID, true)
		} else {
			_, err = tx.Exec(ctx, `DELETE FROM memories WHERE memory_id=$1`, copy.ID)
			if err == nil {
				err = invalidateStaleConsent(ctx, tx, copy.ID)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func recordExplicitProfileForget(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, userID int64, observation domain.ProfileObservation) error {
	_, err := tx.Exec(ctx, `
 INSERT INTO forgotten_memories(id,kind,fingerprint,reason,permanent)
 VALUES(gen_random_uuid(),'profile',`+profileFingerprint("$1", "$2", "$3::text", "$4::text", "$5::uuid")+`,'manual',true)
 ON CONFLICT(kind,fingerprint) DO UPDATE SET permanent=true,reason='manual',forgotten_at=clock_timestamp()`,
		scope.BotID, userID, observation.Predicate, observation.Value, scope.ConversationID)
	return err
}

func correctProfilePreference(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, userID int64, correction domain.ProfileObservation, subject domain.SubjectType, replacementID string) error {
	if _, err := tx.Exec(ctx, `
 WITH retired AS (UPDATE memories SET status='superseded',updated_at=clock_timestamp(),authorization_version=authorization_version+1
 WHERE bot_id=$1 AND subject_type=$7 AND subject_id=CASE WHEN $7='relationship'
     THEN concat($1::bigint,':',$2::bigint) ELSE $2::bigint::text END
 AND source_conversation_id=$3::uuid
 AND category=$4 AND lower(btrim(COALESCE(NULLIF(structured_content->>'value',''),content)))=lower(btrim($5)) AND status IN ('active','candidate')
 AND ($7='relationship' OR structured_content @> '{"profile":true}') AND memory_id::text<>$6
 RETURNING memory_id
 )
 INSERT INTO memory_replacements(replacement_id,bot_id,new_memory_id,old_memory_id,actor,reason,idempotency_key)
 SELECT gen_random_uuid(),$1,NULLIF($6,'')::uuid,memory_id,'memory_learning','subject_correction',$6||':'||memory_id::text
 FROM retired WHERE $6<>'' ON CONFLICT DO NOTHING`, scope.BotID, userID, scope.ConversationID, correction.Predicate, correction.Value, replacementID, subject); err != nil {
		return err
	}
	if subject == domain.SubjectRelationship {
		return nil
	}
	correction.Portable = false
	copies, err := legacyProfileCopies(ctx, tx, scope, userID, correction)
	if err != nil {
		return err
	}
	for _, memory := range copies {
		if err := updateMemoryStatus(ctx, tx, memory.ID, string(domain.StatusActive), string(domain.StatusSuperseded), ""); err != nil && !errors.Is(err, memoryapp.ErrMemoryStatusConflict) {
			return err
		}
	}
	return nil
}

func forgetProfileCopyOfGroupMemory(ctx context.Context, tx *db.Tx, id string) error {
	var memory domain.Memory
	var scope domain.ExtractionScope
	var userID int64
	err := tx.QueryRow(ctx, `
 SELECT m.bot_id,m.origin,m.subject_type,m.content,s.sender_id,c.id::text
 FROM memories m JOIN messages s ON s.id=m.source_message_id AND s.bot_id=m.bot_id
 JOIN conversations c ON c.id=s.conversation_id AND c.bot_id=m.bot_id AND c.kind='group' AND c.target_id::text=m.owner_key
 WHERE m.memory_id=$1 AND m.visibility='group' AND m.origin='extraction' AND m.subject_type='user'
 AND m.subject_id=s.sender_id::text AND s.direction='incoming' AND s.control_kind=''`, id).
		Scan(&scope.BotID, &memory.Origin, &memory.SubjectType, &memory.Content, &userID, &scope.ConversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	observation, ok := legacyProfileIdentity(memory)
	if !ok {
		return nil
	}
	key := profileLifecycleKeyValue{botID: scope.BotID, userID: userID, predicate: observation.Predicate,
		value: strings.ToLower(strings.TrimSpace(observation.Value)), conversation: scope.ConversationID}
	if err := recordExplicitProfileForget(ctx, tx, scope, userID, observation); err != nil {
		return err
	}
	return forgetProfile(ctx, tx, key, true)
}
