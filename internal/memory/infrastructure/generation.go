package infrastructure

import (
	"context"

	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/schema"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/HappyLadySauceM/Nagi/internal/observability"
)

func generateMemory(ctx context.Context, name, model string, client *openai.ChatModel, messages []*schema.Message) (*schema.Message, error) {
	ctx, span := observability.StartGeneration(ctx, name, model)
	defer span.End()
	return generateOnSpan(ctx, client, messages)
}

func generateOnSpan(ctx context.Context, client *openai.ChatModel, messages []*schema.Message) (*schema.Message, error) {
	span := trace.SpanFromContext(ctx)
	observability.RecordObservationSecure(ctx, span, "langfuse.observation.input", messages)
	response, err := client.Generate(ctx, messages)
	if err != nil {
		span.SetStatus(codes.Error, "model call failed")
	} else if response != nil {
		observability.RecordObservationSecure(ctx, span, "langfuse.observation.output", response)
	}
	return response, err
}
