package observability

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	langfusecb "github.com/cloudwego/eino-ext/callbacks/langfuse/v2"
	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestExportReadableEinoSpanNames(t *testing.T) {
	previousProvider, previousPropagator, previousContent := otel.GetTracerProvider(), otel.GetTextMapPropagator(), ContentEnabled()
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		otel.SetTextMapPropagator(previousPropagator)
		exportRawContent.Store(previousContent)
	})
	for _, tc := range []struct {
		name         string
		metadataOnly bool
	}{{"raw", false}, {"metadata", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "http/json")
			t.Setenv("OTEL_EXPORTER_OTLP_TRACES_COMPRESSION", "none")
			requests := make(chan []byte, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				payload, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				select {
				case requests <- payload:
				default:
					t.Error("unexpected extra OTLP request")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, "{}")
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			telemetry, err := Setup(ctx, Config{BaseURL: server.URL, PublicKey: "test-public", SecretKey: "test-credential", MetadataOnly: tc.metadataOnly, ExportRawContent: true}, testLogger())
			if err != nil {
				t.Fatal(err)
			}
			defer telemetry.Shutdown(ctx)
			handler, err := langfusecb.NewHandler(ctx, &langfusecb.Config{Host: server.URL, PublicKey: "test-public", SecretKey: "test-credential", TracerProvider: telemetry.Provider})
			if err != nil {
				t.Fatal(err)
			}
			tracer := telemetry.Provider.Tracer("test-tracer")
			ctx, root := tracer.Start(ctx, "nagi.agent.run")
			chain := &callbacks.RunInfo{Name: "nagi_replier", Component: compose.ComponentOfChain}
			chainCtx := handler.OnStart(ctx, chain, nil)
			react := &callbacks.RunInfo{Name: "ReAct", Component: compose.ComponentOfGraph}
			reactCtx := handler.OnStart(chainCtx, react, nil)
			init := &callbacks.RunInfo{Name: "Init", Component: compose.ComponentOfLambda}
			initCtx := handler.OnStart(reactCtx, init, nil)
			handler.OnEnd(initCtx, init, nil)
			gen := &callbacks.RunInfo{Name: "inject-model-name", Component: components.ComponentOfChatModel}
			genCtx := handler.OnStart(reactCtx, gen, &model.CallbackInput{Messages: []*schema.Message{schema.UserMessage("fixture prompt")}})
			answer := schema.AssistantMessage("fixture answer", nil)
			answer.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 11, CompletionTokens: 7}}
			handler.OnEnd(genCtx, gen, &model.CallbackOutput{Message: answer})
			tools := &callbacks.RunInfo{Name: "ToolNode", Component: compose.ComponentOfToolsNode}
			toolsCtx := handler.OnStart(reactCtx, tools, nil)
			tool := &callbacks.RunInfo{Name: "qq_get_group_info", Component: components.ComponentOfTool}
			toolCtx := handler.OnStart(toolsCtx, tool, nil)
			_, guard := tracer.Start(toolCtx, "nagi.tool")
			guard.SetAttributes(attribute.String("nagi.tool_id", "qq.get_group_info"))
			guard.End()
			handler.OnEnd(toolCtx, tool, nil)
			unknownTool := &callbacks.RunInfo{Name: "qq_inject_tool_name", Component: components.ComponentOfTool}
			unknownToolCtx := handler.OnStart(toolsCtx, unknownTool, nil)
			_, unknownGuard := tracer.Start(unknownToolCtx, "nagi.tool")
			unknownGuard.SetAttributes(attribute.String("nagi.tool_id", "qq.inject-tool-id"))
			unknownGuard.End()
			handler.OnEnd(unknownToolCtx, unknownTool, nil)
			handler.OnEnd(toolsCtx, tools, nil)
			unknownComponent := &callbacks.RunInfo{Name: "inject-span-name", Component: "inject-component", Type: "inject-type"}
			unknownCtx := handler.OnStart(reactCtx, unknownComponent, nil)
			handler.OnEnd(unknownCtx, unknownComponent, nil)
			handler.OnEnd(reactCtx, react, nil)
			handler.OnEnd(chainCtx, chain, nil)
			_, app := tracer.Start(ctx, "nagi.response.validate")
			RecordObservation(app, "langfuse.observation.input", map[string]any{"body": "fixture app input"})
			RecordObservation(app, "langfuse.observation.output", map[string]any{"body": "fixture app output"})
			app.SetStatus(codes.Error, "fixture validation error")
			app.End()
			root.End()
			if err := telemetry.Provider.ForceFlush(ctx); err != nil {
				t.Fatal(err)
			}
			var req collector.ExportTraceServiceRequest
			select {
			case payload := <-requests:
				if err := protojson.Unmarshal(payload, &req); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(payload), "test-credential") || tc.metadataOnly && strings.Contains(string(payload), "inject-") {
					t.Fatal("sensitive or dynamic data in OTLP payload")
				}
			case <-ctx.Done():
				t.Fatal("collector received no OTLP payload")
			}
			spans := map[string]*tracepb.Span{}
			for _, resource := range req.GetResourceSpans() {
				for _, scope := range resource.GetScopeSpans() {
					for _, span := range scope.GetSpans() {
						if spans[span.GetName()] != nil {
							t.Fatalf("duplicate span %q", span.GetName())
						}
						spans[span.GetName()] = span
					}
				}
			}
			parents := map[string]string{
				"nagi.agent.run": "", "nagi.agent.reply_workflow": "nagi.agent.run", "nagi.agent.react_loop": "nagi.agent.reply_workflow",
				"nagi.agent.initialize": "nagi.agent.react_loop", "nagi.model.generate": "nagi.agent.react_loop", "nagi.agent.dispatch_tools": "nagi.agent.react_loop",
				"nagi.tool.invoke.qq.get_group_info": "nagi.agent.dispatch_tools", "nagi.tool.qq.get_group_info": "nagi.tool.invoke.qq.get_group_info",
				"nagi.tool.invoke": "nagi.agent.dispatch_tools", "nagi.tool": "nagi.tool.invoke", "nagi.workflow.operation": "nagi.agent.react_loop", "nagi.response.validate": "nagi.agent.run",
			}
			if len(spans) != len(parents) {
				t.Fatalf("got %d spans, want %d", len(spans), len(parents))
			}
			for name, parent := range parents {
				span := spans[name]
				if span == nil || span.GetStartTimeUnixNano() == 0 || span.GetEndTimeUnixNano() < span.GetStartTimeUnixNano() ||
					string(span.GetParentSpanId()) != string(spans[parent].GetSpanId()) || string(span.GetTraceId()) != string(spans["nagi.agent.run"].GetTraceId()) {
					t.Errorf("missing span or incorrect topology/timing for %s", name)
				}
			}
			for name, want := range map[string][2]string{
				"nagi.model.generate":    {"fixture prompt", "fixture answer"},
				"nagi.response.validate": {"fixture app input", "fixture app output"},
			} {
				for _, attr := range spans[name].GetAttributes() {
					for i, key := range []string{"langfuse.observation.input", "langfuse.observation.output"} {
						if attr.GetKey() == key && strings.Contains(attr.GetValue().GetStringValue(), want[i]) {
							want[i] = ""
						}
					}
				}
				for _, value := range want {
					if (value == "") == tc.metadataOnly {
						t.Errorf("unexpected content behavior for %q in %s mode", name, tc.name)
					}
				}
			}
			usage := map[string]int64{}
			for _, attr := range spans["nagi.model.generate"].GetAttributes() {
				usage[attr.GetKey()] = attr.GetValue().GetIntValue()
			}
			if usage["gen_ai.usage.input_tokens"] != 11 || usage["gen_ai.usage.output_tokens"] != 7 {
				t.Errorf("missing generation token usage in %s mode", tc.name)
			}
			status := spans["nagi.response.validate"].GetStatus()
			if status.GetCode() != tracepb.Status_STATUS_CODE_ERROR || (status.GetMessage() == "fixture validation error") == tc.metadataOnly {
				t.Errorf("unexpected status in %s mode", tc.name)
			}
		})
	}
}
