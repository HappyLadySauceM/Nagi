package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/testsupport"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	mcpaccess "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/nagimcp"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

func TestSyntheticPreviewThroughStreamableMCP(t *testing.T) {
	var decisions, generations atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/systemone":
			decisions.Add(1)
			var req struct {
				Model string
				State struct {
					TriggerID string `json:"trigger_id"`
				}
			}
			if json.Unmarshal(raw, &req) != nil || req.Model != "fixture-systemone" || req.State.TriggerID == "" ||
				!strings.Contains(string(raw), "speaker_background_untrusted") || !strings.Contains(string(raw), "栗子南瓜汤") ||
				strings.Contains(string(raw), "never-forward-case-id") ||
				strings.Contains(string(raw), "image_url") {
				t.Error("unexpected SystemOne request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			choices := map[string]string{"addressee": "directed_to_this_robot", "relation": "new", "response_need": "needed", "reply_path": "history_or_memory", "control": "none", "refs": req.State.TriggerID}
			answers := make(map[string]map[string]string, len(choices))
			for key, choice := range choices {
				answers[key] = map[string]string{"choice": choice}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
		case "/v1/chat/completions":
			generations.Add(1)
			var req struct {
				Model    string
				Messages []struct{ Content string }
				Stream   bool
				Tools    []json.RawMessage
			}
			if json.Unmarshal(raw, &req) != nil || req.Model != "fixture-generation" || !req.Stream || len(req.Tools) != 0 ||
				len(req.Messages) != 2 || !strings.Contains(req.Messages[0].Content, "栗子南瓜汤") ||
				!strings.Contains(req.Messages[1].Content, "小岚") || !strings.Contains(req.Messages[1].Content, "纸画南瓜") ||
				strings.Contains(string(raw), "never-forward-case-id") || strings.Contains(string(raw), "image_url") {
				t.Error("unexpected generation request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"你喜欢栗子南瓜汤。\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[],\"usage\":{\"prompt_tokens\":17,\"completion_tokens\":3,\"total_tokens\":20}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		default:
			t.Error("unexpected model destination")
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	cfg := &config.Config{
		Role:   config.Role{BotName: "Nagi"},
		AI:     config.AI{Enabled: true, BaseURL: upstream.URL + "/v1", Model: "fixture-generation"},
		Intent: config.Intent{Enabled: true, Provider: "systemone", Endpoint: upstream.URL + "/systemone", Model: "fixture-systemone"},
	}
	provider := settingsapp.NewProvider(settingsapp.Snapshot{Settings: settingsapp.FromConfig(cfg)})
	preview := BuildSyntheticPreview(cfg, provider)
	const token = "nagi_mcp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	auth := testsupport.NewSyntheticMCPAccess(token)
	handler, err := nagimcp.Mount(http.NotFoundHandler(), nagimcp.NewServer(preview, auth, nil, nil), auth, "")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "synthetic-preview-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: server.URL + nagimcp.Path, DisableStandaloneSSE: true, MaxRetries: -1,
		HTTPClient: modelhttp.Client(server.Client(), map[string]string{"Authorization": "Bearer " + token}),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	sample := intent.SyntheticCase{ID: "never-forward-case-id", State: intent.SyntheticDialogueState{
		SelfSender: "nagi", TriggerID: "fictional-trigger", DecisionAtMS: 1000,
		Messages:             []intent.SyntheticMessage{{ID: "fictional-trigger", Sender: "fictional-speaker", Text: "我喜欢喝什么？", AtMS: 1000, Mentions: []string{"nagi"}, ImageDescription: "纸画南瓜"}},
		SyntheticParticipant: &intent.SyntheticParticipant{DisplayName: "小岚", Memories: []intent.SyntheticMemory{{Kind: "preference", Value: "喜欢栗子南瓜汤。"}}},
	}}
	decisionResult, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "nagi_intent_evaluate", Arguments: sample})
	var decision intent.SyntheticDecision
	if err != nil || decisionResult.IsError {
		t.Fatalf("evaluate failed: %+v, %v", decisionResult, err)
	}
	decodeMCPPreview(t, decisionResult.StructuredContent, &decision)
	if decision.Outcome != "reply" || decision.ReplyPath != "history_or_memory" || decision.FirstCall == nil || decision.FirstCall.Requests != 1 ||
		decision.FirstCall.Model != "fixture-systemone" || decision.FirstCall.InputTokens != nil || decision.MemoryHits != 1 || generations.Load() != 0 {
		t.Fatalf("unexpected decision: %+v", decision)
	}
	replyResult, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "nagi_reply_preview", Arguments: sample})
	if err != nil || replyResult.IsError {
		t.Fatalf("reply preview failed: %+v, %v", replyResult, err)
	}
	var reply intent.SyntheticReply
	decodeMCPPreview(t, replyResult.StructuredContent, &reply)
	if reply.Status != "generated" || reply.Text != "你喜欢栗子南瓜汤。" || reply.Generation == nil ||
		reply.Generation.Requests != 1 || reply.Generation.Model != "fixture-generation" ||
		reply.Generation.InputTokens == nil || *reply.Generation.InputTokens != 17 || reply.Generation.OutputTokens == nil || *reply.Generation.OutputTokens != 3 ||
		decisions.Load() != 2 || generations.Load() != 1 {
		t.Fatalf("unexpected reply preview: %+v, decisions=%d, generations=%d", reply, decisions.Load(), generations.Load())
	}
}

func decodeMCPPreview(t *testing.T, v any, out any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatal(err)
	}
}

func TestSyntheticDispatchAuthorization(t *testing.T) {
	var dispatched atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatched.Add(1)
		var req struct {
			State struct {
				TriggerID string `json:"trigger_id"`
			}
		}
		if r.URL.Path != "/systemone" || json.NewDecoder(r.Body).Decode(&req) != nil || req.State.TriggerID == "" {
			t.Error("unauthorized model dispatched")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		choices := map[string]string{"addressee": "directed_to_this_robot", "relation": "new", "response_need": "needed",
			"reply_path": "ordinary", "control": "none", "refs": req.State.TriggerID}
		answers := make(map[string]map[string]string, len(choices))
		for key, choice := range choices {
			answers[key] = map[string]string{"choice": choice}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	}))
	defer upstream.Close()
	cfg := &config.Config{
		Intent: config.Intent{Enabled: true, Provider: "systemone", Endpoint: upstream.URL + "/systemone", Model: "fixture"},
		AI:     config.AI{Enabled: true, BaseURL: upstream.URL + "/v1", Model: "fixture-generation"},
	}
	preview := BuildSyntheticPreview(cfg, settingsapp.NewProvider(settingsapp.Snapshot{Settings: settingsapp.FromConfig(cfg)}))
	sample := intent.SyntheticCase{ID: "fictional", State: intent.SyntheticDialogueState{SelfSender: "bot", TriggerID: "msg", DecisionAtMS: 1000,
		Messages: []intent.SyntheticMessage{{ID: "msg", Sender: "speaker", Text: "请解释一下？", AtMS: 1000, Mentions: []string{"bot"}}},
	}}
	for _, allowed := range []int32{0, 1} {
		var checks atomic.Int32
		ctx := intent.WithSyntheticDispatchCheck(t.Context(), func(context.Context) error {
			if checks.Add(1) > allowed {
				return mcpaccess.ErrDenied
			}
			return nil
		})
		reply, err := preview.ReplyPreview(ctx, sample)
		if !errors.Is(err, mcpaccess.ErrDenied) || dispatched.Load() != allowed || reply.Text != "" ||
			reply.Decision.FirstCall == nil || int32(reply.Decision.FirstCall.Requests) != allowed {
			t.Fatalf("authorization with %d allowed writes: reply=%+v, dispatched=%d, error=%v", allowed, reply, dispatched.Load(), err)
		}
	}
}
