package infrastructure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
)

func TestPortraitOnlySendsAuthorizedFacts(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		data, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(data), "喜欢蓝色") || strings.Contains(string(data), "hidden-id") || strings.Contains(string(data), "1234567") {
			t.Error("unexpected portrait input")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"fixture","model":"demo","choices":[{"index":0,"message":{"role":"assistant","content":"偏爱蓝色。"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	generate := NewPortraitGenerator(func(_ context.Context, usage string, bot int64, kind string, id int64) (models.Resolved, error) {
		if usage != "generation" || bot != 42 || kind != "" || id != 0 {
			t.Fatal("unexpected personal model route")
		}
		return models.Resolved{Profile: models.Profile{ID: "demo", Model: "demo", BaseURL: server.URL}, APIKey: "fixture"}, nil
	})
	q := domain.ProfileConsoleQuery{Kind: "personal", BotID: 42, ID: 1234567}
	facts := []domain.PortraitFact{{ID: "hidden-id", Category: "颜色", Content: "喜欢蓝色"}}
	denied := errors.New("revoked")
	if _, _, err := generate(t.Context(), q, facts, func() error { return denied }); !errors.Is(err, denied) || calls.Load() != 0 {
		t.Fatalf("revocation: %v", err)
	}
	if got, n, err := generate(t.Context(), q, facts, func() error { return nil }); err != nil || n != 1 || got != "偏爱蓝色。" || calls.Load() != 1 {
		t.Fatalf("portrait %q, %d: %v", got, n, err)
	}
}
