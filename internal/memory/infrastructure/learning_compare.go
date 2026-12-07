package infrastructure

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

const learningValue = "COALESCE(NULLIF(m.structured_content->>'value',''),m.content)"

const learningExact = `lower(btrim(m.content))=lower(btrim($8)) AND lower(btrim(` + learningValue + `))=lower(btrim($9))`

var comparisonBoundary = `
 m.bot_id=$1 AND m.source_conversation_id=$2::uuid AND m.subject_type=$3 AND m.subject_id=$4
 AND m.visibility=$5 AND m.owner_key=$6 AND m.evidence_kind=$7
 AND m.origin='extraction' AND m.status IN ('active','candidate') AND m.fact_key IS NULL
 AND NOT COALESCE((m.structured_content->>'portable')::boolean,false)
 AND ` + learningSupport("m", factSourceConditions, "$10") + `
`

func learningSupport(alias, conditions, event string) string {
	generation := ""
	if event != "" {
		generation = " AND f.authorization_event_id=" + event
	}
	return `EXISTS(SELECT 1 ` + learningSupportFrom(alias, conditions, generation) + `)`
}

func learningSupportFrom(alias, conditions, generation string) string {
	return `FROM memory_fact_sources f` + factSourceJoins + `
 WHERE f.memory_id=` + alias + `.memory_id AND c.id=` + alias + `.source_conversation_id AND s.bot_id=` + alias + `.bot_id
 AND ((` + alias + `.subject_type='group' AND c.kind='group' AND c.target_id::text=` + alias + `.subject_id
       AND ` + alias + `.visibility='group' AND ` + alias + `.owner_key=c.target_id::text)
   OR (` + alias + `.visibility='conversation' AND ` + alias + `.owner_key=c.id::text AND
      ((` + alias + `.subject_type='user' AND ` + alias + `.subject_id=s.sender_id::text)
      OR (` + alias + `.subject_type='relationship' AND ` + alias + `.subject_id=concat(s.bot_id,':',s.sender_id)))
      AND (c.kind='group' OR c.target_id=s.sender_id)))` + generation + conditions
}

const learnedStrongKind = `(m.subject_type='group' AND m.evidence_kind='fact'
 OR m.subject_type IN ('user','relationship') AND m.evidence_kind='self_report')`

var primaryLearningEvidence = `COALESCE((SELECT left(m.structured_content->>'evidence',500)
 ` + learningSupportFrom("m", factSourceConditions, " AND f.message_id=m.source_message_id AND COALESCE(direct.allow_history_read,template.allow_history_read,false)") + `),'')`

func learnedStrong(alias string) string {
	return `(` + alias + `.origin='extraction' AND ` + alias + `.structured_content ? 'admissible' AND ` +
		strings.ReplaceAll(learnedStrongKind, "m.", alias+".") + `)`
}

func learningComparisonArgs(scope domain.ExtractionScope, item domain.Memory, kind domain.EvidenceKind, value string) []any {
	visibility, owner := item.Visibility, item.OwnerKey
	if item.SubjectType == domain.SubjectUser || item.SubjectType == domain.SubjectRelationship {
		visibility, owner = domain.VisibilityConversation, scope.ConversationID
	}
	return []any{scope.BotID, scope.ConversationID, item.SubjectType, item.SubjectID, visibility, owner,
		kind, item.Content, value, scope.AuthorizationEventID}
}

func (r *Repo) LearningComparisons(ctx context.Context, scope domain.ExtractionScope, item domain.Memory) (*domain.LearningReview, error) {
	return readLearningComparisons(ctx, r.pool, scope, item)
}

func readLearningComparisons(ctx context.Context, q factSourceQueryer, scope domain.ExtractionScope, item domain.Memory) (*domain.LearningReview, error) {
	p := item.Learning
	if p == nil || p.Action != "remember" && p.Action != "correct" || item.Confidence < 0.8 || item.ReviewReason != "" {
		return nil, nil
	}
	value := item.Content
	if p.Action == "correct" && (p.Kind != domain.EvidenceSelfReport || strings.TrimSpace(p.Previous) == "") {
		return nil, nil
	}
	switch {
	case p.Kind == domain.EvidenceSelfReport && p.Verified && (item.SubjectType == domain.SubjectUser || item.SubjectType == domain.SubjectRelationship):
		if strings.TrimSpace(p.Value) != "" {
			value = p.Value
		}
	case p.Kind == domain.EvidenceFact && item.SubjectType == domain.SubjectGroup:
	default:
		return nil, nil
	}
	comparisonValue := value
	if p.Action == "correct" {
		comparisonValue = p.Previous
	}
	rows, err := q.Query(ctx, `
 SELECT m.memory_id::text,`+groupMemoryRevision+`,m.content,`+learningValue+`,
 `+primaryLearningEvidence+`,$11 AND (`+learningExact+`) AS exact
 FROM memories m WHERE `+comparisonBoundary+`
 ORDER BY exact DESC, (lower(btrim(`+learningValue+`))=lower(btrim($12))) DESC,m.created_at DESC,m.memory_id LIMIT 12`,
		append(learningComparisonArgs(scope, item, p.Kind, value), p.Action == "remember", comparisonValue)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &domain.LearningReview{}
	for rows.Next() {
		var fact domain.LearningFact
		var exact bool
		if err := rows.Scan(&fact.ID, &fact.Revision, &fact.Content, &fact.Value, &fact.Evidence, &exact); err != nil {
			return nil, err
		}
		out.Facts = append(out.Facts, fact)
		if exact {
			out.Exact = true
			return out, nil
		}
	}
	return out, rows.Err()
}

func verifyLearningReviews(ctx context.Context, q factSourceQueryer, scope domain.ExtractionScope, candidates []domain.Memory) error {
	for index, candidate := range candidates {
		review := candidate.LearningReview
		if review == nil {
			continue
		}
		current, err := readLearningComparisons(ctx, q, scope, candidate)
		if err != nil {
			return err
		}
		if current == nil || !current.Exact && (review.Exact || !slices.Equal(review.Facts, current.Facts)) {
			return errLearningComparisonChanged
		}
		if review.Match == nil {
			continue
		}
		fact := review.Match.Fact
		valid := slices.Contains(review.Facts, fact)
		if fact.BatchItem > 0 && fact.BatchItem <= index {
			peer := candidates[fact.BatchItem-1]
			fact.BatchItem = 0
			valid = candidate.ComparableBatchLearning(peer) && peer.LearningFact() == fact
		}
		if !valid || !(candidate.Learning.Action == "remember" && review.Match.Relation == domain.LearningSame ||
			candidate.Learning.Action == "correct" && review.Match.Relation == domain.LearningChange) {
			return errLearningComparisonChanged
		}
	}
	return nil
}

func findLearningDuplicate(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) *sql.Row
}, args []any, review *domain.LearningReview) (string, domain.Status, error) {
	var id string
	var status domain.Status
	var target string
	if review != nil && review.Match != nil && review.Match.Relation == domain.LearningSame {
		target = review.Match.Fact.ID
	}
	err := q.QueryRow(ctx, `
 SELECT m.memory_id::text,m.status FROM memories m WHERE `+comparisonBoundary+`
 AND ((`+learningExact+`) OR m.memory_id::text=$11)
 ORDER BY CASE m.status WHEN 'active' THEN 0 ELSE 1 END,m.created_at,m.memory_id LIMIT 1`,
		append(args, target)...).Scan(&id, &status)
	if errors.Is(err, sql.ErrNoRows) && target != "" {
		return "", "", errLearningComparisonChanged
	}
	return id, status, err
}

var errLearningComparisonChanged = errors.New("memory: learning comparison changed")
