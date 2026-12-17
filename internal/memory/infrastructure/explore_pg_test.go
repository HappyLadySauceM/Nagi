//go:build integration

package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
)

func TestExploreUnlearnedHistoryUntilRevocation(t *testing.T) {
	f := newMaintenanceFixture(t, 999773)
	f.policy.AllowHistoryRead = true
	check := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	check(f.scopeRepo.Upsert(f.ctx, f.bot, f.policy))
	f.event, _, _ = f.scopeRepo.ResolveMemoryAuthorization(f.ctx, f.bot, f.policy.ScopeType, f.group)
	repo, _ := NewRepo(f.pool)
	id := f.message(t, "基地换成了水轮机供电")
	trigger := f.message(t, "我之前怎么解决供电的")
	_ = f.message(t, "将来才会看到的发言")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "将来才会") {
			t.Error("future source")
		}
		response := `{"ids":[],"category":"none","search":"基地供电"}`
		if calls.Add(1) > 1 {
			if !strings.Contains(string(raw), "水轮机") {
				t.Error("no source")
			}
			response = fmt.Sprintf(`{"ids":[%d],"category":"game"}`, id)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: "))
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "delta": map[string]any{"role": "assistant", "content": response}}}})
		_, _ = w.Write([]byte("\ndata: [DONE]\n\n"))
	}))
	defer server.Close()
	s := TopicSelector{repo, staticModelResolver{profile: models.Profile{BaseURL: server.URL, Model: "test", TimeoutSeconds: 5}, apiKey: "test"}, func(context.Context) contextbudget.Config { return contextbudget.Default() }}
	q := contracts.TopicQuery{ProfileRequest: contracts.ProfileRequest{BotID: f.bot, ConversationID: f.conversation.String(), Kind: "group", UserID: f.user, TargetID: f.group, TriggerID: trigger}, Stage: "intent"}
	ctx := contracts.WithTopicRound(f.ctx)
	m := contracts.RecallTopics(ctx, &s, q)
	q.Stage = "reply"
	p := contracts.ExploreTopics(ctx, &s, q, m)
	if !strings.Contains(p.Context, "水轮机") || calls.Load() != 2 {
		t.Fatal(m.Audit, p.Audit, calls.Load())
	}
	f.policy.AllowHistoryRead = false
	check(f.scopeRepo.Upsert(f.ctx, f.bot, f.policy))
	if after := s.SelectTopics(f.ctx, q); after.Context != "" || calls.Load() != 2 {
		t.Fatal("queried revoked history")
	}
	if _, err := s.RestoreTopics(ctx, q.ProfileRequest, p.Proof); err == nil {
		t.Fatal("revoked evidence")
	}
}
