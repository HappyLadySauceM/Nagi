package infrastructure

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/schema"
)

var errProgressTimeout = errors.New("topic progress timeout")

// Only expose a completed answer. Never accumulate the model's private reasoning.
// 仅返回正常结束的正文，不拼接或保存模型思考内容。
func streamTopics(parent context.Context, client *openai.ChatModel, messages []*schema.Message, a *contracts.TopicAudit, first, idle time.Duration) (reply *schema.Message, err error) {
	start := time.Now()
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	timer := time.AfterFunc(first, func() { cancel(errProgressTimeout) })
	timings := a.Timings
	phase := "first_timeout"
	defer func() {
		if !timer.Stop() && err == nil {
			err = errProgressTimeout
		}
		timings["stream"] = time.Since(start).Milliseconds()
		if parent.Err() != nil {
			err = parent.Err()
		}
		if err != nil {
			reply = nil
			switch {
			case errors.Is(parent.Err(), context.Canceled):
				a.Failure = "canceled"
			case errors.Is(parent.Err(), context.DeadlineExceeded):
				a.Failure = "total_timeout"
			case errors.Is(context.Cause(ctx), errProgressTimeout) || errors.Is(err, errProgressTimeout):
				a.Failure = phase
			case errors.Is(err, context.DeadlineExceeded):
				a.Failure = "model_timeout"
			case a.Failure == "":
				a.Failure = "interrupted"
			}
		}
	}()
	reader, err := client.Stream(ctx, messages)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	var content strings.Builder
	var finish string
	for {
		chunk, err := reader.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(chunk.ToolCalls) > 0 {
			return nil, errors.New("unexpected topic tool call")
		}
		reason := strings.TrimSpace(chunk.ReasoningContent) != ""
		text := strings.TrimSpace(chunk.Content) != ""
		if reason || text {
			if !timer.Stop() {
				return nil, errProgressTimeout
			}
			phase = "idle_timeout"
			timer.Reset(idle)
			elapsed := time.Since(start).Milliseconds()
			if _, ok := timings["first"]; !ok {
				timings["first"] = elapsed
			}
			if reason {
				if _, ok := timings["reason"]; !ok {
					timings["reason"] = elapsed
				}
				timings["lastReason"] = elapsed
			}
			if text {
				if _, ok := timings["text"]; !ok {
					timings["text"] = elapsed
				}
				timings["lastText"] = elapsed
			}
		}
		content.WriteString(chunk.Content)
		if info := chunk.ResponseMeta; info != nil {
			if u := info.Usage; u != nil {
				a.Tokens = u.TotalTokens
				a.InputTokens = u.PromptTokens
				a.OutputTokens = u.CompletionTokens
				a.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
			}
			if info.FinishReason != "" {
				finish = info.FinishReason
			}
		}
	}
	if finish != "stop" || content.Len() == 0 {
		if finish == "length" {
			a.Failure = "truncated"
		}
		return nil, errors.New("incomplete topic stream")
	}
	return &schema.Message{Content: content.String()}, nil
}

// Use the original question only. Expansion terms and incomplete output are untrusted.
// 降级仅依据原问题，模型扩写的检索词和未完成的输出均不能作为证据。
func directTopics(rows []snippet, quote, subject int64, text, continuation string) ([]snippet, string) {
	var selected []snippet
	var key string
	labels := map[string]string{}
	for _, r := range linkedEvidence(rows, nil, subject) {
		if quote != 0 && r.ID != quote || subject != 0 && r.Speaker != subject {
			continue
		}
		if quote != 0 {
			return []snippet{r}, "quote"
		}
		if subject == 0 {
			continue
		}
		k := entity(r.Label)
		_, name, _ := strings.Cut(k, "：")
		if name == "" {
			continue
		}
		if continuation != "" {
			if name != continuation {
				continue
			}
		} else if !mentionsEntity(strings.ToLower(text), name) {
			continue
		}
		if key != "" && key != k {
			return nil, ""
		}
		if prior, ok := labels[r.Label]; ok && prior != r.Text {
			return nil, ""
		}
		labels[r.Label] = r.Text
		key = k
		selected = append(selected, r)
	}
	if len(selected) == 0 {
		return nil, ""
	}
	if continuation != "" {
		return selected, "continuation"
	}
	return selected, "person_entity"
}

func mentionsEntity(text, name string) bool {
	if strings.ContainsFunc(name, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		return len([]rune(name)) > 1 && strings.Contains(text, name)
	}
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
		if part == name {
			return true
		}
	}
	return false
}
