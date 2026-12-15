package application

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

type portraitFixture struct {
	fakeExtractionRepo
	facts []domain.PortraitFact
	saved map[domain.ProfileConsoleQuery]domain.Portrait
}

func (f *portraitFixture) PortraitFacts(context.Context, domain.ProfileConsoleQuery) ([]domain.PortraitFact, error) {
	return f.facts, nil
}
func (f *portraitFixture) CurrentPortrait(_ context.Context, q domain.ProfileConsoleQuery, _ []domain.PortraitFact) (domain.Portrait, error) {
	return f.saved[q], nil
}
func (f *portraitFixture) SavePortrait(_ context.Context, q domain.ProfileConsoleQuery, _ []domain.PortraitFact, p domain.Portrait) error {
	f.saved[q] = p
	return nil
}

func TestPortraitRefreshAfterLearning(t *testing.T) {
	f := &portraitFixture{facts: []domain.PortraitFact{{Content: "读书"}}, saved: map[domain.ProfileConsoleQuery]domain.Portrait{}}
	calls := 0
	generate := func(_ context.Context, _ domain.ProfileConsoleQuery, _ []domain.PortraitFact, check func() error) (string, int, error) {
		calls++
		return "读书。", 1, check()
	}
	w := ExtractionWorker{repo: f, opts: ExtractionWorkerOptions{Portrait: generate}, logger: slog.Default()}
	scope := domain.ExtractionScope{BotID: 1, ScopeType: "group", ScopeID: 2}
	items := []domain.Memory{{SubjectType: domain.SubjectUser, SubjectID: "3"}, {SubjectType: domain.SubjectGroup}, {SubjectType: domain.SubjectUser, SubjectID: "3"}, {SubjectType: domain.SubjectUser, SubjectID: "4"}}
	for range 2 {
		w.refreshPortraits(t.Context(), scope, items, []int{0, 1, 2})
	}
	user := domain.ProfileConsoleQuery{BotID: 1, Kind: "personal", ID: 3}
	group := domain.ProfileConsoleQuery{BotID: 1, Kind: "group", ID: 2}
	if calls != 2 || len(f.saved) != 2 || f.saved[user].Count != 1 || f.saved[group].Count != 1 {
		t.Fatalf("generated %d portraits: %+v", calls, f.saved)
	}
	delete(f.saved, user)
	revoke := func(_ context.Context, _ domain.ProfileConsoleQuery, _ []domain.PortraitFact, check func() error) (string, int, error) {
		if err := check(); err != nil {
			t.Fatal(err)
		}
		f.facts = nil
		return "失效结果", 1, nil
	}
	if err := refreshPortrait(t.Context(), f, user, revoke); !errors.Is(err, domain.ErrProfileEntryMissing) || f.saved[user].Count != 0 {
		t.Fatalf("revoked during generation: %v", err)
	}
	w.refreshPortraits(t.Context(), scope, items, []int{0})
	if calls != 2 {
		t.Fatal("empty profile triggered generation")
	}
}
