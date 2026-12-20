package observability

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// StartGeneration starts a span for a model call outside the agent callback.
// StartGeneration 为未经过 Agent 回调的模型调用创建追踪节点。
func StartGeneration(ctx context.Context, name, model string) (context.Context, trace.Span) {
	return otel.Tracer("github.com/HappyLadySauceM/Nagi/internal/observability").Start(ctx, name, trace.WithAttributes(
		attribute.String(observationTypeKey, "generation"),
		attribute.String("langfuse.observation.model.name", model),
	))
}
