package infrastructure

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

func (r *Repo) storeLearnedMemory(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, source domain.ExtractionSourceMessage, item domain.Memory) (created bool, duplicate bool, id string, err error) {
	proposal := *item.Learning
	proposal.Previous = strings.TrimSpace(proposal.Previous)
	category := strings.TrimSpace(proposal.Category)
	evidence := strings.TrimSpace(proposal.Evidence)
	if category == "" || utf8.RuneCountInString(category) > 60 || evidence == "" || !proposal.Kind.Valid() {
		return false, false, "", nil
	}
	switch proposal.Action {
	case "remember", "observe", "correct":
	default:
		return false, false, "", nil
	}
	actual, sender, text, expires, err := factSourceState(ctx, tx, scope.BotID, source.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, "", nil
	}
	if err != nil {
		return false, false, "", err
	}
	if actual != scope || item.BotID != scope.BotID || sender != source.SenderID ||
		!item.VisibleTo(scope.ScopeType, scope.ScopeID, scope.ConversationID) || !strings.Contains(text, evidence) {
		return false, false, "", nil
	}
	personal := item.SubjectType == domain.SubjectUser
	group := item.SubjectType == domain.SubjectGroup
	relationship := item.SubjectType == domain.SubjectRelationship
	agent := item.SubjectType == domain.SubjectAgent
	if (personal || group) && !sourceMatchesExtractionScope(item, actual, sender) ||
		relationship && item.SubjectID != fmt.Sprintf("%d:%d", scope.BotID, sender) ||
		agent && item.SubjectID != strconv.FormatInt(scope.BotID, 10) {
		return false, false, "", nil
	}
	direct := item.Confidence >= 0.8 && item.ReviewReason == "" && proposal.Action != "observe"
	canLearnPersonal := (personal || relationship) && source.ProfileLearning
	selfReport := canLearnPersonal && direct && proposal.Kind == domain.EvidenceSelfReport && proposal.Verified
	if (personal || relationship) && !canLearnPersonal ||
		proposal.Kind == domain.EvidenceSelfReport && !selfReport ||
		proposal.Action == "correct" && (!selfReport || proposal.Previous == "" || proposal.PreviousQuoted && !strings.Contains(text, proposal.Previous)) {
		return false, false, "", nil
	}
	groupFact := group && direct && proposal.Kind == domain.EvidenceFact
	if proposal.Kind == domain.EvidenceFact && !groupFact {
		proposal.Kind = domain.EvidenceObservation
	}
	lookupValue := item.Content
	if selfReport && strings.TrimSpace(proposal.Value) != "" {
		lookupValue = proposal.Value
	}
	explicitRelearning := personal && selfReport && proposal.Explicit && strings.TrimSpace(proposal.Value) != "" &&
		strings.Contains(strings.ToLower(evidence), strings.ToLower(strings.TrimSpace(proposal.Value)))
	if personal || relationship {
		blocked, err := profileCopyBlocked(ctx, tx, scope, source.ID, sender, domain.ProfileObservation{
			Predicate: category, Value: lookupValue, EvidenceKind: proposal.Kind,
		}, explicitRelearning)
		if err != nil || blocked {
			return false, false, "", err
		}
	}
	status := domain.StatusCandidate
	var qualified bool
	if selfReport {
		if proposal.Explicit || proposal.Action == "correct" {
			qualified = true
		} else if err = tx.QueryRow(ctx, `SELECT `+profileAdmission("$1", "$2", "$3", "$4::uuid"),
			item.BotID, sender, scope.ScopeType, scope.ConversationID).Scan(&qualified); err != nil {
			return false, false, "", err
		}
	}
	review := item.LearningReview
	if review != nil && review.Match != nil && review.Match.Relation == domain.LearningConflict {
		status = domain.StatusCandidate
		qualified = false
	}
	if (qualified || groupFact) && (review == nil || review.Match == nil || review.Match.Relation != domain.LearningConflict) {
		status = domain.StatusActive
	}
	if personal || relationship {
		item.Visibility = domain.VisibilityConversation
		item.OwnerKey = scope.ConversationID
	}
	var existingStatus domain.Status
	if selfReport || groupFact {
		id, existingStatus, err = findLearningDuplicate(ctx, tx,
			learningComparisonArgs(scope, item, proposal.Kind, lookupValue), item.LearningReview)
	} else {
		err = tx.QueryRow(ctx, `SELECT m.memory_id::text,m.status FROM memories m
 JOIN messages source ON source.id=$7
 WHERE m.bot_id=$1 AND m.source_conversation_id=$2::uuid AND m.subject_type=$3 AND m.subject_id=$4 AND m.category=$5
 AND m.evidence_kind=$8 AND (NOT $9 OR m.structured_content @> '{"profile":true}')
 AND lower(btrim(COALESCE(NULLIF(m.structured_content->>'value',''),m.content)))=lower(btrim($6)) AND (m.status IN ('candidate','active')
 OR (m.status='superseded' AND source.created_at<=m.updated_at))
 ORDER BY CASE m.status WHEN 'active' THEN 0 WHEN 'candidate' THEN 1 ELSE 2 END,m.updated_at DESC,m.memory_id LIMIT 1`,
			item.BotID, scope.ConversationID, item.SubjectType, item.SubjectID, category, lookupValue, source.ID, proposal.Kind, personal).Scan(&id, &existingStatus)
	}
	if errors.Is(err, sql.ErrNoRows) && (selfReport || groupFact) {
		err = tx.QueryRow(ctx, `SELECT m.memory_id::text,m.status FROM memories m JOIN messages source ON source.id=$7
 WHERE m.bot_id=$1 AND m.source_conversation_id=$2::uuid AND m.subject_type=$3 AND m.subject_id=$4 AND m.category=$5
 AND m.evidence_kind=$8 AND lower(btrim(`+learningValue+`))=lower(btrim($6))
 AND m.status='superseded' AND source.created_at<=m.updated_at
 ORDER BY m.updated_at DESC,m.memory_id LIMIT 1`,
			item.BotID, scope.ConversationID, item.SubjectType, item.SubjectID, category, lookupValue, source.ID, proposal.Kind).Scan(&id, &existingStatus)
	}
	duplicate = err == nil
	if !duplicate && !errors.Is(err, sql.ErrNoRows) {
		return false, false, "", err
	}
	if existingStatus == domain.StatusSuperseded {
		return false, false, "", nil
	}
	if duplicate && personal {
		var canonical domain.ProfileObservation
		if err = tx.QueryRow(ctx, `SELECT COALESCE(m.category,''),`+learningValue+`,m.evidence_kind FROM memories m WHERE m.memory_id=$1`, id).
			Scan(&canonical.Predicate, &canonical.Value, &canonical.EvidenceKind); err != nil {
			return false, false, "", err
		}
		if canonical.Predicate != category || !strings.EqualFold(strings.TrimSpace(canonical.Value), strings.TrimSpace(lookupValue)) {
			blocked, err := profileCopyBlocked(ctx, tx, scope, source.ID, sender, canonical, explicitRelearning)
			if err != nil || blocked {
				return false, false, "", err
			}
		}
	}
	if !duplicate {
		if allowed, err := r.memoryStorageAllows(ctx, tx, item.BotID, scope.ConversationID, item.Content); err != nil || !allowed {
			return false, false, "", err
		}
		var allowed bool
		if personal {
			allowed, err = profileHasCapacity(ctx, tx, scope.BotID, sender, r.maintenance.ProfileCapacity)
			allowed = allowed || proposal.Action == "correct" || (selfReport && proposal.Protected)
		} else {
			allowed, err = groupMaintenanceAdmission(ctx, tx, item, r.maintenance.GroupCapacity)
		}
		if err != nil || !allowed {
			return false, false, "", err
		}
		id = uuid.NewString()
		structured := `jsonb_build_object('profile',$16::boolean,'explicit',$17::boolean,'protected',$18::boolean,'admissible',$19::boolean,'evidence',$20::text,'value',$21::text)`
		if item.LearningReview != nil && item.LearningReview.Match != nil && item.LearningReview.Match.Relation == domain.LearningConflict {
			structured = `jsonb_build_object('profile',$16::boolean,'explicit',$17::boolean,'protected',$18::boolean,'admissible',$19::boolean,'evidence',$20::text,'value',$21::text,'confirmation','pending')`
		}
		_, err = tx.Exec(ctx, `INSERT INTO memories(memory_id,bot_id,visibility,owner_key,content,category,evidence_kind,
 source,source_message_id,source_sender_id,origin,subject_type,subject_id,confidence,status,source_conversation_id,structured_content,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'extraction',$11,$12,$13,$14,$15::uuid,
 `+structured+`,$22)`,
			id, item.BotID, item.Visibility, item.OwnerKey, item.Content, category, proposal.Kind,
			item.Source, source.ID, sender, item.SubjectType, item.SubjectID, item.Confidence, status, scope.ConversationID,
			personal, qualified, selfReport && proposal.Protected, selfReport, evidence, proposal.Value, memoryNullableTime(expires))
		if err != nil {
			return false, false, "", err
		}
	} else if status == domain.StatusActive {
		if _, err = tx.Exec(ctx, `UPDATE memories SET status=CASE WHEN structured_content->>'confirmation'='pending' THEN status ELSE 'active' END,updated_at=clock_timestamp(),
 authorization_version=authorization_version+1,structured_content=structured_content || jsonb_build_object(
 'explicit_sources',CASE WHEN $2::boolean AND NOT (source_message_id=$5::bigint AND COALESCE((structured_content->>'explicit')::boolean,false)) AND
 NOT COALESCE(structured_content->'explicit_sources' @> jsonb_build_array($5::bigint),false)
 THEN COALESCE(structured_content->'explicit_sources','[]'::jsonb) || jsonb_build_array($5::bigint)
 ELSE COALESCE(structured_content->'explicit_sources','[]'::jsonb) END,
 'protected',COALESCE((structured_content->>'protected')::boolean,false) OR $3::boolean,
 'admissible',COALESCE((structured_content->>'admissible')::boolean,false) OR $4::boolean)
 WHERE memory_id=$1 AND ((status='candidate' AND COALESCE(structured_content->>'confirmation','')<>'pending') OR ($3 AND NOT COALESCE((structured_content->>'protected')::boolean,false))
 OR ($2 AND NOT (source_message_id=$5 AND COALESCE((structured_content->>'explicit')::boolean,false)) AND NOT COALESCE(structured_content->'explicit_sources' @> jsonb_build_array($5::bigint),false)))`,
			id, qualified, selfReport && proposal.Protected, selfReport, source.ID); err != nil {
			return false, false, "", err
		}
	}
	if err = insertFactSource(ctx, tx, id, source.ID, scope.AuthorizationEventID, expires); err != nil {
		return false, false, "", err
	}
	if duplicate && (selfReport || groupFact) {
		var specificityChange int
		if review != nil && review.Match != nil && review.Match.Relation == domain.LearningRefinement {
			switch review.Match.MoreSpecific {
			case domain.LearningIncomingMoreSpecific:
				specificityChange = 1
			case domain.LearningExistingMoreSpecific:
				specificityChange = -1
			default:
				return false, false, "", errLearningComparisonChanged
			}
		}
		if err := recordLearningDetail(ctx, tx, id, item.Content, lookupValue, evidence, source.ID, specificityChange); err != nil {
			return false, false, "", err
		}
		if err := refreshLearningRefinements(ctx, tx, item.BotID, source.ID); err != nil {
			return false, false, "", err
		}
	}
	if review != nil && review.Match != nil && review.Match.Relation == domain.LearningConflict {
		if err := markLearningConflict(ctx, tx, id, review.Match.Fact.ID); err != nil {
			return false, false, "", err
		}
	}
	if duplicate && (selfReport || groupFact) {
		if _, err = tx.Exec(ctx, `UPDATE memories SET expires_at=CASE WHEN expires_at IS NULL OR $2::timestamptz IS NULL
 THEN NULL ELSE GREATEST(expires_at,$2::timestamptz) END WHERE memory_id=$1 AND expires_at IS NOT NULL AND ($2::timestamptz IS NULL OR expires_at<$2)`, id, memoryNullableTime(expires)); err != nil {
			return false, false, "", err
		}
	}
	if proposal.Action == "correct" {
		correction := domain.ProfileObservation{Predicate: category, Value: proposal.Previous}
		if !strings.EqualFold(strings.TrimSpace(correction.Value), strings.TrimSpace(lookupValue)) {
			var changedID string
			if review := item.LearningReview; review != nil && review.Match != nil && review.Match.Relation == domain.LearningChange {
				changedID = review.Match.Fact.ID
			}
			if err := correctProfilePreference(ctx, tx, scope, sender, correction, item.SubjectType, id, changedID, source.ID); err != nil {
				return false, false, "", err
			}
		}
	}
	return !duplicate, duplicate, id, nil
}
