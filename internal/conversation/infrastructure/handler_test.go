// Tests for the AI ingress handler's privacy and routing behavior.
// AI 入站处理器隐私与路由行为的测试。
package infrastructure

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

// discardLogger drops log output in tests.
// discardLogger 在测试中丢弃日志输出。
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// fakeAuthorizer resolves policies from a map and records calls.
// fakeAuthorizer 从映射解析策略并记录调用。
type fakeAuthorizer struct {
	policies map[string]scopedomain.Policy
	resolves int
}

func (f *fakeAuthorizer) Resolve(_ context.Context, botID int64, t scopedomain.ScopeType, id int64) (scopedomain.Policy, error) {
	f.resolves++
	return f.policies[scopedomainScopeKey(botID, string(t), id)], nil
}

// scopedomainScopeKey is a test-only policy key helper.
// scopedomainScopeKey 是仅用于测试的策略键。
func scopedomainScopeKey(botID int64, typ string, id int64) string {
	return itoa(botID) + ":" + typ + ":" + itoa(id)
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// fakeIngestor records ingest inputs.
// fakeIngestor 记录入库输入。
type fakeIngestor struct {
	inputs []domain.IngestInput
}

func (f *fakeIngestor) Ingest(_ context.Context, in domain.IngestInput) (domain.IngestResult, error) {
	f.inputs = append(f.inputs, in)
	return domain.IngestResult{ConversationID: "c1", MessageID: 1, JobID: 1}, nil
}

func groupEvent(senderID obdomain.UserID, selfID obdomain.BotID) obdomain.Event {
	return obdomain.Event{
		Post:       obdomain.PostMessage,
		Type:       obdomain.TypeGroup,
		SelfID:     selfID,
		GroupID:    700,
		MessageID:  5001,
		UserID:     senderID,
		Sender:     obdomain.Sender{ID: senderID},
		RawMessage: "你好",
	}
}

func newTestIngress(t *testing.T, auth *fakeAuthorizer, ingest *fakeIngestor) *Ingress {
	t.Helper()
	h, err := NewIngress(ingest, auth, observability.NewIdentities("0123456789abcdef0123456789abcdef", false), discardLogger())
	if err != nil {
		t.Fatalf("new ingress: %v", err)
	}
	return h
}

// recordingProvider installs a span recorder for the duration of one test.
// recordingProvider 在单个测试期间安装 span 记录器。
func recordingProvider(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})
	return recorder
}

// TestIngressSkipsOwnMessages verifies that events from the bot itself never
// reach scope resolution or ingest.
// TestIngressSkipsOwnMessages 验证机器人自身事件不会进入作用域解析或入库。
func TestIngressSkipsOwnMessages(t *testing.T) {
	auth := &fakeAuthorizer{policies: map[string]scopedomain.Policy{}}
	ingest := &fakeIngestor{}
	h := newTestIngress(t, auth, ingest)

	event := groupEvent(100, 100)
	event.Sender = obdomain.Sender{}
	if err := h.Handle(context.Background(), 100, event); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if auth.resolves != 0 || len(ingest.inputs) != 0 {
		t.Fatalf("own message must be skipped: resolves=%d ingests=%d", auth.resolves, len(ingest.inputs))
	}
}

// TestIngressDropsUnauthorizedContent verifies that disabled scopes are neither
// resolved into ingest nor persisted (privacy red line).
// TestIngressDropsUnauthorizedContent 验证未启用的作用域不进入入库（隐私红线）。
func TestIngressDropsUnauthorizedContent(t *testing.T) {
	recorder := recordingProvider(t)
	auth := &fakeAuthorizer{policies: map[string]scopedomain.Policy{
		scopedomainScopeKey(100, "group", 700): {Enabled: false},
	}}
	ingest := &fakeIngestor{}
	h := newTestIngress(t, auth, ingest)

	if err := h.Handle(context.Background(), 100, groupEvent(200, 100)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if len(recorder.Started()) != 0 || len(ingest.inputs) != 0 {
		t.Fatalf("unauthorized event created %d spans and %d ingests", len(recorder.Started()), len(ingest.inputs))
	}
}

func TestIngressObservationContentGate(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		raw, store, suppressed bool
		want                   string
	}{
		{name: "authorized", raw: true, store: true, want: "你好"},
		{name: "no storage consent", raw: true},
		{name: "raw disabled", store: true},
		{name: "content suppressed", raw: true, store: true, suppressed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := recordingProvider(t)
			_, err := observability.Setup(context.Background(), observability.Config{ExportRawContent: tc.raw}, discardLogger())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = observability.Setup(context.Background(), observability.Config{}, discardLogger()) })
			auth := &fakeAuthorizer{policies: map[string]scopedomain.Policy{
				scopedomainScopeKey(100, "group", 700): {Enabled: true, StoreMessages: tc.store},
			}}
			h := newTestIngress(t, auth, &fakeIngestor{})
			h.identities = observability.ContentIdentities()
			ctx := observability.WithContentState(context.Background())
			if tc.suppressed {
				observability.SuppressContent(ctx)
			}
			event := groupEvent(200, 100)
			event.Segments = []obdomain.Segment{obdomain.Text("你好")}
			event.RawMessage = "unexpected fallback"
			if err := h.Handle(ctx, 100, event); err != nil {
				t.Fatal(err)
			}
			for _, span := range recorder.Ended() {
				if span.Name() != "nagi.message.receive" {
					continue
				}
				var user, content string
				for _, kv := range span.Attributes() {
					switch kv.Key {
					case observability.UserIDKey:
						user = kv.Value.AsString()
					case "langfuse.trace.input":
						var msg struct{ Content string }
						if err := json.Unmarshal([]byte(kv.Value.AsString()), &msg); err != nil {
							t.Fatal(err)
						}
						content = msg.Content
					}
				}
				if content != tc.want || (user != "") != (tc.want != "") {
					t.Fatalf("invalid trace input or user: %q %q", content, user)
				}
				for _, kv := range span.Attributes() {
					if kv.Key != "langfuse.observation.input" {
						continue
					}
					var input struct {
						Text     string
						Redacted bool
					}
					if err := json.Unmarshal([]byte(kv.Value.AsString()), &input); err != nil || input.Text != tc.want || input.Redacted != (!tc.raw || tc.suppressed) {
						t.Fatalf("unexpected receive input %s: %v", kv.Value.AsString(), err)
					}
					return
				}
			}
			t.Fatal("receive input missing")
		})
	}
}

// TestIngressIgnoresEventsWithoutAccount verifies the handler is inert when the
// dispatcher could not resolve an account.
// TestIngressIgnoresEventsWithoutAccount 验证无法解析账号时处理器不动作。
func TestIngressIgnoresEventsWithoutAccount(t *testing.T) {
	auth := &fakeAuthorizer{policies: map[string]scopedomain.Policy{}}
	ingest := &fakeIngestor{}
	h := newTestIngress(t, auth, ingest)

	if err := h.Handle(context.Background(), 0, groupEvent(200, 0)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if auth.resolves != 0 || len(ingest.inputs) != 0 {
		t.Fatal("unknown self id must short-circuit")
	}
}

// TestIngressIngestsAuthorizedGroupMessage verifies kind, target and text mapping
// for an enabled scope with storage consent.
// TestIngressIngestsAuthorizedGroupMessage 验证已授权作用域的类型、目标与文本映射。
func TestIngressIngestsAuthorizedGroupMessage(t *testing.T) {
	auth := &fakeAuthorizer{policies: map[string]scopedomain.Policy{
		scopedomainScopeKey(100, "group", 700): {Enabled: true, StoreMessages: true},
	}}
	ingest := &fakeIngestor{}
	h := newTestIngress(t, auth, ingest)

	event := groupEvent(200, 100)
	event.Sender = obdomain.Sender{}
	if !h.Match(event) {
		t.Fatal("message event should match")
	}
	if err := h.Handle(context.Background(), 100, event); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if len(ingest.inputs) != 1 {
		t.Fatalf("expected one ingest, got %d", len(ingest.inputs))
	}
	in := ingest.inputs[0]
	if in.BotID != 100 || in.Kind != domain.KindGroup || in.TargetID != 700 ||
		in.SenderID != 200 || in.PlatformMessageID != 5001 || in.Text != "你好" {
		t.Fatalf("ingest input = %+v", in)
	}
}

// TestIngressPersistsTraceContext verifies that an authorized message stores a
// usable W3C context for the worker and that the root span carries session and
// user attributes. Unauthorized content must store nothing.
// TestIngressPersistsTraceContext 验证已授权消息为工作器保存可用的 W3C 上下文，
// 且根 span 携带会话与用户属性；未授权内容不得写入任何上下文。
func TestIngressPersistsTraceContext(t *testing.T) {
	recorder := recordingProvider(t)
	auth := &fakeAuthorizer{policies: map[string]scopedomain.Policy{
		scopedomainScopeKey(100, "group", 700): {Enabled: true, StoreMessages: true},
	}}
	ingest := &fakeIngestor{}
	h := newTestIngress(t, auth, ingest)

	if err := h.Handle(context.Background(), 100, groupEvent(200, 100)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	in := ingest.inputs[0]
	stored := observability.TraceContext{TraceParent: in.TraceParent, TraceState: in.TraceState}
	if !stored.Valid() {
		t.Fatalf("ingest must persist a valid traceparent, got %+v", in)
	}

	var root, producer sdktrace.ReadOnlySpan
	for _, span := range recorder.Ended() {
		switch span.Name() {
		case "nagi.message.receive":
			root = span
		case "nagi.message.persist":
			producer = span
		}
	}
	if root == nil || producer == nil {
		t.Fatal("receive or persist span missing")
	}
	restored := trace.SpanContextFromContext(stored.Restore(context.Background()))
	if restored.TraceID() != root.SpanContext().TraceID() || restored.SpanID() != producer.SpanContext().SpanID() ||
		!producer.Parent().Equal(root.SpanContext()) || producer.SpanKind() != trace.SpanKindProducer {
		t.Fatalf("persisted parent = %v; want producer %v beneath receive %v", restored, producer.SpanContext(), root.SpanContext())
	}
	attrs := map[string]string{}
	for _, kv := range root.Attributes() {
		attrs[string(kv.Key)] = kv.Value.Emit()
	}
	if attrs[observability.SessionIDKey] != "c1" {
		t.Fatalf("session attribute = %q", attrs[observability.SessionIDKey])
	}
	if attrs[observability.TraceNameKey] != "nagi.message.receive" {
		t.Fatalf("trace name = %q", attrs[observability.TraceNameKey])
	}
	if attrs[observability.UserIDKey] == "" {
		t.Fatal("user attribute must be set when a secret is configured")
	}
	if attrs[observability.BotIDHashKey] == "" {
		t.Fatal("bot id hash attribute must be set when a secret is configured")
	}

	// Child spans must carry the identity known before persistence; the session
	// id only exists afterwards and legitimately stays on the root.
	// 子 span 必须携带落库前已知的身份；会话 ID 之后才存在，只留在根 span 上。
	childAttrs := map[string]string{}
	for _, span := range recorder.Ended() {
		if span.Name() != "nagi.message.persist" {
			continue
		}
		for _, kv := range span.Attributes() {
			childAttrs[string(kv.Key)] = kv.Value.AsString()
		}
	}
	if childAttrs[observability.UserIDKey] == "" || childAttrs[observability.BotIDHashKey] == "" {
		t.Fatalf("persist span missing identity attributes: %v", childAttrs)
	}
	if _, ok := childAttrs[observability.SessionIDKey]; ok {
		t.Fatalf("session id must only be set after persistence: %v", childAttrs)
	}
}

// TestIngressExportsRawQQIdentifiers verifies raw mode writes the real sender,
// account and target numbers instead of pseudonyms.
// TestIngressExportsRawQQIdentifiers 验证原始模式写出真实的发送者、账号与目标号码，
// 而不是假名。
func TestIngressExportsRawQQIdentifiers(t *testing.T) {
	recorder := recordingProvider(t)
	auth := &fakeAuthorizer{policies: map[string]scopedomain.Policy{
		scopedomainScopeKey(100, "group", 700): {Enabled: true, StoreMessages: true},
	}}
	h, err := NewIngress(&fakeIngestor{}, auth, observability.NewIdentities("", true), discardLogger())
	if err != nil {
		t.Fatalf("new ingress: %v", err)
	}
	if err := h.Handle(context.Background(), 100, groupEvent(200, 100)); err != nil {
		t.Fatalf("handle: %v", err)
	}

	attrs := map[string]string{}
	for _, span := range recorder.Ended() {
		if span.Name() != "nagi.message.receive" {
			continue
		}
		for _, kv := range span.Attributes() {
			attrs[string(kv.Key)] = kv.Value.AsString()
		}
	}
	for key, want := range map[string]string{
		observability.UserIDKey:   "200",
		observability.BotIDKey:    "100",
		observability.TargetIDKey: "700",
		observability.SenderIDKey: "200",
	} {
		if attrs[key] != want {
			t.Fatalf("%s = %q, want %q", key, attrs[key], want)
		}
	}
	if _, ok := attrs[observability.BotIDHashKey]; ok {
		t.Fatal("raw mode must not also write the hash attribute")
	}
}

func TestIngressMarksDirectTextsWithoutTreatingQuotesAsIndependent(t *testing.T) {
	auth := &fakeAuthorizer{policies: map[string]scopedomain.Policy{
		"99:group:700": {Enabled: true, StoreMessages: true},
	}}
	ingest := &fakeIngestor{}
	h := newTestIngress(t, auth, ingest)
	h.SetNameCallMatcher(func(_ int64, text string) bool { return strings.HasPrefix(strings.ToLower(text), "nagi") })
	for _, tc := range []struct {
		text   string
		prefix []obdomain.Segment
		want   bool
	}{
		{"nagi你会吃饭嘛", nil, true},
		{"nagi 你知道原神吗", nil, true},
		{"nagi 介绍一下原神", nil, true},
		{"nagi 你知道原神吗", []obdomain.Segment{obdomain.Reply(10)}, false},
		{"大家知道 Nagi 吗？", nil, false},
		{"你知道原神吗", []obdomain.Segment{{Type: obdomain.SegAt, Data: map[string]string{"qq": "99"}}}, true},
	} {
		event := groupEvent(42, 99)
		event.Segments = append(tc.prefix, obdomain.Text(tc.text))
		if err := h.Handle(t.Context(), 99, event); err != nil {
			t.Fatal(err)
		}
		if got := ingest.inputs[len(ingest.inputs)-1].DirectText; got != tc.want {
			t.Fatalf("text=%q, addressed question=%t, want %t", tc.text, got, tc.want)
		}
	}
}
