package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/cloudwego/eino/schema"
)

func TestTopicStreamDeadlines(t *testing.T) {
	for _, mode := range []string{"first_timeout", "idle_timeout", "interrupted", "truncated", "success", "total_timeout"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req map[string]any
				if json.NewDecoder(r.Body).Decode(&req) != nil || req["stream"] != true || req["reasoning_effort"] != "high" {
					t.Error("unexpected request")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				send := func(line string) { fmt.Fprintf(w, "data: %s\n\n", line); w.(http.Flusher).Flush() }
				if mode != "first_timeout" {
					send(`{"choices":[{"delta":{"reasoning_content":"secret"}}]}`)
				}
				switch mode {
				case "first_timeout", "idle_timeout", "total_timeout":
					if mode == "idle_timeout" {
						send(`{"choices":[{"delta":{"content":"{}"}}]}`)
					}
					for i := 0; i < 50; i++ {
						select {
						case <-r.Context().Done():
							return
						case <-time.After(10 * time.Millisecond):
							if mode == "total_timeout" {
								send(`{"choices":[{"delta":{"reasoning_content":"secret"}}]}`)
							} else {
								send(`{"choices":[{"delta":{"role":"assistant","content":" "}}]}`)
							}
						}
					}
				case "interrupted":
					send(`{"choices":[{"delta":{"content":"{}"}}]}`)
				case "truncated":
					send(`{"choices":[{"delta":{"content":"{}"},"finish_reason":"length"}]}`)
				default:
					send(`{"choices":[{"delta":{"content":"{}"},"finish_reason":"stop"}]}`)
				}
				send("[DONE]")
			}))
			defer server.Close()
			client, err := newExtractionChatModel(t.Context(), models.Resolved{Profile: models.Profile{BaseURL: server.URL, Model: "fixture", Thinking: true, ReasoningEffort: "high", PlainReplyReasoningEffort: "no_think"}})
			if err != nil {
				t.Fatal(err)
			}
			a := contracts.TopicAudit{Timings: map[string]int64{}}
			ctx := t.Context()
			if mode == "total_timeout" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 180*time.Millisecond)
				defer cancel()
			}
			msg, err := streamTopics(ctx, client, []*schema.Message{schema.UserMessage("test")}, &a, 150*time.Millisecond, 100*time.Millisecond)
			raw, _ := json.Marshal(a)
			if strings.Contains(string(raw), "secret") {
				t.Fatal("reasoning leaked")
			}
			if mode == "success" {
				if err != nil || msg.Content != "{}" || msg.ReasoningContent != "" {
					t.Fatal(err, a)
				}
			} else if err == nil || msg != nil || a.Failure != mode {
				t.Fatal(err, a)
			}
		})
	}
}

func TestDirectTopics(t *testing.T) {
	rows := []snippet{{ID: 1, Speaker: 9, Label: "游戏：GTNH：阶段", Text: "LV"}, {ID: 2, Speaker: 9, Label: "游戏：GTNH：问题", Text: "EV？"}, {ID: 3, Speaker: 8, Label: "游戏：GTNH：阶段", Text: "HV"}}
	for _, tc := range []struct {
		quote, person     int64
		text, prior, want string
	}{
		{1, 0, "", "", "quote"}, {1, 8, "", "", ""}, {2, 9, "", "", ""}, {0, 9, "GTNH进度", "", "person_entity"}, {0, 9, "", "gtnh", "continuation"}, {0, 9, "GTNHX", "", ""}, {0, 0, "GTNH", "", ""}, {0, 9, "吃什么", "", ""},
	} {
		got, route := directTopics(rows, tc.quote, tc.person, tc.text, tc.prior)
		if route != tc.want || route != "" && (len(got) != 1 || got[0].ID != 1) {
			t.Fatal(tc, got, route)
		}
	}
	conflict := append(rows, snippet{ID: 4, Speaker: 9, Label: "游戏：GTNH：阶段", Text: "MV"})
	if got, _ := directTopics(conflict, 0, 9, "GTNH", ""); len(got) > 0 {
		t.Fatal(got)
	}
}
