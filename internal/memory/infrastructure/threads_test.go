package infrastructure

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
)

func TestThreadPartition(t *testing.T) {
	input := extractionInput{Messages: []extractionInputMessage{{MessageID: 1}, {MessageID: 2}}}
	for _, raw := range []string{
		`{"threads":[{"title":"游戏","messages":[1]}]}`,
		`{"threads":[{"title":"游戏","messages":[1,1,2]}]}`,
		`{"threads":[{"title":"游戏","messages":[1,2],"background":[99]}]}`,
	} {
		if _, err := parseRoutes(raw, input); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestThreadIsolation(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Messages) != 2 {
			t.Error(err)
			return
		}
		calls = append(calls, input.Messages[1].Content)
		answer := `{"candidates":[],"signals":[]}`
		if len(calls) == 1 {
			answer = `{"threads":[{"title":"供电","messages":[11,13],"background":[8]},{"title":"午饭","messages":[12],"background":[]}]}`
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": answer}, "finish_reason": "stop"}}})
	}))
	defer srv.Close()
	e := NewModelExtractor(staticModelResolver{profile: models.Profile{BaseURL: srv.URL, Model: "fixture"}})
	a := &domain.TopicAnalysis{Background: []domain.TopicLine{{ID: 8, Text: "基地电力不足", Thread: 7}}}
	_, err := e.Extract(context.Background(), domain.ExtractionRequest{TokenBudget: 8192, OutputTokens: 1024, Analysis: a, RefreshSources: func(context.Context) error { return nil }, Messages: []domain.ExtractionSourceMessage{{ID: 11, Text: "换涡轮"}, {ID: 12, Text: "吃什么"}, {ID: 13, Text: "换完好了"}}})
	if err != nil || len(calls) != 3 || a.Roots[11] != 7 || a.Roots[13] != 7 || a.Roots[12] != 12 || strings.Contains(calls[1], "吃什么") || !strings.Contains(calls[1], "基地电力不足") || strings.Contains(calls[2], "涡轮") || strings.Contains(calls[2], "电力") {
		t.Fatal(err, calls, a)
	}
}
