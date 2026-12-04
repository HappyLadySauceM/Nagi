package application

import (
	"reflect"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func TestReplyHistoryWaitEvidence(t *testing.T) {
	old := domain.Message{RowID: 11, Text: "fragment"}
	next := domain.Message{RowID: 12, Text: "next"}
	before := domain.Message{RowID: 9}
	raw := domain.Message{RowID: 11, Text: "untrimmed"}
	in := domain.Input{Recent: []domain.Message{before, raw}, Request: &domain.RequestContext{Accumulated: []domain.Message{old}, Delta: []domain.Message{next}}}
	in.Policy.AllowHistoryRead = true
	check := func(want []domain.Message) {
		t.Helper()
		if got := replyHistory(in, domain.FinalDecision{Decision: domain.DecisionReply}); !reflect.DeepEqual(got, want) {
			t.Fatalf("history=%+v want=%+v", got, want)
		}
	}
	check([]domain.Message{before, old, next})
	if !reflect.DeepEqual(in.Recent[1], raw) {
		t.Fatal("mutated recent history")
	}
	in.Recent = []domain.Message{before}
	in.Request.Delta = nil
	check([]domain.Message{before, old})
	in.Policy.AllowHistoryRead = false
	check(nil)
}
