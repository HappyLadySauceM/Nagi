package infrastructure

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/schema"
)

// Only expose a completed answer. Never accumulate the model's private reasoning.
// 仅返回正常结束的正文，不拼接或保存模型思考内容。
func streamTopics(ctx context.Context, client *openai.ChatModel, messages []*schema.Message) (*schema.Message, error) {
	reader, err := client.Stream(ctx, messages)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	var content strings.Builder
	meta := new(schema.ResponseMeta)
	for {
		chunk, err := reader.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(chunk.ToolCalls) > 0 {
			return nil, errors.New("unexpected topic tool call")
		}
		content.WriteString(chunk.Content)
		if info := chunk.ResponseMeta; info != nil {
			if info.Usage != nil {
				meta.Usage = info.Usage
			}
			if info.FinishReason != "" {
				meta.FinishReason = info.FinishReason
			}
		}
	}
	if meta.FinishReason != "stop" || content.Len() == 0 {
		return nil, errors.New("incomplete topic stream")
	}
	return &schema.Message{Content: content.String(), ResponseMeta: meta}, nil
}
