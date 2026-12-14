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

var profileMaintenanceCandidates = `
 SELECT f.id::text, f.predicate, f.value, m.content, ` + primaryLearningEvidence + ` AS evidence_text,
   f.portable,f.status,f.evidence_kind,
   GREATEST(f.created_at,f.lifecycle_at) AS changed_at,
   f.expires_at, f.maintenance_reviewed_at,
   (SELECT count(*) FROM memory_fact_sources f` + factSourceJoins + ` WHERE f.memory_id=m.memory_id
     AND c.id=m.source_conversation_id AND s.bot_id=m.bot_id AND s.sender_id=m.source_sender_id` + factSourceConditions + `) AS evidence,
   f.recall_count AS read_count, f.effective_use_count AS use_count, f.last_effective_use_at AS last_use,
   ` + groupMemoryRevision + ` AS revision
 FROM ` + profileRows + ` f JOIN memories m ON m.memory_id=f.id` + profileEvidenceJoins + `
 WHERE f.bot_id=$1 AND f.user_id=$2 AND c.kind=$3 AND c.target_id=$4
 AND f.bot_id=s.bot_id AND f.user_id=s.sender_id
 AND NOT f.protected AND NOT f.pinned AND NOT f.forget
 AND f.archived_at IS NULL AND f.superseded_at IS NULL` + factSourceConditions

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
 SELECT DISTINCT f.predicate,lower(btrim(f.value)) AS value,lower(btrim(f.content)),f.portable,c.id,f.evidence_kind
 FROM `+profileRows+` f`+profileEvidenceJoins+`
 WHERE f.bot_id=$1 AND f.user_id=$2 AND s.bot_id=f.bot_id AND s.sender_id=f.user_id
 AND f.archived_at IS NULL AND f.superseded_at IS NULL AND NOT f.forget`+factSourceConditions+`) items`,
		batch.Scope.BotID, batch.Scope.UserID).Scan(&batch.Count, &batch.Characters, &batch.Tokens); err != nil {
		return err
	}
	rows, err := r.pool.Query(ctx, `
 WITH candidates AS (`+profileMaintenanceCandidates+`)
 SELECT id,predicate,content,value,evidence_text,status,changed_at,expires_at,evidence,revision,read_count,use_count,last_use,evidence_kind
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
		item.Profile, item.SubjectType, item.SubjectID = true, domain.SubjectUser, strconv.FormatInt(batch.Scope.UserID, 10)
		if err = rows.Scan(&item.ID, &item.Category, &item.Content, &item.Value, &item.EvidenceText, &item.State, &item.UpdatedAt, &expires, &item.Evidence, &item.Revision, &item.ReadCount, &item.UseCount, &lastUsed, &item.EvidenceKind); err != nil {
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
			target := keys[decision.TargetID]
			if target.portable != key.portable || target.conversation != key.conversation || target.kind != key.kind {
				return fmt.Errorf("memory maintenance: profile replacement scope changed")
			}
			if err := supersedeDreamMemory(ctx, tx, batch, item.ID, decision); err != nil {
				return err
			}
			if decision.Operation == domain.DreamMerge {
				break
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
 SELECT gen_random_uuid(),'profile',`+profileFingerprint("$1", "$2", "$3::text", "$4::text", "$6::uuid")+`,$9,false
 FROM gone LIMIT 1 ON CONFLICT(kind,fingerprint) DO UPDATE SET forgotten_at=clock_timestamp(),reason=EXCLUDED.reason`,
		append(key.args(), reason)...)
	return err
}

type profileLifecycleKeyValue struct {
	kind         domain.EvidenceKind
	candidate    bool
	botID        int64
	userID       int64
	conversation string
	predicate    string
	value        string
	content      string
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
 AND f.evidence_kind=$7 AND (NULLIF($8::text,'') IS NULL OR lower(btrim(f.content))=$8)
`

func (v profileLifecycleKeyValue) args() []any {
	return []any{v.botID, v.userID, v.predicate, v.value, v.portable, v.conversation, v.kind, v.content}
}

func readProfileLifecycle(ctx context.Context, tx *db.Tx, botID, userID int64, scopeKind string, scopeID int64, id string) (profileLifecycleKeyValue, error) {
	out := profileLifecycleKeyValue{botID: botID, userID: userID}
	var archivedAt sql.NullTime
	err := tx.QueryRow(ctx, `
 SELECT c.id::text,f.predicate,lower(btrim(f.value)),f.portable,f.pinned,f.protected,
   f.archived_at IS NOT NULL,f.purge_after IS NULL OR f.purge_after>statement_timestamp(),
   GREATEST(f.created_at,f.lifecycle_at),f.archived_at,f.evidence_kind,lower(btrim(f.content)),f.status='candidate'
 FROM `+allProfileRows+` f`+profileEvidenceJoins+`
 WHERE f.id=$1 AND f.bot_id=$2 AND f.user_id=$3 AND c.kind=$4 AND c.target_id=$5 AND s.bot_id=f.bot_id AND s.sender_id=f.user_id
 AND NOT f.forget AND f.superseded_at IS NULL`+factSourceConditions+``, id, botID, userID, scopeKind, scopeID).
		Scan(&out.conversation, &out.predicate, &out.value, &out.portable, &out.pinned, &out.protected, &out.archived, &out.restorable, &out.updatedAt, &archivedAt, &out.kind, &out.content, &out.candidate)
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
 UPDATE memories SET archived_at=$9,updated_at=$9,purge_after=$10,archive_reason=$11,archive_previous_status=status,status='archived',authorization_version=authorization_version+1
 WHERE memory_id IN (SELECT f.id FROM `+profileRows+` f WHERE `+profileLifecycleKey+` AND NOT f.pinned AND NOT f.protected AND NOT f.forget AND f.archived_at IS NULL AND f.superseded_at IS NULL)`,
		append(key.args(), archiveAt, purgeAfter, reason)...)
	if err != nil {
		return err
	}
	if key.kind != domain.EvidenceSelfReport {
		return nil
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
	if key.kind != domain.EvidenceSelfReport {
		return nil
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
	if key.candidate {
		if action != domain.MemoryForget {
			return memoryapp.ErrMemoryStatusConflict
		}
		if err := recordDreamOrigins(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM memories WHERE memory_id=$1 AND status='candidate'", id); err != nil {
			return err
		}
		if err := recordConsoleMemoryEvent(ctx, tx, botID, id, "FORGET"); err != nil {
			return err
		}
		return tx.Commit(ctx)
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
		result, pinErr := tx.Exec(ctx, `UPDATE memories SET pinned=$9,updated_at=clock_timestamp(),authorization_version=authorization_version+1
   WHERE memory_id IN (SELECT f.id FROM `+profileRows+` f WHERE `+profileLifecycleKey+` AND f.archived_at IS NULL AND f.superseded_at IS NULL AND NOT f.forget AND f.pinned<>$9)`,
			append(key.args(), action == domain.MemoryPin)...)
		if pinErr != nil {
			return pinErr
		}
		if result.RowsAffected() == 0 {
			return tx.Commit(ctx)
		}
	case domain.MemoryForget:
		err = forgetProfile(ctx, tx, key, true)
		if err == nil && key.kind == domain.EvidenceSelfReport {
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
 WITH candidates AS (
   SELECT f.id,m.source_message_id FROM `+profileRows+` f JOIN memories m ON m.memory_id=f.id WHERE `+group+`
   AND NOT f.forget AND ($9 OR (f.archived_at IS NOT NULL AND NOT f.pinned AND f.purge_after<=statement_timestamp()))
 ), sealed AS (
   INSERT INTO forgotten_memory_origins(id,memory_id,message_id,category,subject_type,subject_id)
   SELECT gen_random_uuid(),f.id,s.message_id,'','user',$2::bigint::text
   FROM candidates f JOIN LATERAL (
     SELECT f.source_message_id AS message_id WHERE f.source_message_id IS NOT NULL
     UNION SELECT x.message_id FROM memory_fact_sources x WHERE x.memory_id=f.id
   ) s ON true WHERE $9
   ON CONFLICT(memory_id,message_id) DO UPDATE SET category=''
 ), gone AS (
   DELETE FROM memories WHERE memory_id IN (SELECT id FROM candidates)
   RETURNING archive_reason
 )
 INSERT INTO forgotten_memories(id,kind,fingerprint,reason,permanent,forgotten_at)
 SELECT gen_random_uuid(),'profile',`+profileFingerprint("$1", "$2", "$3::text", "$4::text", "$6::uuid")+`,
   CASE WHEN $9 THEN 'manual' ELSE COALESCE(gone.archive_reason,'manual') END,$9,clock_timestamp() FROM gone LIMIT 1
 ON CONFLICT(kind,fingerprint) DO UPDATE SET permanent=forgotten_memories.permanent OR EXCLUDED.permanent,
   forgotten_at=clock_timestamp(),reason=EXCLUDED.reason`, append(key.args(), permanent)...)
	return err
}

func (r *Repo) purgeProfileArchives(ctx context.Context) error {
	rows, err := r.pool.Query(ctx, `
 SELECT DISTINCT f.bot_id,f.user_id,c.id::text,f.predicate,lower(btrim(f.value)),f.portable,f.evidence_kind,lower(btrim(f.content))
 FROM `+profileRows+` f JOIN messages s ON s.id=f.source_message_id JOIN conversations c ON c.id=s.conversation_id
 WHERE f.archived_at IS NOT NULL AND NOT f.pinned AND f.purge_after<=statement_timestamp()
 ORDER BY f.bot_id,f.user_id,c.id::text,f.predicate,lower(btrim(f.value)),f.portable,f.evidence_kind,lower(btrim(f.content)) LIMIT 100`)
	if err != nil {
		return err
	}
	var keys []profileLifecycleKeyValue
	for rows.Next() {
		var key profileLifecycleKeyValue
		if err = rows.Scan(&key.botID, &key.userID, &key.conversation, &key.predicate, &key.value, &key.portable, &key.kind, &key.content); err != nil {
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
   SELECT DISTINCT f.predicate,lower(btrim(f.value)),lower(btrim(f.content)),f.portable,s.conversation_id,f.evidence_kind
   FROM `+profileRows+` f`+profileEvidenceJoins+`
   WHERE f.bot_id=$1 AND f.user_id=$2 AND NOT f.forget AND f.archived_at IS NULL AND f.superseded_at IS NULL
   AND f.bot_id=s.bot_id AND f.user_id=s.sender_id`+factSourceConditions+`
 ) items`, botID, userID, capacity).Scan(&allowed)
	return allowed, err
}

func profileCopyBlocked(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, messageID, userID int64, observation domain.ProfileObservation, explicitRelearning bool) (bool, error) {
	var blocked bool
	err := tx.QueryRow(ctx, `
 SELECT EXISTS (
   SELECT 1 FROM forgotten_memories x JOIN messages s ON s.id=$6
   WHERE (x.kind='profile_legacy_cutoff' AND
     x.fingerprint=encode(sha256(convert_to(jsonb_build_array($1::bigint::text,$2::bigint::text)::text,'UTF8')),'hex')
       AND s.created_at<=x.forgotten_at)
   OR (x.kind='profile' AND (
     (x.fingerprint=`+profileFingerprint("$1", "$2", "$3::text", "$4::text", "$5::uuid")+`
       AND (s.created_at<=x.forgotten_at OR (x.permanent AND NOT $8)))
     OR (x.fingerprint=`+profileFingerprint("$1", "$2", "$3::text", "$4::text", "'"+portableProfileScope+"'::uuid")+`
       AND (x.permanent OR s.created_at<=x.forgotten_at))
   ))
 ) OR EXISTS (
   SELECT 1 FROM forgotten_memory_origins x
   WHERE x.message_id=$6 AND x.category='' AND x.subject_type='user' AND x.subject_id=$2::bigint::text
 ) OR EXISTS (
   SELECT 1 FROM `+profileRows+` f JOIN messages s ON s.id=f.source_message_id
   WHERE f.bot_id=$1 AND f.user_id=$2 AND f.predicate=$3 AND lower(btrim(f.value))=$4 AND s.conversation_id=$5::uuid
     AND f.archived_at IS NOT NULL AND f.evidence_kind=$7
 )`, scope.BotID, userID, observation.Predicate, strings.ToLower(strings.TrimSpace(observation.Value)), scope.ConversationID, messageID, observation.EvidenceKind, explicitRelearning).Scan(&blocked)
	return blocked, err
}

func legacyProfileCopies(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, userID int64, observation domain.ProfileObservation) ([]domain.Memory, error) {
	rows, err := tx.Query(ctx, `
 SELECT m.memory_id::text,m.visibility FROM memories m
 JOIN messages s ON s.id=m.source_message_id AND s.bot_id=m.bot_id AND s.sender_id=$2
 WHERE m.bot_id=$1 AND m.subject_type='user' AND m.subject_id=$2::bigint::text AND m.origin='extraction'
 AND m.visibility IN ('group','private_user','conversation')
 AND NOT COALESCE(m.structured_content @> '{"profile":true}',false)
 AND m.category=$4 AND m.evidence_kind='self_report'
 AND lower(btrim(m.structured_content->>'value'))=$5
 AND m.source_conversation_id=$3::uuid AND s.conversation_id=m.source_conversation_id
 ORDER BY m.memory_id FOR UPDATE OF m`, scope.BotID, userID, scope.ConversationID,
		observation.Predicate, strings.ToLower(strings.TrimSpace(observation.Value)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var copies []domain.Memory
	for rows.Next() {
		var memory domain.Memory
		if err := rows.Scan(&memory.ID, &memory.Visibility); err != nil {
			return nil, err
		}
		copies = append(copies, memory)
	}
	return copies, rows.Err()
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
 INSERT INTO forgotten_memories(id,kind,fingerprint,reason,permanent,forgotten_at)
 VALUES(gen_random_uuid(),'profile',`+profileFingerprint("$1", "$2", "$3::text", "$4::text", "$5::uuid")+`,'manual',true,clock_timestamp())
 ON CONFLICT(kind,fingerprint) DO UPDATE SET permanent=true,reason='manual',forgotten_at=clock_timestamp()`,
		scope.BotID, userID, observation.Predicate, observation.Value, scope.ConversationID)
	return err
}

func correctProfilePreference(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, userID int64, correction domain.ProfileObservation, subject domain.SubjectType, replacementID, changedID string, sourceID int64) error {
	rows, err := tx.Query(ctx, `
 WITH candidates AS MATERIALIZED (
 SELECT m.memory_id,m.status,m.source_message_id,m.pinned FROM memories m
 WHERE m.bot_id=$1 AND m.subject_type=$7 AND m.subject_id=CASE WHEN $7='relationship'
     THEN concat($1::bigint,':',$2::bigint) ELSE $2::bigint::text END
 AND m.source_conversation_id=$3::uuid
 AND ($8<>'' OR m.category=$4) AND lower(btrim(`+learningValue+`))=lower(btrim($5))
 AND m.origin='extraction' AND m.evidence_kind='self_report' AND m.visibility='conversation' AND m.owner_key=$3::uuid::text
 AND ($7='relationship' OR m.structured_content @> '{"profile":true}') AND m.memory_id::text<>$6
 AND (m.status IN ('active','candidate') OR (m.status='superseded' AND EXISTS(
   SELECT 1 FROM memory_replacements edge WHERE edge.old_memory_id=m.memory_id AND edge.new_memory_id=$6::uuid
   AND edge.actor='memory_learning' AND edge.reason='subject_correction')))
 AND `+learningSupport("m", factSourceConditions+learningDisplaySourceAllowed("m")+`
   AND (s.created_at,s.id)<(SELECT created_at,id FROM messages WHERE id=$9)`, "$10")+`
 AND NOT `+learningSupport("m", factSourceConditions+learningDisplaySourceAllowed("m")+`
   AND (s.created_at,s.id)>(SELECT created_at,id FROM messages WHERE id=$9)`, "$10")+`
 ), targets AS MATERIALIZED (
 SELECT * FROM candidates WHERE (SELECT count(*) FROM candidates)=1 AND NOT pinned AND ($8='' OR memory_id::text=$8)
 ), retired AS (
 UPDATE memories m SET status='superseded',updated_at=clock_timestamp(),authorization_version=m.authorization_version+1,
  structured_content=m.structured_content || jsonb_build_object('learning_before_correction',targets.status)
 FROM targets WHERE m.memory_id=targets.memory_id AND targets.status IN ('active','candidate') RETURNING m.memory_id
 ), edges AS (
 INSERT INTO memory_replacements(replacement_id,bot_id,new_memory_id,old_memory_id,actor,reason,idempotency_key)
 SELECT gen_random_uuid(),$1,$6::uuid,memory_id,'memory_learning','subject_correction',$6||':'||memory_id::text
 FROM retired ON CONFLICT DO NOTHING RETURNING old_memory_id
 ), corrected AS (
 SELECT old_memory_id FROM edges
 UNION
 SELECT r.old_memory_id FROM memory_replacements r JOIN targets t ON t.memory_id=r.old_memory_id
 WHERE r.bot_id=$1 AND r.new_memory_id=$6::uuid AND r.actor='memory_learning' AND r.reason='subject_correction'
 ), sources AS (
 SELECT COALESCE(jsonb_object_agg(c.old_memory_id::text,COALESCE(
    m.structured_content->'learning_corrections'->c.old_memory_id::text,'{}'::jsonb)
    || jsonb_build_object($9::bigint::text,true)),'{}'::jsonb) sources, array_agg(c.old_memory_id::text) ids
 FROM corrected c CROSS JOIN memories m WHERE m.memory_id=$6::uuid
 ), affirmed AS (
 UPDATE memories m SET status=CASE WHEN keep.conflicts='{}'::jsonb THEN 'active' ELSE m.status END,
   authorization_version=m.authorization_version+1,updated_at=clock_timestamp(),
   structured_content=(CASE WHEN keep.conflicts='{}'::jsonb THEN m.structured_content-'confirmation'-'learning_before_conflict'
     ELSE m.structured_content END) || jsonb_build_object('learning_conflicts',keep.conflicts,
     'learning_corrections',COALESCE(m.structured_content->'learning_corrections','{}'::jsonb) || sources.sources)
 FROM sources CROSS JOIN LATERAL (
   SELECT COALESCE((SELECT structured_content->'learning_conflicts' FROM memories WHERE memory_id=$6::uuid),'{}'::jsonb)
     - sources.ids AS conflicts
 ) keep WHERE m.memory_id=$6::uuid AND sources.ids IS NOT NULL
 AND NOT COALESCE(m.structured_content->'learning_corrections' @> sources.sources,false)
 RETURNING m.memory_id
 )
 , legacy_retired AS (
 UPDATE memories m SET status='superseded',updated_at=clock_timestamp(),authorization_version=authorization_version+1
 FROM targets t JOIN retired r USING (memory_id)
 WHERE $7='user' AND m.bot_id=$1 AND m.source_conversation_id=$3::uuid AND m.subject_type='user'
 AND m.subject_id=$2::bigint::text AND m.source_message_id=t.source_message_id AND m.source_sender_id=$2
 AND m.origin='extraction' AND NOT m.pinned AND m.status='active' AND m.evidence_kind='self_report'
 AND NOT COALESCE(m.structured_content @> '{"profile":true}',false)
 AND m.category=$4 AND lower(btrim(`+learningValue+`))=lower(btrim($5))
 RETURNING m.memory_id
 ), legacy_edges AS (
 INSERT INTO memory_replacements(replacement_id,bot_id,new_memory_id,old_memory_id,actor,reason,idempotency_key)
 SELECT gen_random_uuid(),$1,$6::uuid,memory_id,'memory_learning','subject_correction',$6||':'||memory_id::text
 FROM legacy_retired ON CONFLICT DO NOTHING
 )
 SELECT memory_id::text FROM retired UNION SELECT memory_id::text FROM affirmed UNION SELECT memory_id::text FROM legacy_retired`, scope.BotID, userID, scope.ConversationID,
		correction.Predicate, correction.Value, replacementID, subject, changedID, sourceID, scope.AuthorizationEventID)
	if err != nil {
		return err
	}
	return invalidateChangedLearningConsent(ctx, tx, rows)
}

func forgetProfileCopyOfGroupMemory(ctx context.Context, tx *db.Tx, id string) error {
	var scope domain.ExtractionScope
	var observation domain.ProfileObservation
	var userID int64
	err := tx.QueryRow(ctx, `
 SELECT m.bot_id,m.category,m.structured_content->>'value',s.sender_id,c.id::text
 FROM memories m JOIN messages s ON s.id=m.source_message_id AND s.bot_id=m.bot_id
 JOIN conversations c ON c.id=m.source_conversation_id AND c.id=s.conversation_id
 AND c.bot_id=m.bot_id AND c.kind='group' AND c.target_id::text=m.owner_key
 WHERE m.memory_id=$1 AND m.visibility='group' AND m.origin='extraction' AND m.subject_type='user'
 AND m.subject_id=s.sender_id::text AND s.direction='incoming' AND s.control_kind=''
 AND m.evidence_kind='self_report' AND NULLIF(btrim(m.category),'') IS NOT NULL
 AND NULLIF(btrim(m.structured_content->>'value'),'') IS NOT NULL`, id).
		Scan(&scope.BotID, &observation.Predicate, &observation.Value, &userID, &scope.ConversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	key := profileLifecycleKeyValue{botID: scope.BotID, userID: userID, predicate: observation.Predicate,
		value: strings.ToLower(strings.TrimSpace(observation.Value)), conversation: scope.ConversationID, kind: domain.EvidenceSelfReport}
	if err := recordExplicitProfileForget(ctx, tx, scope, userID, observation); err != nil {
		return err
	}
	return forgetProfile(ctx, tx, key, true)
}
