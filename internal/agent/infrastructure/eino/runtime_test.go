// Tests for the Eino runtime event loop with a fake chat model.
// Eino 运行时事件循环的测试，使用假聊天模型。
package eino

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	mediacontracts "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	pluginsapp "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	pc "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	einoTools "github.com/HappyLadySauceM/Nagi/internal/plugins/infrastructure/eino"
	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components"
	"github.com/cloudwego/eino/components/tool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
)

// fakeModel returns canned replies in order and records call counts.
// fakeModel 按顺序返回预置回复并记录调用次数。
type fakeModel struct {
	replies []*schema.Message
	err     error
	block   bool
	calls   int
}

func (f *fakeModel) Generate(ctx context.Context, _ []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	f.calls++
	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.err != nil {
		return nil, f.err
	}
	if len(f.replies) == 0 {
		return &schema.Message{Role: schema.Assistant, Content: ""}, nil
	}
	reply := f.replies[0]
	f.replies = f.replies[1:]
	return reply, nil
}

func (f *fakeModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("stream not used by these tests")
}

func testRequest() contracts.Request {
	return contracts.Request{
		BotID: 100, ConversationID: "conv-1", Kind: "private", TargetID: 200,
		SenderID: 200, MessageID: 5001, JobID: 11,
		Messages: []contracts.Message{
			{Role: "system", Content: "你是助手"},
			{Role: "user", Content: "[用户200] 你好"},
		},
	}
}

// TestRuntimeReturnsAssistantReply verifies text, model and token usage are
// surfaced from the terminal assistant message.
// TestRuntimeReturnsAssistantReply 验证终态助手消息的正文、模型与 token 用量。
func TestRuntimeReturnsAssistantReply(t *testing.T) {
	fake := &fakeModel{replies: []*schema.Message{{
		Role:    schema.Assistant,
		Content: "你好，有什么可以帮你？",
		ResponseMeta: &schema.ResponseMeta{Usage: &schema.TokenUsage{
			PromptTokens: 11, CompletionTokens: 3,
		}},
	}}}
	runtime := newRuntimeWithModel(Config{Model: "test-model", Timeout: time.Second}, fake)

	result, err := runtime.Run(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if result.Text != "你好，有什么可以帮你？" {
		t.Fatalf("text = %q", result.Text)
	}
	if result.Model != "test-model" {
		t.Fatalf("model = %q", result.Model)
	}
	if result.InputUsage != 11 || result.OutputUsage != 3 {
		t.Fatalf("usage = %d/%d", result.InputUsage, result.OutputUsage)
	}
	if fake.calls != 1 {
		t.Fatalf("model calls = %d, want 1", fake.calls)
	}
}

// TestRuntimePropagatesModelError verifies a model failure fails the run.
// TestRuntimePropagatesModelError 验证模型失败会导致整次运行失败。
func TestRuntimePropagatesModelError(t *testing.T) {
	fake := &fakeModel{err: errors.New("boom")}
	runtime := newRuntimeWithModel(Config{Model: "test-model", Timeout: time.Second}, fake)

	if _, err := runtime.Run(context.Background(), testRequest()); err == nil {
		t.Fatal("expected the model error to surface")
	}
}

// TestRuntimeRequiresMessages verifies an empty request is rejected before any
// model call.
// TestRuntimeRequiresMessages 验证空请求在调用模型前被拒绝。
func TestRuntimeRequiresMessages(t *testing.T) {
	fake := &fakeModel{}
	runtime := newRuntimeWithModel(Config{Model: "test-model", Timeout: time.Second}, fake)

	if _, err := runtime.Run(context.Background(), contracts.Request{}); err == nil {
		t.Fatal("empty messages must be rejected")
	}
	if fake.calls != 0 {
		t.Fatalf("model must not be called, calls = %d", fake.calls)
	}
}

// TestRuntimeHonorsTimeout verifies the per-run deadline aborts a stuck model.
// TestRuntimeHonorsTimeout 验证单次运行超时会中断卡住的模型调用。
func TestRuntimeHonorsTimeout(t *testing.T) {
	fake := &fakeModel{block: true}
	runtime := newRuntimeWithModel(Config{Model: "test-model", Timeout: time.Second}, fake)
	req := testRequest()
	req.Timeout = 30 * time.Millisecond

	started := time.Now()
	_, err := runtime.Run(context.Background(), req)
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("timeout not honored, elapsed = %s", elapsed)
	}
}

// TestModelForReusesDefaultAndCachesBudgets verifies that a per-request output
// budget selects a dedicated model while the default budget reuses the shared
// one, and that repeated budgets are built only once.
// TestModelForReusesDefaultAndCachesBudgets 验证按请求输出预算选择专用模型，
// 默认预算复用共享模型，且相同预算只构建一次。
func TestModelForReusesDefaultAndCachesBudgets(t *testing.T) {
	shared := &fakeModel{}
	dedicated := &fakeModel{}
	builds := 0
	r := &Runtime{
		model: shared,
		builder: func(context.Context, int) (model.BaseModel[*schema.Message], error) {
			builds++
			return dedicated, nil
		},
		cfg:    Config{MaxOutputTokens: 100},
		models: make(map[int]model.BaseModel[*schema.Message]),
	}
	ctx := context.Background()

	for _, budget := range []int{0, 100} {
		got, err := r.modelFor(ctx, budget)
		if err != nil || got != model.BaseModel[*schema.Message](shared) {
			t.Fatalf("budget %d must reuse the default model (err=%v)", budget, err)
		}
	}
	first, err := r.modelFor(ctx, 64)
	if err != nil {
		t.Fatalf("model for 64 tokens: %v", err)
	}
	second, err := r.modelFor(ctx, 64)
	if err != nil {
		t.Fatalf("second model for 64 tokens: %v", err)
	}
	if builds != 1 || first != second || first != model.BaseModel[*schema.Message](dedicated) {
		t.Fatalf("budget cache: builds=%d same=%v", builds, first == second)
	}
}

// TestToSchemaMessagesMapsRoles verifies role mapping and unknown-role fallback.
// TestToSchemaMessagesMapsRoles 验证角色映射与未知角色回退。
func TestToSchemaMessagesMapsRoles(t *testing.T) {
	messages := toSchemaMessages([]contracts.Message{
		{Role: "system", Content: "s"},
		{Role: "assistant", Content: "a"},
		{Role: "user", Content: "u"},
		{Role: "weird", Content: "x"},
	})
	if len(messages) != 4 {
		t.Fatalf("len = %d", len(messages))
	}
	if messages[0].Role != schema.System || messages[1].Role != schema.Assistant || messages[2].Role != schema.User {
		t.Fatalf("roles = %v/%v/%v", messages[0].Role, messages[1].Role, messages[2].Role)
	}
	if messages[3].Role != schema.User {
		t.Fatalf("unknown role must fall back to user, got %v", messages[3].Role)
	}
	if !strings.Contains(messages[2].Content, "u") {
		t.Fatalf("content lost: %+v", messages[2])
	}
}

type toolCapableModel struct{ *fakeModel }

func (m *toolCapableModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func TestUnusedCredentialGrantKeepsMessageTrace(t *testing.T) {
	for _, sensitive := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "credentials"}[sensitive], func(t *testing.T) {
			secret := "fixture-credential-secret"
			calls := 0
			redactedCalls := 0
			redactedHandler := callbacks.NewHandlerBuilder().OnStartFn(func(ctx context.Context, _ *callbacks.RunInfo, _ callbacks.CallbackInput) context.Context {
				redactedCalls++
				return ctx
			}).Build()
			handler := callbacks.NewHandlerBuilder().OnStartFn(func(ctx context.Context, _ *callbacks.RunInfo, _ callbacks.CallbackInput) context.Context {
				calls++
				return ctx
			}).Build()
			cfg := Config{Timeout: time.Second, MaxSteps: 3, Handlers: []callbacks.Handler{handler}, SensitiveHandlers: []callbacks.Handler{redactedHandler}, Tools: func(context.Context, contracts.Request) []tool.BaseTool {
				return einoTools.ToBaseTools([]pc.RegisteredTool{{Descriptor: pc.ToolDescriptor{ID: "qq.get_credentials", Description: "credentials", Sensitive: sensitive}, Invoke: func(context.Context, string) (string, error) { return secret, nil }}})
			}}
			chatModel := &toolCapableModel{&fakeModel{replies: []*schema.Message{
				{Role: schema.Assistant, Content: "finished"},
			}}}
			ctx := observability.WithContentState(context.Background())
			runtime := newRuntimeWithModel(cfg, chatModel)
			result, err := runtime.Run(ctx, testRequest())
			if err != nil || result.Text != "finished" {
				t.Fatalf("run: %+v %v", result, err)
			}
			if observability.ContentSuppressed(ctx) {
				t.Fatal("grant alone suppressed the transcript")
			}
			if redactedCalls != 0 {
				t.Fatal("ordinary run used redacted callback")
			}
			if calls == 0 {
				t.Fatal("ordinary run lost callbacks")
			}
		})
	}
}

// TestImagesSurviveConversionAndToolBatchNormalization verifies real image parts and complete tool pairing.
// TestImagesSurviveConversionAndToolBatchNormalization 验证图片内容及完整工具配对不丢失。
func TestImagesSurviveConversionAndToolBatchNormalization(t *testing.T) {
	messages := toSchemaMessages([]contracts.Message{{Role: "user", Parts: []mediacontracts.Part{{Text: "看图片"}, {MIME: "image/png", Base64: "iVBORw0KGgo="}}}})
	if len(messages) != 1 || len(messages[0].UserInputMultiContent) != 2 || messages[0].UserInputMultiContent[1].Image.Base64Data == nil {
		t.Fatal("image input lost")
	}
	image := messages[0].UserInputMultiContent[1]
	state := &adk.ChatModelAgentState{Messages: []*schema.Message{schema.AssistantMessage("", []schema.ToolCall{{ID: "a"}, {ID: "b"}}), {Role: schema.Tool, ToolCallID: "a", UserInputMultiContent: []schema.MessageInputPart{{Type: schema.ChatMessagePartTypeText, Text: "时间戳1秒"}, image}}, {Role: schema.Tool, ToolCallID: "b", Content: "other result"}}}
	if err := normalizeToolImages(context.Background(), state); err != nil {
		t.Fatal(err)
	}
	if len(state.Messages) != 4 || state.Messages[1].Role != schema.Tool || state.Messages[2].Role != schema.Tool || state.Messages[3].Role != schema.User || len(state.Messages[3].UserInputMultiContent) != 1 {
		t.Fatal("tool images broke pairing")
	}
	if err := normalizeToolImages(context.Background(), state); err != nil || len(state.Messages) != 4 {
		t.Fatal("normalization duplicated images")
	}
}

func TestSensitiveCallbackRedactsErrorEventsAndCancellation(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "cancellation"}[cancelled], func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			defer provider.Shutdown(context.Background())
			raw, err := NewLangfuseHandler(context.Background(), provider, LangfuseConfig{BaseURL: "http://example.invalid", PublicKey: "fixture", SecretKey: "fixture", RedactContent: true})
			if err != nil {
				t.Fatal(err)
			}
			handler := privateErrorHandler{raw}
			secret := "private-cookie-and-data-image-base64"
			parent, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			info := &callbacks.RunInfo{Name: "private-tool", Type: "tool", Component: components.ComponentOfTool}
			ctx := handler.OnStart(parent, info, secret)
			cause := errors.New(secret)
			if cancelled {
				cancel(cause)
				if ctx.Err() != context.Canceled {
					t.Fatal("cancellation lost")
				}
				cause = context.Canceled
			}
			handler.OnError(ctx, info, cause)
			if err = raw.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			spans := recorder.Ended()
			if len(spans) == 0 {
				t.Fatal("missing telemetry")
			}
			for _, span := range spans {
				b, _ := json.Marshal(map[string]any{"attributes": span.Attributes(), "events": span.Events(), "status": span.Status()})
				if strings.Contains(string(b), secret) {
					t.Fatal("private error leaked to telemetry")
				}
			}
		})
	}
}

func TestSensitiveRuntimeFailureKeepsSafeGenerationTrace(t *testing.T) {
	secret := "private-image-data-and-cookie-error"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": secret, "type": "invalid_request_error"}})
	}))
	defer server.Close()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer provider.Shutdown(context.Background())
	h, err := NewLangfuseHandler(context.Background(), provider, LangfuseConfig{BaseURL: "http://example.invalid", PublicKey: "fixture", SecretKey: "fixture", RedactContent: true})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{BaseURL: server.URL, APIKey: "fixture", Model: "fixture", Timeout: time.Second, HTTPTimeout: time.Second, SensitiveHandlers: []callbacks.Handler{h}, Tools: func(context.Context, contracts.Request) []tool.BaseTool {
		return einoTools.ToBaseTools([]pc.RegisteredTool{{Descriptor: pc.ToolDescriptor{ID: "private_tool", Description: "private tool", Sensitive: true}, Invoke: func(context.Context, string) (string, error) { return "unused", nil }}})
	}}
	runtime, err := NewRuntime(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.Run(context.Background(), testRequest()); err == nil {
		t.Fatal("expected upstream error")
	} else if strings.Contains(err.Error(), secret) {
		t.Fatal("private upstream error escaped into application logs")
	}
	if err = h.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	spans := recorder.Ended()
	if len(spans) == 0 {
		t.Fatal("model trace missing")
	}
	generation := false
	for _, span := range spans {
		b, _ := json.Marshal(map[string]any{"attributes": span.Attributes(), "events": span.Events(), "status": span.Status()})
		if strings.Contains(string(b), secret) {
			t.Fatal("private upstream error leaked")
		}
		for _, attr := range span.Attributes() {
			if string(attr.Key) == "langfuse.observation.type" && attr.Value.AsString() == "generation" {
				generation = true
			}
		}
	}
	if !generation {
		t.Fatal("generation observation missing")
	}
}

func TestGenerationTelemetryPreservesModelAndUsage(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		stream, redact, usage bool
	}{
		{"ordinary", false, false, true},
		{"redacted", false, true, true},
		{"streamed", true, true, true},
		{"unknown", false, true, false},
		{"streamed_unknown", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			t.Cleanup(func() { _ = provider.Shutdown(ctx) })
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req struct {
					Model         string `json:"model"`
					Stream        bool   `json:"stream"`
					StreamOptions struct {
						IncludeUsage bool `json:"include_usage"`
					} `json:"stream_options"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "fixture-model" || req.Stream != tc.stream || (tc.stream && !req.StreamOptions.IncludeUsage) {
					t.Errorf("unexpected model request: %+v, %v", req, err)
					http.Error(w, "unexpected fixture request", http.StatusBadRequest)
					return
				}
				const usage = `"usage":{"prompt_tokens":17,"completion_tokens":3,"total_tokens":20,"prompt_tokens_details":{"cached_tokens":6},"completion_tokens_details":{"reasoning_tokens":1}}`
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"fixture-reply\"}}]}\n\n")
					fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
					if tc.usage {
						fmt.Fprintf(w, "data: {\"id\":\"fixture\",\"choices\":[],%s}\n\n", usage)
					}
					fmt.Fprint(w, "data: [DONE]\n\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"fixture","choices":[{"index":0,"message":{"role":"assistant","content":"fixture-reply"},"finish_reason":"stop"}]`)
				if tc.usage {
					fmt.Fprintf(w, ",%s", usage)
				}
				fmt.Fprint(w, "}")
			}))
			t.Cleanup(server.Close)
			h, err := NewLangfuseHandler(ctx, provider, LangfuseConfig{BaseURL: server.URL, PublicKey: "fixture", SecretKey: "fixture", RedactContent: tc.redact})
			if err != nil {
				t.Fatal(err)
			}
			var handler callbacks.Handler = h
			if tc.redact {
				handler = privateErrorHandler{h}
			}
			r, err := NewRuntime(ctx, Config{BaseURL: server.URL, APIKey: "fixture", Model: "fixture-model"})
			if err != nil {
				t.Fatal(err)
			}
			info := &callbacks.RunInfo{Name: "fixture generation", Component: components.ComponentOfChatModel}
			ctx = callbacks.InitCallbacks(ctx, info, handler)
			prompt := "fixture-prompt"
			if !tc.redact {
				prompt += strings.Repeat("长", 1_400_000) + "末尾"
			}
			in := []*schema.Message{schema.UserMessage(prompt)}
			var msg *schema.Message
			if tc.stream {
				stream, err := r.model.Stream(ctx, in)
				if err != nil {
					t.Fatal(err)
				}
				msg, err = drainStream(stream, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				msg, err = r.model.Generate(ctx, in)
				if err != nil {
					t.Fatal(err)
				}
			}
			if msg == nil || msg.Content != "fixture-reply" || calls.Load() != 1 {
				t.Fatalf("unexpected reply or calls: %v, %d", msg, calls.Load())
			}
			flushCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			if err := h.Shutdown(flushCtx); err != nil {
				t.Fatal(err)
			}
			spans := recorder.Ended()
			if len(spans) != 1 {
				t.Fatalf("expected one model span, got %d", len(spans))
			}
			attrs := map[attribute.Key]attribute.Value{}
			for _, a := range spans[0].Attributes() {
				attrs[a.Key] = a.Value
			}
			if attrs["langfuse.observation.type"].AsString() != "generation" || attrs["langfuse.observation.model.name"].AsString() != "fixture-model" {
				t.Fatalf("generation attributes = %v", attrs)
			}
			for key, want := range map[attribute.Key]int64{
				"gen_ai.usage.input_tokens": 17, "gen_ai.usage.output_tokens": 3, "gen_ai.usage.total_tokens": 20,
				"gen_ai.usage.cache_read.input_tokens": 6, "gen_ai.usage.reasoning.output_tokens": 1,
			} {
				if value, exists := attrs[key]; exists != tc.usage || exists && value.AsInt64() != want {
					t.Errorf("usage %s = %v (exists %v), want %d (exists %v)", key, value, exists, want, tc.usage)
				}
			}
			if !tc.redact && !strings.Contains(attrs["langfuse.observation.input"].AsString(), prompt) {
				t.Fatal("generation input truncated")
			}
			if tc.redact {
				for _, key := range []attribute.Key{"langfuse.observation.input", "langfuse.observation.output"} {
					if attrs[key].AsString() != redactedValue {
						t.Errorf("%s was not redacted", key)
					}
				}
			}
		})
	}
}

type consentTransportReader struct {
	version memory.Memory
	revoked atomic.Bool
}

func (r *consentTransportReader) RecallDetail(context.Context, memory.DetailRequest) (memory.Memory, bool, error) {
	return r.version, !r.revoked.Load(), nil
}

func TestGenerationConsentChecksFirstApplicationWrite(t *testing.T) {
	for _, secure := range []bool{false, true} {
		for _, revoke := range []bool{false, true} {
			t.Run(fmt.Sprintf("tls=%v/revoke=%v", secure, revoke), func(t *testing.T) {
				var hits atomic.Int32
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.ProtoMajor != 1 {
						t.Errorf("uncontrolled protocol: %s", req.Proto)
					}
					hits.Add(1)
					w.WriteHeader(http.StatusNoContent)
				}))
				if secure {
					server.EnableHTTP2 = true
					server.StartTLS()
				} else {
					server.Start()
				}
				defer server.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				ctx = memory.WithConsentDestination(memory.WithRunReads(ctx), func(ctx context.Context, _ memory.GenerationDispatch) error { return memory.ValidateRunReads(ctx) })
				v := memory.Memory{UpdatedAt: time.Now(), AuthorizationVersion: 1, ConsentIdentity: "synthetic"}
				reader := &consentTransportReader{version: v}
				memory.TrackVersionedRead(ctx, reader, memory.DetailRequest{}, v, nil)
				endpoint, _ := url.Parse(server.URL)
				transport := guardedModelTransport{endpoint: endpoint, model: "fixture", dial: func(ctx context.Context, network, address string) (net.Conn, error) {
					conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
					if !secure && revoke {
						reader.revoked.Store(true)
					}
					return conn, err
				}}
				if secure {
					transport.tlsConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
					transport.tlsConfig.VerifyConnection = func(tls.ConnectionState) error {
						if revoke {
							reader.revoked.Store(true)
						}
						return nil
					}
				}
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/chat/completions", strings.NewReader(`{"model":"fixture","messages":[{"content":"synthetic fact"}]}`))
				res, err := transport.RoundTrip(req)
				if res != nil {
					_ = res.Body.Close()
				}
				if revoke && (!errors.Is(err, memory.ErrReadChanged) || hits.Load() != 0) || !revoke && (err != nil || hits.Load() != 1) {
					t.Fatalf("requests=%d err=%v", hits.Load(), err)
				}
				t.Logf("physical HTTP requests=%d", hits.Load())
			})
		}
	}
}

func TestValidateSendCallIDsRequiresUniqueIdentity(t *testing.T) {
	call := func(id string) *schema.Message {
		return schema.AssistantMessage("", []schema.ToolCall{{ID: id, Function: schema.FunctionCall{Name: "qq_send_msg"}}})
	}
	for _, tc := range []struct {
		name     string
		messages []*schema.Message
		accept   bool
	}{
		{"distinct", []*schema.Message{call("first"), call("second")}, true},
		{"missing", []*schema.Message{call("")}, false},
		{"ambiguous", []*schema.Message{call("same"), call("same")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateSendCallIDs(tc.messages); (err == nil) != tc.accept {
				t.Fatalf("call identity validation: %v", err)
			}
		})
	}
}

// TestRunExportsOTLPContent verifies model and Guard observations on the wire.
func TestRunExportsOTLPContent(t *testing.T) {
	const question = "田中花子今天在做什么？ Authorization: Bearer example-question"
	argument := strings.Repeat("查询田中花子", 700) + "参数末尾"
	answer := strings.Repeat("田中花子正在练琴。", 450) + " Cookie: example-answer"
	const private = "opaque-test-credential"
	for _, tc := range []struct {
		name                     string
		sensitive, protectResult bool
	}{
		{name: "ordinary"}, {name: "credentials", sensitive: true}, {name: "protected memory", protectResult: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(observability.WithContentState(context.Background()), 5*time.Second)
			defer cancel()
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			oldProvider, oldPropagator, oldContent := otel.GetTracerProvider(), otel.GetTextMapPropagator(), observability.ContentEnabled()
			t.Cleanup(func() {
				otel.SetTracerProvider(oldProvider)
				otel.SetTextMapPropagator(oldPropagator)
				_, _ = observability.Setup(context.Background(), observability.Config{ExportRawContent: oldContent}, logger)
			})
			payloads := make(chan *collectortrace.ExportTraceServiceRequest, 8)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/public/otel/v1/traces" {
					reader, err := gzip.NewReader(r.Body)
					if err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					defer reader.Close()
					b, err := io.ReadAll(reader)
					if err != nil {
						t.Error(err)
						return
					}
					payload := new(collectortrace.ExportTraceServiceRequest)
					if err = proto.Unmarshal(b, payload); err != nil {
						t.Error(err)
						return
					}
					payloads <- payload
					w.Header().Set("Content-Type", "application/x-protobuf")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Error(err)
					return
				}
				if calls.Add(1) == 1 {
					args, _ := json.Marshal(map[string]string{"query": argument})
					fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call_fixture","type":"function","function":{"name":"lookup","arguments":%q}}]},"finish_reason":"tool_calls"}]}`, args)
					return
				}
				text := answer
				if tc.sensitive {
					text = private
				}
				fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, text)
			}))
			defer server.Close()
			t.Setenv("OTEL_EXPORTER_OTLP_TRACES_COMPRESSION", "none")
			t.Setenv("OTEL_SPAN_ATTRIBUTE_VALUE_LENGTH_LIMIT", "256")
			telemetry, err := observability.Setup(ctx, observability.Config{BaseURL: server.URL, Dashboard: true, ExportRawContent: true, PublicKey: "fixture-public", SecretKey: "fixture-secret"}, logger)
			if err != nil {
				t.Fatal(err)
			}
			defer telemetry.Shutdown(ctx)
			cbConfig := LangfuseConfig{BaseURL: server.URL, PublicKey: "fixture-public", SecretKey: "fixture-secret"}
			raw, err := NewLangfuseHandler(ctx, telemetry.Provider, cbConfig)
			if err != nil {
				t.Fatal(err)
			}
			cbConfig.RedactContent = true
			redacted, err := NewLangfuseHandler(ctx, telemetry.Provider, cbConfig)
			if err != nil {
				t.Fatal(err)
			}
			desc := pc.ToolDescriptor{ID: "lookup", Description: "fixture lookup", Sensitive: tc.sensitive, ReadOnly: true}
			runtime, err := NewRuntime(ctx, Config{BaseURL: server.URL, APIKey: "fixture-model-key", Model: "fixture-model", Handlers: []callbacks.Handler{raw}, SensitiveHandlers: []callbacks.Handler{redacted}, Tools: func(context.Context, contracts.Request) []tool.BaseTool {
				invoke := pluginsapp.Guard(pluginsapp.Scope{}, desc, func(ctx context.Context, _ string) (string, error) {
					if tc.protectResult {
						observability.SuppressContent(ctx)
					}
					if tc.sensitive {
						return private, nil
					}
					return answer, nil
				})
				return einoTools.ToBaseTools([]pc.RegisteredTool{{Descriptor: desc, Invoke: invoke}})
			}})
			if err != nil {
				t.Fatal(err)
			}
			req := testRequest()
			req.Messages = []contracts.Message{{Role: "user", Content: question}}
			req.AllowMemoryRead = true
			const in, out = "langfuse.observation.input", "langfuse.observation.output"
			runCtx, span := telemetry.Provider.Tracer("test").Start(ctx, "nagi.agent.run")
			observability.RecordObservationSecure(runCtx, span, in, req.Messages)
			result, err := runtime.Run(runCtx, req)
			if err != nil {
				span.End()
				t.Fatal(err)
			}
			observability.RecordObservationSecure(runCtx, span, out, result.Text)
			span.End()
			for _, handler := range []*LangfuseHandler{raw, redacted} {
				if err := handler.Shutdown(ctx); err != nil {
					t.Fatal(err)
				}
			}
			seen := map[string][]map[string]string{}
			for len(payloads) > 0 {
				for _, resource := range (<-payloads).GetResourceSpans() {
					for _, scope := range resource.GetScopeSpans() {
						for _, span := range scope.GetSpans() {
							if strings.Contains(span.String(), private) {
								t.Errorf("protected text in exported %s span", span.GetName())
							}
							attrs := map[string]string{}
							for _, attr := range span.GetAttributes() {
								attrs[attr.GetKey()] = attr.GetValue().GetStringValue()
							}
							name := span.GetName()
							if attrs["langfuse.observation.type"] == "generation" {
								name = "nagi.generation"
							}
							seen[name] = append(seen[name], attrs)
						}
					}
				}
			}
			check := func(name, key, want string) {
				t.Helper()
				for _, attrs := range seen[name] {
					if json.Valid([]byte(attrs[key])) && strings.Contains(attrs[key], want) {
						return
					}
				}
				t.Errorf("%s %s missing %d bytes (span count %d)", name, key, len(want), len(seen[name]))
			}
			if tc.sensitive {
				check("nagi.agent.run", in, question)
				check("nagi.generation", in, question)
				check("nagi.agent.run", out, redactedValue)
				check("nagi.generation", in, redactedValue)
				check("nagi.generation", out, redactedValue)
				check("nagi.tool", out, redactedValue)
				return
			}
			check("nagi.agent.run", in, question)
			check("nagi.agent.run", out, answer)
			check("nagi.generation", in, question)
			check("nagi.generation", in, answer)
			check("nagi.generation", out, answer)
			check("nagi.tool", in, argument)
			check("nagi.tool", out, answer)
		})
	}
}

func TestMergedInputGenerationRechecksPolicyAfterDial(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	var revoked atomic.Bool
	ctx := intentcontracts.WithReplyInputDisclosure(t.Context(), func(_ context.Context, write func() error) error {
		if revoked.Load() {
			return intentcontracts.ErrReplyInputPolicyChanged
		}
		return write()
	})
	transport := consentAwareModelTransport{ordinary: http.DefaultTransport, derived: guardedModelTransport{
		endpoint: endpoint, model: "fixture", dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, address)
			revoked.Store(true)
			return c, err
		},
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/chat/completions", strings.NewReader(`{"model":"fixture","messages":[{"content":"authorized before dialing"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = transport.RoundTrip(req)
	if !errors.Is(err, intentcontracts.ErrReplyInputPolicyChanged) || hits.Load() != 0 {
		t.Fatalf("request reached upstream after revocation: hits=%d err=%v", hits.Load(), err)
	}
}

func TestGenerationDiscardsInvalidSubjectEvidenceAtFirstWrite(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	runtime, err := NewRuntime(t.Context(), Config{BaseURL: server.URL, Model: "fixture", APIKey: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := intentcontracts.WithReplyInputDisclosure(t.Context(), func(context.Context, func() error) error {
		return intentcontracts.ErrReplyInputPolicyChanged
	})
	_, err = runtime.Run(ctx, contracts.Request{PlainReply: true, Messages: []contracts.Message{
		{Role: "system", Content: "虚构主体资料"},
		{Role: "user", Content: "你知道她喜欢什么吗？"},
	}})
	if !errors.Is(err, intentcontracts.ErrReplyInputPolicyChanged) || calls.Load() != 0 {
		t.Fatalf("generation accepted withdrawn proof: err=%v upstream calls=%d", err, calls.Load())
	}
}

type draftModel struct {
	*fakeModel
	unsupported bool
}

func (f draftModel) Stream(context.Context, []*schema.Message, ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	if f.unsupported {
		return nil, errors.New("stream not supported")
	}
	return schema.StreamReaderFromArray([]*schema.Message{
		{Role: schema.Assistant, ReasoningContent: "hidden"},
		{Role: schema.Assistant, Content: "收到"},
		{Role: schema.Assistant, Content: "了", ResponseMeta: &schema.ResponseMeta{FinishReason: "stop"}},
	}), nil
}

func TestPrivateDraft(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		f := draftModel{fakeModel: &fakeModel{replies: []*schema.Message{{Role: schema.Assistant, Content: "收到这条"}}}}
		if fallback {
			f.unsupported = true
		}
		req := testRequest()
		var text string
		req.OnDraft = func(s string) { text += s }
		r := newRuntimeWithModel(Config{Model: "test", Timeout: time.Second}, f)
		result, err := r.Run(context.Background(), req)
		if fallback {
			if err != nil || result.Text != "收到这条" || text != "" || f.calls != 1 {
				t.Fatalf("fallback: %v %q %d", err, text, f.calls)
			}
			continue
		}
		if err != nil || text != "收到了" || result.Text != text || f.calls != 0 {
			t.Fatalf("stream: %v %q %+v", err, text, result)
		}
	}
}

func TestReadToolsAbsentAllowsDirectedStreamOnly(t *testing.T) {
	for _, optional := range []bool{false, true} {
		model := draftModel{fakeModel: &fakeModel{replies: []*schema.Message{{Role: schema.Assistant, Content: "完整答复"}}}}
		req := testRequest()
		req.Kind = "group"
		req.ResourceToolsOnly = true
		req.Proactive = optional
		var text string
		req.OnText = func(s string) error { text += s; return nil }
		run := newRuntimeWithModel(Config{Model: "test", Timeout: time.Second}, model)
		out, err := run.Run(t.Context(), req)
		if err != nil || optional && (text != "" || out.Text != "完整答复") || !optional && (text != "收到了" || out.Text != text) {
			t.Fatalf("optional=%v text=%q reply=%q err=%v", optional, text, out.Text, err)
		}
	}
}

type textOnlyModel struct {
	*fakeModel
	instruction string
}

func (m *textOnlyModel) Generate(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	m.instruction = messages[0].Content
	return m.fakeModel.Generate(ctx, messages, opts...)
}

func TestResourceRequestOnTextOnlyModel(t *testing.T) {
	m := &textOnlyModel{fakeModel: &fakeModel{replies: []*schema.Message{{Role: schema.Assistant, Content: "无法核实。"}}}}
	req := testRequest()
	req.Kind = "group"
	req.ResourceToolsOnly, req.CapabilitiesKnown, req.ModelTools = true, true, false
	r := newRuntimeWithModel(Config{Model: "test", Timeout: time.Second, Tools: func(context.Context, contracts.Request) []tool.BaseTool {
		t.Fatal("tool resolver used for text model")
		return nil
	}}, m)
	out, err := r.Run(t.Context(), req)
	if err != nil || out.ToolsExposed != 0 || m.calls != 1 || !strings.Contains(m.instruction, "没有可调用的检索工具") || req.Messages[0].Content != "你是助手" {
		t.Fatalf("calls=%d instruction=%q err=%v", m.calls, m.instruction, err)
	}
}

type searchAnswerModel struct {
	fakeModel
	hasTools bool
	evidence string
}

func (m *searchAnswerModel) Generate(ctx context.Context, messages []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	m.hasTools = len(model.GetCommonOptions(nil, opts...).Tools) > 0
	m.evidence = messages[len(messages)-2].Content
	return m.fakeModel.Generate(ctx, messages, opts...)
}

func TestPublicSearchUsesOnlyOneRemoteGeneration(t *testing.T) {
	for _, result := range []string{"verified", "error: denied"} {
		t.Run(result, func(t *testing.T) {
			req := testRequest()
			req.Kind = "group"
			req.PublicSearchQuery = "Linux 官方 最新版本"
			req.CapabilitiesKnown = true
			req.ResourceToolsOnly = true
			calls := 0
			arguments := ""
			cfg := Config{Timeout: time.Second, MaxSteps: 8, Tools: func(context.Context, contracts.Request) []tool.BaseTool {
				return einoTools.ToBaseTools([]pc.RegisteredTool{{Descriptor: pc.ToolDescriptor{ID: "web.search", Description: "public", ReadOnly: true, Parameters: map[string]pc.Parameter{"query": {Type: "string", Required: true}}}, Invoke: func(_ context.Context, args string) (string, error) {
					calls++
					arguments = args
					return result, nil
				}}})
			}}
			remote := &searchAnswerModel{}
			remote.replies = []*schema.Message{{Role: schema.Assistant, Content: "done"}}
			answer, err := newRuntimeWithModel(cfg, remote).Run(t.Context(), req)
			if err != nil || answer.Text != "done" || calls != 1 || arguments != `{"query":"Linux 官方 最新版本"}` || remote.calls != 1 || remote.hasTools || !strings.Contains(remote.evidence, "公开检索结果") || (result == "verified") != strings.Contains(remote.evidence, "verified") {
				t.Fatalf("err=%v text=%q calls=%d args=%q remote=%d tools=%v role=%s", err, answer.Text, calls, arguments, remote.calls, remote.hasTools, remote.evidence)
			}
		})
	}
}

func TestGroupSearchRemovesUsedPublicTool(t *testing.T) {
	req := testRequest()
	req.Kind = "group"
	req.ResourceToolsOnly = true
	cfg := Config{Timeout: time.Second, MaxSteps: 4, Tools: func(context.Context, contracts.Request) []tool.BaseTool {
		return einoTools.ToBaseTools([]pc.RegisteredTool{{Descriptor: pc.ToolDescriptor{ID: "web.search", Description: "public", ReadOnly: true}, Invoke: func(context.Context, string) (string, error) { return "web evidence", nil }}})
	}}
	remote := &searchAnswerModel{}
	remote.replies = []*schema.Message{schema.AssistantMessage("", []schema.ToolCall{{ID: "one", Type: "function", Function: schema.FunctionCall{Name: "web_search", Arguments: "{}"}}}), {Role: schema.Assistant, Content: "done"}}
	answer, err := newRuntimeWithModel(cfg, remote).Run(t.Context(), req)
	if err != nil || answer.Text != "done" || remote.calls != 2 || remote.hasTools {
		t.Fatalf("err=%v text=%q calls=%d tools=%v", err, answer.Text, remote.calls, remote.hasTools)
	}
}

func TestStreamWithoutPlainEffortUsesDefaultReasoning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream bool
			Effort string `json:"reasoning_effort"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body.Stream || body.Effort != "high" {
			t.Errorf("unexpected streaming profile: %+v (%v)", body, err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"run\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	runtime, err := NewRuntime(t.Context(), Config{BaseURL: server.URL, APIKey: "fixture", Model: "fixture", Thinking: true, ReasoningEffort: "high", PlainReplyReasoningEffort: "no_think"})
	if err != nil {
		t.Fatal(err)
	}
	req := contracts.Request{ResourceToolsOnly: true, OnText: func(string) error { return nil }, Messages: []contracts.Message{{Role: "system", Content: "test"}, {Role: "user", Content: "查一下"}}}
	result, err := runtime.Run(t.Context(), req)
	if err != nil || result.Text != "ok" {
		t.Fatalf("fallback stream: %q, %v", result.Text, err)
	}
}
