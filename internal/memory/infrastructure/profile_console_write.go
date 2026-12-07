package infrastructure

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

const profileConsoleSource = "profile_console"

// WriteProfileEntry binds an administrator's entry to current, same-conversation evidence.
// WriteProfileEntry 将管理员录入的记忆绑定到同会话的当前有效证据。
func (r *Repo) WriteProfileEntry(ctx context.Context, write domain.ProfileEntryWrite) (string, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if err := LockMemoryMutation(ctx, tx, write.BotID); err != nil {
		return "", err
	}

	scope, sender, _, expires, err := factSourceState(ctx, tx, write.BotID, write.SourceMessageID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", domain.ErrProfileEntryMissing
	}
	if err != nil {
		return "", err
	}
	if scope.ConversationID != write.SourceConversationID {
		return "", memoryapp.ErrMemoryInvalid
	}
	if (write.Kind == "personal" && sender != write.ProfileID) ||
		(write.Kind == "group" && (scope.ScopeType != "group" || scope.ScopeID != write.ProfileID)) {
		return "", domain.ErrProfileEntryMissing
	}
	if err := scopeinfra.LockMemoryAuthorization(ctx, tx, scope.BotID, scope.ScopeType, scope.ScopeID); err != nil {
		return "", err
	}
	text, err := lockConsoleEvidence(ctx, tx, scope, write.SourceMessageID)
	if err != nil {
		return "", err
	}

	if !strings.Contains(text, write.Content) {
		return "", memoryapp.ErrMemoryInvalid
	}

	subject := domain.SubjectGroup
	visibility := domain.VisibilityGroup
	subjectID := strconv.FormatInt(write.ProfileID, 10)
	owner := subjectID
	if write.Kind == "personal" {
		subject, visibility, owner = domain.SubjectUser, domain.VisibilityConversation, scope.ConversationID
		observation := domain.ProfileObservation{Predicate: write.Category, Value: write.Content, EvidenceKind: domain.EvidenceObservation}
		blocked, err := profileCopyBlocked(ctx, tx, scope, write.SourceMessageID, sender, observation, false)
		if err != nil {
			return "", err
		}
		if blocked {
			return "", memoryapp.ErrMemoryStatusConflict
		}
	}

	key := domain.ComputeDedupeKey(write.BotID, visibility, owner, subject, subjectID, write.Content)
	var duplicate bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (
 SELECT 1 FROM memories m
 WHERE m.bot_id=$4 AND m.memory_id::text<>$2
   AND (m.dedupe_key=$1 OR (m.source_conversation_id=$5::uuid AND m.subject_type=$6 AND m.subject_id=$7
          AND lower(btrim(m.content))=lower($8)))
   AND (m.status IN ('candidate','active','deleted','archived') OR (m.status='superseded' AND m.source_message_id=$3))
 )`, key, write.EntryID, write.SourceMessageID, write.BotID, scope.ConversationID, subject, subjectID, write.Content).Scan(&duplicate)
	if err != nil {
		return "", err
	}
	if duplicate {
		return "", memoryapp.ErrMemoryStatusConflict
	}

	pinned, err := r.prepareConsoleEntry(ctx, tx, write, subject, visibility, owner)
	if err != nil {
		return "", err
	}
	if write.Kind == "group" {
		allowed, err := groupMaintenanceAdmission(ctx, tx, domain.Memory{
			BotID: write.BotID, Visibility: visibility, OwnerKey: owner, SubjectType: subject,
			SubjectID: subjectID, Content: write.Content, SourceMessageID: write.SourceMessageID,
		}, r.maintenance.GroupCapacity)
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", memoryapp.ErrMemoryStatusConflict
		}
	}
	id := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO memories(
 memory_id,bot_id,visibility,owner_key,content,category,evidence_kind,structured_content,
 source,source_conversation_id,source_message_id,source_sender_id,origin,subject_type,subject_id,
 dedupe_key,status,approved_by,expires_at,pinned)
 VALUES($1::uuid,$2,$3,$4,$5,$6,'observation',jsonb_build_object('profile',$7::boolean,'explicit',true),
   $8,$9::uuid,$10,$11,'manual',$12,$13,$14,'active',$15,$16,$17)`,
		id, write.BotID, visibility, owner, write.Content, write.Category, write.Kind == "personal",
		profileConsoleSource, scope.ConversationID, write.SourceMessageID, sender, subject, subjectID,
		key, write.Actor, memoryNullableTime(expires), pinned); err != nil {
		return "", err
	}
	if err := insertFactSource(ctx, tx, id, write.SourceMessageID, scope.AuthorizationEventID, expires); err != nil {
		return "", err
	}
	if write.EntryID == "" {
		if err := recordConsoleMemoryEvent(ctx, tx, write.BotID, id, "CREATE"); err != nil {
			return "", err
		}
	} else {
		if _, err := tx.Exec(ctx, `INSERT INTO memory_replacements(
 replacement_id,bot_id,new_memory_id,old_memory_id,actor,reason,idempotency_key)
 VALUES($1::uuid,$2,$3::uuid,$4::uuid,$5,'profile_correction',$1::uuid::text)`,
			uuid.NewString(), write.BotID, id, write.EntryID, write.Actor); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return id, nil
}

func lockConsoleEvidence(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, messageID int64) (string, error) {
	var text string
	err := tx.QueryRow(ctx, `SELECT s.text_content
 FROM messages s`+memoryEvidenceScopeJoins+`
 CROSS JOIN LATERAL (SELECT s.memory_authorization_event_id AS authorization_event_id,
                            NULL::timestamptz AS expires_at) f
 WHERE s.id=$1 AND s.bot_id=$2 AND c.id=$3::uuid AND f.authorization_event_id=$4`+factSourceConditions+`
 FOR UPDATE OF s`, messageID, scope.BotID, scope.ConversationID, scope.AuthorizationEventID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", domain.ErrProfileEntryMissing
	}
	return text, err
}

func (r *Repo) prepareConsoleEntry(ctx context.Context, tx *db.Tx, write domain.ProfileEntryWrite, subject domain.SubjectType, visibility domain.Visibility, owner string) (bool, error) {
	if write.EntryID == "" {
		if write.Kind == "group" {
			return false, nil
		}
		allowed, err := profileHasCapacity(ctx, tx, write.BotID, write.ProfileID, r.maintenance.ProfileCapacity)
		if err != nil {
			return false, err
		}
		if !allowed {
			return false, memoryapp.ErrMemoryStatusConflict
		}
		return false, nil
	}

	var status domain.Status
	var changed time.Time
	var pinned bool
	err := tx.QueryRow(ctx, `SELECT status,updated_at,pinned FROM memories
 WHERE bot_id=$1 AND memory_id=$3::uuid AND source_conversation_id=$4::uuid
 AND subject_type=$5 AND subject_id=$2::bigint::text AND visibility=$6 AND owner_key=$7
 AND EXISTS(SELECT 1 FROM (`+profileConsoleEntries(write.Kind)+`) eligible WHERE eligible.id=$3::uuid::text)
 FOR UPDATE`, write.BotID, write.ProfileID, write.EntryID, write.SourceConversationID, subject, visibility, owner).
		Scan(&status, &changed, &pinned)
	if errors.Is(err, sql.ErrNoRows) {
		return false, domain.ErrProfileEntryMissing
	}
	if err != nil {
		return false, err
	}
	if status != domain.StatusActive || !changed.Equal(write.ExpectedUpdatedAt) {
		return false, memoryapp.ErrMemoryStatusConflict
	}
	if _, err := tx.Exec(ctx, `UPDATE memories SET status='superseded',updated_at=clock_timestamp(),
 authorization_version=authorization_version+1 WHERE memory_id=$1::uuid`, write.EntryID); err != nil {
		return false, err
	}
	return pinned, invalidateStaleConsent(ctx, tx, write.EntryID)
}

func recordConsoleMemoryEvent(ctx context.Context, tx *db.Tx, botID int64, id, operation string) error {
	_, err := tx.Exec(ctx, `INSERT INTO memory_events(id,bot_id,memory_id,operation)
 VALUES(gen_random_uuid(),$1,$2::uuid,$3)`, botID, id, operation)
	return err
}
