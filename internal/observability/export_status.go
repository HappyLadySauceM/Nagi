package observability

import (
	"context"
	"errors"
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

// Split batches between spans, leaving space for OTLP framing and metadata
// under Langfuse Cloud's 5 MB request limit. Never split or clip a single span.
// 在 span 之间拆分批次，为 Langfuse Cloud 的 5 MB 请求上限预留封装及元数据空间。
// 单条 span 始终完整发送。
type contentBatchExporter struct{ sdktrace.SpanExporter }

func (e contentBatchExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	const targetBytes = 4_000_000
	var result error
	start, size := 0, 0
	for i, span := range spans {
		n := 0
		for _, attr := range span.Attributes() {
			n += len(attr.Value.AsString())
		}
		if i > start && size+n > targetBytes {
			result = errors.Join(result, e.SpanExporter.ExportSpans(ctx, spans[start:i]))
			start, size = i, 0
		}
		size += n
	}
	if start < len(spans) {
		result = errors.Join(result, e.SpanExporter.ExportSpans(ctx, spans[start:]))
	}
	return result
}
