package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/testsupport"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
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
			choices := fixtureParticipationOptions(req.State.TriggerID, "new_to_bot")
			choices["information_needs.personal_memory"], choices["memory_action"] = "yes", "recall"
			choices["subject_resolution"], choices["memory_subjects.member_1"] = "resolved", "yes"
			writeFixtureParticipation(t, w, choices, fixtureQuestionSet(raw))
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
			Questions map[string]json.RawMessage
			State     struct {
				TriggerID string `json:"trigger_id"`
			}
		}
		if r.URL.Path != "/systemone" || json.NewDecoder(r.Body).Decode(&req) != nil || req.State.TriggerID == "" {
			t.Error("unauthorized model dispatched")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeFixtureParticipation(t, w, fixtureParticipationOptions(req.State.TriggerID, "new_to_bot"), req.Questions)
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

func fixtureDecisionsTransport(t *testing.T, server *httptest.Server) intentinfra.RequestTransport {
	t.Helper()
	t.Setenv("NO_PROXY", "api.openai.com")
	transport := intentinfra.NewRequestTransport()
	transport.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	transport.TLSConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	transport.TLSConfig.ServerName = "example.com"
	return transport
}

func writeFixtureOpenAIDecisions(t *testing.T, w http.ResponseWriter, data json.RawMessage, selected map[string]string) {
	t.Helper()
	var questions []struct {
		Name, Type string
		Choices    []struct{ Value string }
	}
	if json.Unmarshal(data, &questions) != nil || len(questions) == 0 {
		t.Error("missing native decision questions")
		http.Error(w, "bad fixture", http.StatusBadRequest)
		return
	}
	answers := make([]map[string]string, 0, len(questions))
	for _, question := range questions {
		value := fixtureParticipationChoice(question.Name, selected)
		if question.Type != "choice" || len(question.Choices) < 2 ||
			!slices.ContainsFunc(question.Choices, func(c struct{ Value string }) bool { return c.Value == value }) {
			t.Errorf("question %q did not offer fixture choice %q", question.Name, value)
			http.Error(w, "bad fixture", http.StatusBadRequest)
			return
		}
		answers = append(answers, map[string]string{"name": question.Name, "choice": value, "type": "choice"})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"model": modelhttp.OpenAIDecisionsModel, "answers": answers, "usage": map[string]int{"input_tokens": 27, "output_tokens": 0},
	})
}

func TestSyntheticOpenAIDecisionsDispatch(t *testing.T) {
	var dispatched atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := dispatched.Add(1)
		var req struct {
			Model, Input string
			Questions    json.RawMessage
		}
		var state struct {
			TriggerID string `json:"trigger_id"`
		}
		if r.URL.Path != "/v1/decisions" || r.Host != "api.openai.com" ||
			json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != modelhttp.OpenAIDecisionsModel ||
			json.Unmarshal([]byte(req.Input), &state) != nil || state.TriggerID == "" ||
			!strings.Contains(req.Input, "纸画南瓜") || strings.Contains(req.Input, "opaque-fixture-id") {
			t.Error("unexpected native decision request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		action := "new_to_bot"
		if call == 1 {
			action = "to_other"
		}
		if (call == 2) != strings.Contains(string(req.Questions), "小窗复核") {
			t.Error("native review questions did not match the stage")
		}
		writeFixtureOpenAIDecisions(t, w, req.Questions, fixtureParticipationOptions(state.TriggerID, action))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		Intent: config.Intent{Enabled: true, Provider: modelhttp.OpenAIDecisionsProtocol, Endpoint: modelhttp.OpenAIDecisionsEndpoint,
			Model: modelhttp.OpenAIDecisionsModel, Timeout: config.Duration(time.Second)},
		Role: config.Role{BotName: "Nagi"},
	}
	preview := BuildSyntheticPreview(cfg, settingsapp.NewProvider(settingsapp.Snapshot{Settings: settingsapp.FromConfig(cfg)})).(*configuredSyntheticPreview)
	preview.transport = fixtureDecisionsTransport(t, upstream)
	fixture := intent.SyntheticCase{ID: "opaque-fixture-id", State: intent.SyntheticDialogueState{SelfSender: "bot", TriggerID: "msg", DecisionAtMS: 1000,
		Messages: []intent.SyntheticMessage{{ID: "msg", Sender: "speaker", Text: "请解释一下？", AtMS: 1000, Mentions: []string{"bot"}, ImageDescription: "纸画南瓜"}},
	}}
	denied := intent.WithSyntheticDispatchCheck(t.Context(), func(context.Context) error { return mcpaccess.ErrDenied })
	if _, err := preview.Evaluate(denied, fixture); !errors.Is(err, mcpaccess.ErrDenied) || dispatched.Load() != 0 {
		t.Fatalf("denied decision reached provider: requests=%d, error=%v", dispatched.Load(), err)
	}
	result, err := preview.Evaluate(t.Context(), fixture)
	if err != nil || result.Outcome != "reply" || dispatched.Load() != 2 || result.ModelRequests != 2 ||
		result.FirstCall == nil || result.ReviewCall == nil || result.FinalStage != "review" ||
		result.ReviewCall.Protocol != modelhttp.OpenAIDecisionsProtocol ||
		result.ReviewCall.InputTokens == nil || *result.ReviewCall.InputTokens != 27 ||
		result.FirstCall.Model != modelhttp.OpenAIDecisionsModel || result.FirstCall.Protocol != modelhttp.OpenAIDecisionsProtocol ||
		result.FirstCall.InputTokens == nil || *result.FirstCall.InputTokens != 27 ||
		result.FirstCall.OutputTokens == nil || *result.FirstCall.OutputTokens != 0 {
		t.Fatalf("unexpected synthetic native decision: %+v, error=%v", result, err)
	}
}
