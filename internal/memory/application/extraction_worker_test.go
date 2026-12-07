package application

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopecontracts "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

// TestMaterializeCandidatesDoesNotAttributeUnknownSubjectToSender verifies the
// unknown-subject provenance rule.
// TestMaterializeCandidatesDoesNotAttributeUnknownSubjectToSender 验证未知主体
// 不会被归到发送者，而使用来源消息与发送者组成的稳定出处标识。
func TestMaterializeCandidatesDoesNotAttributeUnknownSubjectToSender(t *testing.T) {
	worker := &ExtractionWorker{}
	batch := domain.ExtractionBatch{
		Scope:    domain.ExtractionScope{BotID: 1, ConversationID: "conv", ScopeType: "group", ScopeID: 700, AuthorizationEventID: 3},
		Messages: []domain.ExtractionSourceMessage{{ID: 11, BotID: 1, ConversationID: "conv", ScopeType: "group", ScopeID: 700, SenderID: 9001, AuthorizationEventID: 3}},
	}
	got, err := worker.materializeCandidates(batch, []domain.ExtractionCandidate{{
		Content: "乙不吃香菜", Confidence: 0.8, SourceMessageID: 11, Subject: "unknown",
	}})
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("memories = %+v", got)
	}
	if got[0].SubjectType != domain.SubjectUnknown || got[0].SubjectID != domain.ExtractionUnknownSubjectID(11, 9001) {
		t.Fatalf("unknown subject = %q/%q", got[0].SubjectType, got[0].SubjectID)
	}
	if got[0].SourceSenderID != 9001 {
		t.Fatalf("source sender = %d, want 9001", got[0].SourceSenderID)
	}
}

func TestLearningScanResumesAfter128FactsAndBatchesSameSubject(t *testing.T) {
	repo := &comparisonScanFixture{total: 140, revision: "stable"}
	model := &comparisonModelFixture{seen: make(map[string][]int)}
	worker := &ExtractionWorker{repo: repo, extractor: model, authorizer: comparisonAuthorizer{}}
	scope := domain.ExtractionScope{AuthorizationEventID: 1}
	batch := domain.ExtractionBatch{Scope: scope, Messages: []domain.ExtractionSourceMessage{{ID: 41}}}
	memories := []domain.Memory{
		{SourceMessageID: 41, SubjectType: domain.SubjectUser, SubjectID: "7", Content: "A",
			Learning: &domain.LearningProposal{Action: "remember", Kind: domain.EvidenceSelfReport}},
		{SourceMessageID: 41, SubjectType: domain.SubjectUser, SubjectID: "7", Content: "B",
			Learning: &domain.LearningProposal{Action: "remember", Kind: domain.EvidenceSelfReport}},
	}
	snapshot := domain.PromptSnapshot{RenderedHash: "input"}
	if err := worker.compareLearningBatched(t.Context(), batch, memories, &snapshot); !errors.Is(err, domain.ErrLearningComparisonIncomplete) {
		t.Fatalf("first scan: %v", err)
	}
	for _, candidate := range memories {
		got := model.seen[candidate.Content]
		if len(got) != 128 || got[0] != 1 || got[127] != 128 {
			t.Fatalf("first scan for %s = %v", candidate.Content, got)
		}
	}
	if !model.batched {
		t.Fatal("same-subject candidates did not share a model call")
	}
	firstSnapshot := snapshot
	batch.PromptSnapshot = &firstSnapshot
	if err := worker.compareLearningBatched(t.Context(), batch, memories, &snapshot); err != nil {
		t.Fatalf("resume: %v", err)
	}
	for _, candidate := range memories {
		got := model.seen[candidate.Content]
		for index, id := range got {
			if id != index+1 {
				t.Fatalf("resumed scan for %s examined fact %d at position %d", candidate.Content, id, index)
			}
		}
		if len(got) != 140 {
			t.Fatalf("resumed scan for %s examined %d facts", candidate.Content, len(got))
		}
	}
	memories[0].Learning.Evidence = "changed model input"
	clear(model.seen)
	if err := worker.compareLearningBatched(t.Context(), batch, memories, &snapshot); !errors.Is(err, domain.ErrLearningComparisonIncomplete) {
		t.Fatalf("changed input must restart: %v", err)
	}
	if got := model.seen[memories[0].Content]; len(got) != 128 || got[0] != 1 {
		t.Fatalf("changed input scan = %v", got)
	}
}

type comparisonScanFixture struct {
	ExtractionRepository
	total    int
	revision string
}

func (f *comparisonScanFixture) BatchLearningComparisons(_ context.Context, _ domain.ExtractionScope, candidates []domain.Memory) ([]*domain.LearningReview, error) {
	out := make([]*domain.LearningReview, len(candidates))
	for index := range out {
		out[index] = &domain.LearningReview{HistoryRevision: f.revision, Incomplete: true}
	}
	return out, nil
}

func (f *comparisonScanFixture) LearningComparisonFacts(_ context.Context, _ domain.ExtractionScope, _ domain.Memory, resume *domain.LearningComparisonCursor, limit int) ([]domain.LearningFact, *domain.LearningComparisonCursor, bool, error) {
	var start int
	if resume != nil {
		start, _ = strconv.Atoi(resume.MemoryID)
	}
	end := min(start+limit, f.total)
	var facts []domain.LearningFact
	for i := start + 1; i <= end; i++ {
		facts = append(facts, domain.LearningFact{ID: strconv.Itoa(i)})
	}
	return facts, &domain.LearningComparisonCursor{MemoryID: strconv.Itoa(end)}, end < f.total, nil
}

type comparisonModelFixture struct {
	Extractor
	seen    map[string][]int
	batched bool
}

func (m *comparisonModelFixture) CompareLearningBatch(_ context.Context, _ domain.ExtractionScope, inputs []domain.LearningComparisonInput) ([]*domain.LearningMatch, error) {
	m.batched = m.batched || len(inputs) > 1
	for _, input := range inputs {
		for _, fact := range input.Existing {
			if fact.BatchItem == 0 {
				id, _ := strconv.Atoi(fact.ID)
				m.seen[input.New.Content] = append(m.seen[input.New.Content], id)
			}
		}
	}
	return make([]*domain.LearningMatch, len(inputs)), nil
}

type comparisonAuthorizer struct{}

func (comparisonAuthorizer) ResolveMemoryAuthorization(context.Context, int64, scopedomain.ScopeType, int64) (scopecontracts.MemoryAuthorization, error) {
	return scopecontracts.MemoryAuthorization{Authorized: true, EventID: 1}, nil
}
