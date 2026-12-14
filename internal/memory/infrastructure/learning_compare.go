package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

const learningComparisonFetchPage = 32

const learningValue = "COALESCE(NULLIF(m.structured_content->>'value',''),m.content)"

const learningExact = `lower(btrim(m.content))=lower(btrim($9)) AND lower(btrim(` + learningValue + `))=lower(btrim($10))`

var comparisonBoundary = `
 m.bot_id=$1 AND m.source_conversation_id=$2::uuid AND m.subject_type=$3 AND m.subject_id=$4
 AND m.visibility=$5 AND m.owner_key=$6 AND m.evidence_kind=$7
 AND m.origin='extraction' AND m.status IN ('active','candidate') AND m.fact_key IS NULL
 AND NOT COALESCE((m.structured_content->>'portable')::boolean,false)
 AND ` + learningSupport("m", factSourceConditions+learningDisplaySourceAllowed("m"), "$8") + `
`

const learningSourceDetail = `COALESCE(m.structured_content->'learning_refinements'->f.message_id::text,m.structured_content->'learning_original')`

const learningDisplayPredicate = `
 AND (NOT COALESCE(m.structured_content ? 'learning_display_source',false)
  OR f.message_id=(m.structured_content->>'learning_display_source')::bigint
  OR ((` + learningSourceDetail + `->>'specificity')::int=(m.structured_content->>'learning_specificity')::int
    AND ` + learningSourceDetail + `->>'content'=m.content AND ` + learningSourceDetail + `->>'value'=` + learningValue + `))`

func learningDisplaySourceAllowed(alias string) string {
	return strings.ReplaceAll(learningDisplayPredicate, "m.", alias+".")
}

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
 ` + learningSupportFrom("m", factSourceConditions, " AND f.message_id=COALESCE((m.structured_content->>'learning_display_source')::bigint,m.source_message_id) AND COALESCE(direct.allow_history_read,template.allow_history_read,false)") + `),'')`

func learnedStrong(alias string) string {
	return `(` + alias + `.origin='extraction' AND ` + alias + `.structured_content ? 'evidence' AND ` +
		strings.ReplaceAll(learnedStrongKind, "m.", alias+".") + `)`
}

type learningComparisonBoundary struct {
	SubjectType domain.SubjectType
	SubjectID   string
	Visibility  domain.Visibility
	Owner       string
	Kind        domain.EvidenceKind
}

func comparisonScope(scope domain.ExtractionScope, item domain.Memory, kind domain.EvidenceKind) learningComparisonBoundary {
	boundary := learningComparisonBoundary{SubjectType: item.SubjectType, SubjectID: item.SubjectID,
		Visibility: item.Visibility, Owner: item.OwnerKey, Kind: kind}
	if item.SubjectType == domain.SubjectUser || item.SubjectType == domain.SubjectRelationship {
		boundary.Visibility, boundary.Owner = domain.VisibilityConversation, scope.ConversationID
	}
	return boundary
}

func (b learningComparisonBoundary) args(scope domain.ExtractionScope) []any {
	return []any{scope.BotID, scope.ConversationID, b.SubjectType, b.SubjectID, b.Visibility, b.Owner, b.Kind, scope.AuthorizationEventID}
}

func learningComparisonArgs(scope domain.ExtractionScope, item domain.Memory, kind domain.EvidenceKind, value string) []any {
	return append(comparisonScope(scope, item, kind).args(scope), item.Content, value)
}

func (r *Repo) LearningComparisons(ctx context.Context, scope domain.ExtractionScope, item domain.Memory) (*domain.LearningReview, error) {
	reviews, err := r.BatchLearningComparisons(ctx, scope, []domain.Memory{item})
	if err != nil {
		return nil, err
	}
	review := reviews[0]
	if review == nil || review.Exact {
		return review, nil
	}
	review.Facts, review.ResumeAt, review.Incomplete, err = readLearningComparisonFacts(ctx, r.pool, scope, item, nil, learningComparisonFetchPage)
	return review, err
}

func comparisonValue(item domain.Memory) (string, bool) {
	p := item.Learning
	if p == nil || p.Action != "remember" && p.Action != "correct" || item.Confidence < 0.8 || item.ReviewReason != "" {
		return "", false
	}
	if p.Action == "correct" && (p.Kind != domain.EvidenceSelfReport || !p.PreviousQuoted || strings.TrimSpace(p.Previous) == "") {
		return "", false
	}
	switch {
	case p.Kind == domain.EvidenceSelfReport && p.Verified && (item.SubjectType == domain.SubjectUser || item.SubjectType == domain.SubjectRelationship):
		if strings.TrimSpace(p.Value) != "" {
			return p.Value, true
		}
	case p.Kind == domain.EvidenceFact && item.SubjectType == domain.SubjectGroup:
	default:
		return "", false
	}
	return item.Content, true
}

var learningHistorySQL = `SELECT m.memory_id,` + groupMemoryRevision + ` AS revision,m.content,` + learningValue + ` AS value,` +
	primaryLearningEvidence + ` AS evidence,m.created_at FROM memories m WHERE ` + comparisonBoundary

const learningHistoryRevisionSQL = `SELECT md5(COALESCE(string_agg(md5(jsonb_build_array(memory_id,revision,evidence)::text),
	'' ORDER BY memory_id),'')) AS revision FROM history`

func (r *Repo) BatchLearningComparisons(ctx context.Context, scope domain.ExtractionScope, items []domain.Memory) ([]*domain.LearningReview, error) {
	type candidate struct {
		Index   int    `json:"idx"`
		Exact   bool   `json:"exact"`
		Content string `json:"content"`
		Value   string `json:"value"`
	}
	groups := make(map[learningComparisonBoundary][]candidate)
	reviews := make([]*domain.LearningReview, len(items))
	for index, item := range items {
		value, ok := comparisonValue(item)
		if !ok {
			continue
		}
		key := comparisonScope(scope, item, item.Learning.Kind)
		groups[key] = append(groups[key], candidate{Index: index, Exact: item.Learning.Action == "remember", Content: item.Content, Value: value})
	}
	for key, group := range groups {
		raw, err := json.Marshal(group)
		if err != nil {
			return nil, err
		}
		rows, err := r.pool.Query(ctx, `
 WITH history AS MATERIALIZED (`+learningHistorySQL+`), scope_revision AS (`+learningHistoryRevisionSQL+`)
 SELECT c.idx,s.revision,m.memory_id::text,m.revision,m.content,m.value,m.evidence
 FROM jsonb_to_recordset($9::jsonb) c(idx int,exact boolean,content text,value text)
 CROSS JOIN scope_revision s LEFT JOIN LATERAL (
   SELECT * FROM history h WHERE c.exact AND lower(btrim(h.content))=lower(btrim(c.content))
   AND lower(btrim(h.value))=lower(btrim(c.value)) ORDER BY h.created_at,h.memory_id LIMIT 1
 ) m ON true`, append(key.args(scope), raw)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var index int
			var revision string
			var id, factRevision, content, value, evidence sql.NullString
			if err := rows.Scan(&index, &revision, &id, &factRevision, &content, &value, &evidence); err != nil {
				rows.Close()
				return nil, err
			}
			review := &domain.LearningReview{HistoryRevision: revision, Incomplete: !id.Valid, Exact: id.Valid}
			if id.Valid {
				review.Facts = []domain.LearningFact{{ID: id.String, Revision: factRevision.String,
					Content: content.String, Value: value.String, Evidence: evidence.String}}
			}
			reviews[index] = review
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return reviews, nil
}

func (r *Repo) LearningComparisonFacts(ctx context.Context, scope domain.ExtractionScope, item domain.Memory, resume *domain.LearningComparisonCursor, limit int) ([]domain.LearningFact, *domain.LearningComparisonCursor, bool, error) {
	return readLearningComparisonFacts(ctx, r.pool, scope, item, resume, limit)
}

func readLearningComparisonFacts(ctx context.Context, q factSourceQueryer, scope domain.ExtractionScope, item domain.Memory, resume *domain.LearningComparisonCursor, limit int) ([]domain.LearningFact, *domain.LearningComparisonCursor, bool, error) {
	value, ok := comparisonValue(item)
	if !ok || limit <= 0 {
		return nil, resume, false, nil
	}
	p := item.Learning
	rankedValue, exactSQL := value, " AND NOT ("+learningExact+")"
	if p.Action == "correct" {
		rankedValue = p.Previous
		exactSQL = " AND $9::text IS NOT NULL AND $10::text IS NOT NULL"
	}
	valueRank := `(CASE WHEN lower(btrim(` + learningValue + `))=lower(btrim($11)) THEN 1 ELSE 0 END)`
	cursorSQL := ""
	args := append(learningComparisonArgs(scope, item, p.Kind, value), rankedValue)
	if resume != nil && resume.MemoryID != "" {
		cursorSQL = ` AND (` + valueRank + ` < $12 OR (` + valueRank + ` = $12 AND (m.created_at,m.memory_id) > ($13::timestamptz,$14::uuid)))`
		args = append(args, resume.ValueRank, resume.CreatedAt, resume.MemoryID)
	}
	rows, err := q.Query(ctx, `
 SELECT m.memory_id::text,`+groupMemoryRevision+`,m.content,`+learningValue+`,`+primaryLearningEvidence+`,`+valueRank+`,m.created_at
 FROM memories m WHERE `+comparisonBoundary+exactSQL+cursorSQL+`
 ORDER BY `+valueRank+` DESC,m.created_at ASC,m.memory_id ASC
 LIMIT `+strconv.Itoa(limit+1), args...)
	if err != nil {
		return nil, resume, false, err
	}
	defer rows.Close()
	var facts []domain.LearningFact
	type tail struct {
		rank      int
		createdAt time.Time
		id        string
	}
	var ends []tail
	for rows.Next() {
		var fact domain.LearningFact
		var rank int
		var createdAt time.Time
		if err := rows.Scan(&fact.ID, &fact.Revision, &fact.Content, &fact.Value, &fact.Evidence, &rank, &createdAt); err != nil {
			return nil, resume, false, err
		}
		ends = append(ends, tail{rank: rank, createdAt: createdAt, id: fact.ID})
		facts = append(facts, fact)
	}
	if err := rows.Err(); err != nil {
		return nil, resume, false, err
	}
	more := len(facts) > limit
	if more {
		facts = facts[:limit]
		ends = ends[:limit]
	}
	var next *domain.LearningComparisonCursor
	if len(ends) > 0 {
		last := ends[len(ends)-1]
		next = &domain.LearningComparisonCursor{ValueRank: last.rank, CreatedAt: last.createdAt.UTC().Format(time.RFC3339Nano), MemoryID: last.id}
	}
	return facts, next, more, nil
}

func learningHistoryRevision(ctx context.Context, q factSourceQueryer, scope domain.ExtractionScope, key learningComparisonBoundary, revisions map[learningComparisonBoundary]string) (string, error) {
	if revision, ok := revisions[key]; ok {
		return revision, nil
	}
	rows, err := q.Query(ctx, `WITH history AS (`+learningHistorySQL+`) `+learningHistoryRevisionSQL, key.args(scope)...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", rows.Err()
	}
	var revision string
	if err := rows.Scan(&revision); err != nil {
		return "", err
	}
	revisions[key] = revision
	return revision, nil
}

func verifyLearningReviews(ctx context.Context, q factSourceQueryer, scope domain.ExtractionScope, candidates []domain.Memory) error {
	revisions := make(map[learningComparisonBoundary]string)
	for index, candidate := range candidates {
		review := candidate.LearningReview
		if review == nil {
			continue
		}
		if review.Incomplete {
			return domain.ErrLearningComparisonIncomplete
		}
		if _, valid := comparisonValue(candidate); !valid {
			return errLearningComparisonChanged
		}
		key := comparisonScope(scope, candidate, candidate.Learning.Kind)
		current, err := learningHistoryRevision(ctx, q, scope, key, revisions)
		if err != nil {
			return err
		}
		if current != review.HistoryRevision {
			return errLearningComparisonChanged
		}
		if review.Match == nil {
			continue
		}
		fact := review.Match.Fact
		if !LearningMatchAllowed(candidate.Learning.Action, review.Match.Relation) ||
			review.Match.Relation == domain.LearningRefinement && !review.Match.HasRefinementDirection() {
			return errLearningComparisonChanged
		}
		if fact.BatchItem > 0 {
			if fact.BatchItem > index || !candidate.ComparableBatchLearning(candidates[fact.BatchItem-1]) {
				return errLearningComparisonChanged
			}
		} else if fact.ID == "" {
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
	if review != nil && review.Match != nil {
		switch review.Match.Relation {
		case domain.LearningSame, domain.LearningRefinement:
			target = review.Match.Fact.ID
		}
	}
	err := q.QueryRow(ctx, `
 SELECT m.memory_id::text,m.status FROM memories m WHERE `+comparisonBoundary+`
 AND ((`+learningExact+`) OR m.memory_id::text=$11)
 ORDER BY (m.memory_id::text=$11) DESC,CASE m.status WHEN 'active' THEN 0 ELSE 1 END,m.created_at,m.memory_id LIMIT 1`,
		append(args, target)...).Scan(&id, &status)
	if errors.Is(err, sql.ErrNoRows) && target != "" {
		return "", "", errLearningComparisonChanged
	}
	return id, status, err
}

var errLearningComparisonChanged = errors.New("memory: learning comparison changed")

func LearningMatchAllowed(action string, relation domain.LearningRelation) bool {
	switch relation {
	case domain.LearningSame, domain.LearningRefinement:
		return action == "remember"
	case domain.LearningConflict:
		return action == "remember" || action == "correct"
	case domain.LearningChange:
		return action == "correct"
	default:
		return false
	}
}
