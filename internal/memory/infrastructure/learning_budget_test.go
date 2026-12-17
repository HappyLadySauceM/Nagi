package infrastructure

import (
	"strings"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

func TestLearningBudgetCountsEntireRequest(t *testing.T) {
	for _, model := range []string{"gpt-4o", "custom"} {
		prompt := domain.ExtractionPrompt{SystemPrompt: "按原文学习", UserTemplate: "输入 {{messages_json}}"}
		p := newLearningInput(model, prompt, false, 4096)
		in := sourceInput(domain.ExtractionScope{ConversationID: "group", BotID: 42})
		for i := range 4 {
			in.Messages = append(in.Messages, extractionInputMessage{MessageID: int64(i + 1), SenderID: 11, Text: "中文<>&\n\"😄"})
		}
		raw, user, n := p.render(in)
		if n <= p.meter.Count(string(raw)) || !strings.Contains(user, "\\u003c") || n > 4096 {
			t.Fatal(model, n)
		}
		bg := []domain.TopicLine{{ID: 1, Text: "近期背景"}, {ID: 2, Text: strings.Repeat("旧背景", 2000)}}
		out, err := p.fit(in, bg)
		if err != nil || len(out.Background) != 1 || p.count(out) > p.limit || len(out.Messages) != 4 {
			t.Fatal(model, err, p.count(out))
		}
		p.limit = n - 1
		if _, err = p.fit(in, nil); err != domain.ExtractionOutputTruncated {
			t.Fatal(err)
		}
		in.Messages = in.Messages[:1]
		in.Messages[0].Text = strings.Repeat("很长的消息", 1000)
		out, err = p.fit(in, nil)
		if err != nil || !strings.HasSuffix(out.Messages[0].Text, extractionTruncationMarker) || p.count(out) > p.limit {
			t.Fatal(err)
		}
		p.limit = 1
		if _, err = p.fit(in, nil); err == nil {
			t.Fatal("expected a budget error")
		}
	}
}
