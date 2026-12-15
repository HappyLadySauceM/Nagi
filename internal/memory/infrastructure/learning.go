package infrastructure

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

var credentialEvidence = regexp.MustCompile(`(?i)-----BEGIN [A-Z ]*PRIVATE KEY-----|\bbearer +[a-z0-9._~+/=-]{12,}|\b(?:api[_ -]?key|(?:access|refresh)[_ -]?token|password|passwd|client[_ -]?secret)\s*[:=：]\s*\S+|(?:密码|口令|验证码|访问令牌)\s*(?:是|为|[:=：])\s*\S+`)

func (r *Repo) storeLearnedMemory(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, source domain.ExtractionSourceMessage, item domain.Memory) (created bool, duplicate bool, id string, err error) {
	proposal := *item.Learning
	proposal.Previous = strings.TrimSpace(proposal.Previous)
	category := strings.TrimSpace(proposal.Category)
	evidence := strings.TrimSpace(proposal.Evidence)
	if category == "" || utf8.RuneCountInString(category) > 60 || evidence == "" || !proposal.Kind.Valid() ||
		credentialEvidence.MatchString(strings.Join([]string{item.Content, evidence, proposal.Value}, "\n")) {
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
		proposal.Action == "correct" && (!selfReport || proposal.Previous == "" || !proposal.PreviousQuoted || !strings.Contains(evidence, proposal.Previous)) {
		return false, false, "", nil
	}
	groupFact := group && direct && proposal.Kind == domain.EvidenceFact
	if proposal.Kind == domain.EvidenceFact && !groupFact {
		proposal.Kind = domain.EvidenceObservation
	}
	term := strings.HasPrefix(category, termPrefix)
	if term {
		word := strings.TrimSpace(strings.TrimPrefix(category, termPrefix))
		meaning := strings.TrimSpace(proposal.Value)
		if !groupFact || word == "" || meaning == "" || word == meaning || !strings.Contains(evidence, word) || !strings.Contains(evidence, meaning) {
			return false, false, "", nil
		}
		category = termPrefix + strings.ToLower(word)
		item.Content = word + " 指 " + meaning
		proposal.Value = meaning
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
	review := item.LearningReview
	conflict := review != nil && review.Match != nil && review.Match.Relation == domain.LearningConflict
	if !term && (selfReport || groupFact) && !conflict && proposal.Action != "correct" {
		status = domain.StatusActive
	}
	if personal || relationship {
		item.Visibility = domain.VisibilityConversation
		item.OwnerKey = scope.ConversationID
	}
	var existingStatus domain.Status
	if term {
		id, existingStatus, err = txTermDuplicate(ctx, tx, scope, category, proposal.Value)
	} else if selfReport || groupFact {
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
 AND (lower(btrim(m.content))=lower(btrim($9)) OR EXISTS(
   SELECT 1 FROM memory_fact_sources f WHERE f.memory_id=m.memory_id AND f.message_id=source.id))
 ORDER BY m.updated_at DESC,m.memory_id LIMIT 1`,
			item.BotID, scope.ConversationID, item.SubjectType, item.SubjectID, category, lookupValue, source.ID, proposal.Kind, item.Content).Scan(&id, &existingStatus)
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
		_, err = tx.Exec(ctx, `INSERT INTO memories(memory_id,bot_id,visibility,owner_key,content,category,evidence_kind,
 source,source_message_id,source_sender_id,origin,subject_type,subject_id,confidence,status,source_conversation_id,structured_content,expires_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'extraction',$11,$12,$13,$14,$15::uuid,
 jsonb_build_object('profile',$16::boolean,'explicit_request_sources',CASE WHEN $17::boolean THEN jsonb_build_array($9::bigint) ELSE '[]'::jsonb END,
 'protected',$18::boolean,'evidence',$19::text,'value',$20::text) ||
 CASE WHEN $21::boolean THEN '{"confirmation":"pending"}'::jsonb ELSE '{}'::jsonb END,$22)`,
			id, item.BotID, item.Visibility, item.OwnerKey, item.Content, category, proposal.Kind,
			item.Source, source.ID, sender, item.SubjectType, item.SubjectID, item.Confidence, status, scope.ConversationID,
			personal, selfReport && proposal.Explicit, selfReport && proposal.Protected, evidence, proposal.Value,
			!term && conflict || proposal.Action == "correct", memoryNullableTime(expires))
		if err != nil {
			return false, false, "", err
		}
	} else if selfReport || groupFact {
		if _, err = tx.Exec(ctx, `UPDATE memories SET
 status=CASE WHEN $4::boolean AND COALESCE(structured_content->>'confirmation','')<>'pending' THEN 'active' ELSE status END,
 updated_at=clock_timestamp(),authorization_version=authorization_version+1,
 structured_content=structured_content || jsonb_build_object(
 'explicit_request_sources',CASE WHEN $2::boolean AND NOT COALESCE(structured_content->'explicit_request_sources' @> jsonb_build_array($5::bigint),false)
 THEN COALESCE(structured_content->'explicit_request_sources','[]'::jsonb) || jsonb_build_array($5::bigint)
 ELSE COALESCE(structured_content->'explicit_request_sources','[]'::jsonb) END,
 'protected',COALESCE((structured_content->>'protected')::boolean,false) OR $3::boolean)
 WHERE memory_id=$1 AND (($4 AND status='candidate' AND COALESCE(structured_content->>'confirmation','')<>'pending')
 OR ($3 AND NOT COALESCE((structured_content->>'protected')::boolean,false))
 OR ($2 AND NOT COALESCE(structured_content->'explicit_request_sources' @> jsonb_build_array($5::bigint),false)))`,
			id, selfReport && proposal.Explicit, selfReport && proposal.Protected, status == domain.StatusActive, source.ID); err != nil {
			return false, false, "", err
		}
	}
	if err = insertFactSource(ctx, tx, id, source.ID, scope.AuthorizationEventID, expires); err != nil {
		return false, false, "", err
	}
	if duplicate && !term && (selfReport || groupFact) {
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
	if !term && review != nil && review.Match != nil && review.Match.Relation == domain.LearningConflict {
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
	if proposal.Action == "correct" && !conflict {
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
	if personal && scope.ScopeType == "group" && selfReport && !proposal.Protected && !conflict && proposal.SharingReview != nil {
		decision := *proposal.SharingReview
		if !domain.PreferenceValueMatchesFact(decision.Value, proposal.Value) ||
			!domain.VerifiedPreferenceStatement(decision.Category, decision.Value, evidence, text) {
			decision = domain.SharedPreferenceReviewDecision{}
		}
		if err := storeSharedPreference(ctx, tx, id, source.ID, 0, decision.Category, decision.Value, text, nil); err != nil {
			return false, false, "", err
		}
	}
	if term {
		err = refreshTermConsensus(ctx, tx, item.BotID, source.ID)
	}
	return !duplicate, duplicate, id, err
}
