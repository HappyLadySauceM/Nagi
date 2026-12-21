package builtin

import (
	"context"
	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/contracts"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	pluginsapp "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	"github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	"testing"
)

func TestHistoryArgumentRange(t *testing.T) {
	q, err := historyArguments(`{"query":"版本","since":"2026-01-01T00:00:00Z","until":"2026-01-02T00:00:00Z","with_context":true}`)
	if err != nil || !q.WithContext || !q.Until.After(q.After) {
		t.Fatal(q, err)
	}
	if _, err := historyArguments(`{"since":"2026-01-01T00:00:00Z","until":"2025-12-01T00:00:00Z"}`); err == nil {
		t.Fatal("reversed range")
	}
}

type historyEvidence struct{ hits []conversation.HistoryHit }

func (s *historyEvidence) Search(context.Context, conversation.HistoryRequest) ([]conversation.HistoryHit, error) {
	return s.hits, nil
}

func TestGroupTopicSearchRechecksEvidence(t *testing.T) {
	s := &historyEvidence{}
	tools, err := NewHistoryProvider(s).Tools(t.Context())
	if err != nil || tools[0].Descriptor.Permission != contracts.HistorySearchToolID {
		t.Fatal("missing history permission")
	}
	scope := memoryScope()
	scope.ResourceToolsOnly = true
	scope.AuthorizeHistory = func(context.Context) error { return nil }
	scope.Reauthorize = func(context.Context, contracts.ToolDescriptor) error { return nil }
	ctx := memory.WithRunReads(pluginsapp.WithScope(contracts.WithProactiveLookup(t.Context()), scope))
	const query = `{"query":"活动"}`
	if _, err := tools[0].Invoke(ctx, query); err == nil {
		t.Fatal("accepted empty response")
	}
	s.hits = []conversation.HistoryHit{{ID: 12, Text: "周日"}}
	for _, args := range []string{`{"query":"活动","sender_id":"200"}`, `{"query":"活动","with_context":true}`, `{}`} {
		if _, err := tools[0].Invoke(ctx, args); err == nil {
			t.Fatal("accepted unrestricted search")
		}
	}
	if _, err := tools[0].Invoke(ctx, query); err != nil || memory.ValidateRunReads(ctx) != nil {
		t.Fatal("missing authorized evidence", err)
	}
	s.hits = nil
	if memory.ValidateRunReads(ctx) == nil {
		t.Fatal("recalled history remained valid")
	}
}
