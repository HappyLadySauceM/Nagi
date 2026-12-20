// Tests for the no-credential fallback.
// 观测无凭据回退的测试。
package observability

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestSetupWithoutCredentialsIsNoop verifies that missing credentials keep the
// no-op tracer provider and never fail the app.
// TestSetupWithoutCredentialsIsNoop 验证缺少凭据时保持 no-op tracer provider
// 且不会导致应用失败。
func TestSetupWithoutCredentialsIsNoop(t *testing.T) {
	telemetry, err := Setup(context.Background(), Config{}, testLogger())
	if err != nil {
		t.Fatalf("setup without credentials should not fail: %v", err)
	}
	if telemetry.Provider != nil {
		t.Fatal("missing credentials must leave the provider nil")
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("noop shutdown: %v", err)
	}
}

// TestSetupRequiresLogger verifies dependency validation.
// TestSetupRequiresLogger 验证依赖校验。
func TestSetupRequiresLogger(t *testing.T) {
	if _, err := Setup(context.Background(), Config{}, nil); err == nil {
		t.Fatal("expected error for nil logger")
	}
}

// TestRecordContentRespectsExportSwitch verifies that message bodies only reach
// spans when export-raw-content is enabled.
// TestRecordContentRespectsExportSwitch 验证只有开启正文导出时消息正文才会进入 span。
func TestRecordContentRespectsExportSwitch(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	_, span := provider.Tracer("test").Start(context.Background(), "record")

	exportRawContent.Store(false)
	RecordContent(span, "gen_ai.prompt", "不会导出")
	exportRawContent.Store(true)
	RecordContent(span, "gen_ai.completion", "会导出")
	span.End()

	ended := recorder.Ended()
	if len(ended) != 1 {
		t.Fatalf("ended spans = %d", len(ended))
	}
	attrs := ended[0].Attributes()
	if len(attrs) != 1 || string(attrs[0].Key) != "gen_ai.completion" {
		t.Fatalf("attributes = %v", attrs)
	}
}

// TestRecordObservationWritesValidJSON verifies the payload Langfuse renders is
// a JSON document, and that an oversized payload becomes a truncated marker
// instead of invalid JSON.
// TestRecordObservationWritesValidJSON 验证 Langfuse 渲染的载荷是合法 JSON，
// 且超限载荷改为截断标记而不是非法 JSON。
func TestRecordObservationWritesValidJSON(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	_, span := provider.Tracer("test").Start(context.Background(), "observation")

	exportRawContent.Store(true)
	RecordObservation(span, "langfuse.observation.input", map[string]any{"text": "你好"})
	RecordObservation(span, "langfuse.observation.output", map[string]any{
		"text": strings.Repeat("长", maxContentRunes),
	})
	span.End()

	attrs := map[string]string{}
	for _, kv := range recorder.Ended()[0].Attributes() {
		attrs[string(kv.Key)] = kv.Value.AsString()
	}
	for _, key := range []string{"langfuse.observation.input", "langfuse.observation.output"} {
		if !json.Valid([]byte(attrs[key])) {
			t.Fatalf("%s is not valid JSON: %q", key, attrs[key])
		}
	}
	if !strings.Contains(attrs["langfuse.observation.input"], "你好") {
		t.Fatalf("input payload = %q", attrs["langfuse.observation.input"])
	}
	if !strings.Contains(attrs["langfuse.observation.output"], `"truncated":true`) {
		t.Fatalf("oversized output payload = %q", attrs["langfuse.observation.output"])
	}
}

// TestRecordObservationRedactsWithoutContentExport verifies that disabling content
// export keeps a placeholder instead of leaving the observation undefined.
// TestRecordObservationRedactsWithoutContentExport 验证关闭正文导出时写入占位值，
// 而不是让观测内容保持 undefined。
func TestRecordObservationRedactsWithoutContentExport(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	_, span := provider.Tracer("test").Start(context.Background(), "observation")

	exportRawContent.Store(false)
	RecordObservation(span, "langfuse.observation.input", map[string]any{"text": "不应导出"})
	span.End()

	attrs := recorder.Ended()[0].Attributes()
	if len(attrs) != 1 || attrs[0].Value.AsString() != `{"redacted":true}` {
		t.Fatalf("attributes = %v", attrs)
	}
}

func TestMetadataOnlyExportsSafeOTLP(t *testing.T) {
	previousProvider, previousPropagator, previousContent := otel.GetTracerProvider(), otel.GetTextMapPropagator(), ContentEnabled()
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		otel.SetTextMapPropagator(previousPropagator)
		exportRawContent.Store(previousContent)
	})
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "http/json")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_COMPRESSION", "none")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "x-legacy-header=private-header")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "private.resource=private-resource")
	requests := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/public/otel/v1/traces" {
			t.Errorf("unexpected OTLP request %s %s", r.Method, r.URL.Path)
		}
		if username, password, ok := r.BasicAuth(); !ok || username != "fixture-public" || password != "fixture-secret" {
			t.Error("expected dashboard Basic authentication")
		}
		if r.Header.Get("x-langfuse-ingestion-version") != "4" {
			t.Error("expected v4 ingestion")
		}
		if r.Header.Get("x-legacy-header") != "" {
			t.Error("unexpected legacy OTLP header")
		}
		payload, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		select {
		case requests <- string(payload):
		default:
			t.Error("unexpected additional OTLP request")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}))
	defer server.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "https://"+strings.TrimPrefix(server.URL, "http://")+"/wrong")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_INSECURE", "false")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	telemetry, err := Setup(ctx, Config{BaseURL: server.URL, PublicKey: "fixture-public", SecretKey: "fixture-secret",
		MetadataOnly: true, ExportRawContent: true, Environment: "test-console"}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer telemetry.Shutdown(ctx)
	if ContentEnabled() {
		t.Fatal("dashboard exporter must disable raw capture")
	}
	tracer := telemetry.Provider.Tracer("private-scope", trace.WithInstrumentationAttributes(attribute.String("private.scope", "private-scope-attribute")))
	parent, startup := tracer.Start(ctx, "nagi.startup")
	_, span := tracer.Start(parent, "tool-private-name", trace.WithAttributes(
		attribute.String("langfuse.observation.type", "generation"),
		attribute.String("langfuse.observation.input", "private-prompt"),
		attribute.String("langfuse.observation.output", "private-reply"),
		attribute.String("nagi.tool.arguments", "private-arguments"),
		attribute.String("langfuse.observation.model.name", "private-model-name"),
		attribute.String(UserIDKey, "private-qq-number"),
		attribute.String(SessionIDKey, "private-session-id"),
		attribute.String(TraceNameKey, "private-trace-name"),
		attribute.Int("gen_ai.usage.input_tokens", 13),
		attribute.String("gen_ai.usage.output_tokens", "private-fake-count"),
	))
	span.RecordError(errors.New("private-error"))
	span.AddEvent("private-event", trace.WithAttributes(attribute.String("user", "private-event-data")))
	span.AddLink(trace.Link{SpanContext: startup.SpanContext(), Attributes: []attribute.KeyValue{attribute.String("user", "private-link-data")}})
	span.SetStatus(codes.Error, "private-status-message")
	span.End()
	_, unknown := tracer.Start(parent, "private-other-name", trace.WithAttributes(attribute.String("langfuse.observation.type", "private-type")))
	unknown.End()
	_, capture := tracer.Start(parent, RelationShadowCaptureSpan, trace.WithAttributes(
		attribute.String("nagi.relation_shadow.result", "captured"),
		attribute.Int("nagi.relation_shadow.message_count", 2),
		attribute.Int64Slice("nagi.relation_shadow.offset_ms", []int64{-234, 0}),
		attribute.String("langfuse.observation.input", "private-capture-body"),
	))
	capture.End()
	startup.End()
	if err := telemetry.Provider.ForceFlush(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case payload := <-requests:
		if !json.Valid([]byte(payload)) || strings.Contains(payload, "private-") || strings.Contains(payload, "fixture-secret") {
			t.Fatalf("invalid or sensitive OTLP payload: %s", payload)
		}
		for _, want := range []string{`"test-console"`, `"nagi.startup"`, `"nagi.model.generate"`, `"nagi.operation"`, `"parentSpanId"`,
			`"startTimeUnixNano"`, `"endTimeUnixNano"`, `"status":{"code":2}`, `"service.name"`,
			`"gen_ai.usage.input_tokens"`, `"intValue":"13"`,
			`"nagi.intent.relation_shadow.capture"`, `"nagi.relation_shadow.message_count"`, `"nagi.relation_shadow.offset_ms"`, `"-234"`} {
			if !strings.Contains(payload, want) {
				t.Errorf("missing %s from %s", want, payload)
			}
		}
	case <-ctx.Done():
		t.Fatal("collector did not receive OTLP spans")
	}
}
