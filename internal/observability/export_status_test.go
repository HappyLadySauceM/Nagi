package observability

import (
	"context"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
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
