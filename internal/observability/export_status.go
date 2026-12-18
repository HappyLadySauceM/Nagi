package observability

import (
	"context"
	"sync"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// ExportStatus aggregates completed batches across this process's exporter reloads.
// ExportStatus 汇总本进程历次追踪配置装载后的已完成批次。
type ExportStatus struct {
	Sent, Failed, Spans      int64
	LastSuccess, LastFailure *time.Time
}

type exportMonitor struct {
	mu     sync.Mutex
	status ExportStatus
}

var exports exportMonitor

// CurrentExports reports delivery without exposing payloads, destinations or errors.
// CurrentExports 只报告投递状态，不暴露正文、目标站点或原始错误。
func CurrentExports() ExportStatus {
	exports.mu.Lock()
	defer exports.mu.Unlock()
	return exports.status
}

type monitoredExporter struct {
	sdktrace.SpanExporter
	monitor *exportMonitor
}

func (e monitoredExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	err := e.SpanExporter.ExportSpans(ctx, spans)
	e.monitor.mu.Lock()
	defer e.monitor.mu.Unlock()
	now := time.Now()
	s := &e.monitor.status
	if err != nil {
		s.Failed++
		s.LastFailure = &now
	} else {
		s.Sent++
		s.Spans += int64(len(spans))
		s.LastSuccess = &now
	}
	return err
}
