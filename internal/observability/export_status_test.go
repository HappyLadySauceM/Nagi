package observability

import (
	"context"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"strings"
	"testing"
)

type batchResult struct{ err error }

func (b batchResult) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error { return b.err }
func (batchResult) Shutdown(context.Context) error                               { return nil }

func TestExportMonitorOnlyCountsDeliveredSpans(t *testing.T) {
	var monitor exportMonitor
	for _, err := range []error{nil, context.DeadlineExceeded} {
		e := monitoredExporter{batchResult{err}, &monitor}
		if got := e.ExportSpans(t.Context(), make([]sdktrace.ReadOnlySpan, 3)); got != err {
			t.Fatal(got)
		}
	}
	s := monitor.status
	if s.Sent != 1 || s.Failed != 1 || s.Spans != 3 || s.LastSuccess == nil || s.LastFailure == nil {
		t.Fatal(s)
	}
}

func TestContentBatchesPreserveLargeSpans(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer provider.Shutdown(t.Context())
	for _, n := range []int{10, 20, 4_100_000, 30} {
		_, span := provider.Tracer("test").Start(t.Context(), "nagi.agent.run")
		span.SetAttributes(attribute.String("langfuse.observation.input", strings.Repeat("x", n)))
		span.End()
	}
	monitor := &exportMonitor{}
	sink := tracetest.NewInMemoryExporter()
	exporter := contentBatchExporter{monitoredExporter{sink, monitor}}
	if err := exporter.ExportSpans(t.Context(), recorder.Ended()); err != nil {
		t.Fatal(err)
	}
	got := sink.GetSpans()
	if monitor.status.Sent != 3 || len(got) != 4 || len(got[2].Attributes[0].Value.AsString()) != 4_100_000 {
		t.Fatalf("batch status: %+v", monitor.status)
	}
}
