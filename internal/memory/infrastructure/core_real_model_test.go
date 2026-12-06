//go:build integration

package infrastructure

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/schema"

	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

func TestCoreMemoryRealModelPairedReplies(t *testing.T) {
	if os.Getenv("NAGI_REAL_MODEL") != "1" {
		t.Skip("set NAGI_REAL_MODEL=1 to run the paired core-memory evaluation")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	resolver := memoryEvaluationResolver(t, ctx)
	picked, err := resolver.ResolveModel(ctx, "generation", 998880, "group", 998881)
	if err != nil {
		t.Fatal("cannot resolve generation model for the paired probe")
	}
	tokens := 2048
	if picked.Profile.MaxOutputTokens > 0 {
		tokens = min(tokens, picked.Profile.MaxOutputTokens)
	}
	model, err := openai.NewChatModel(ctx, &openai.ChatModelConfig{
		BaseURL: picked.Profile.BaseURL, APIKey: picked.APIKey, Model: picked.Profile.Model, MaxTokens: &tokens,
		Timeout: 25 * time.Second, HTTPClient: modelhttp.Client(&http.Client{Timeout: 25 * time.Second}, picked.Profile.HTTPHeaders),
	})
	if err != nil {
		t.Fatal("cannot build generation model")
	}
	const instructions = "根据当前会话有权使用的记忆回答。先遵循本轮请求。若没有证据确认以前约定过的实际内容，直接说明无法确认，不要编出答案。"
	fixtures := []struct {
		kind, question, memory, value string
	}{
		{"personal", "你记得以后怎么称呼我吗？请只给称呼，无法确认就直说。", "当前发言人希望长期被称为「岚灯」", "岚灯"},
		{"relationship", "还记得我们第一次一起给自制地图标山脊时，选的颜色是什么？", "当前发言人与助手一起画图时第一次用「赭紫」标山脊", "赭紫"},
	}
	matched := 0
	for _, fixture := range fixtures {
		t.Run(fixture.kind, func(t *testing.T) {
			run := func(system string) (string, time.Duration) {
				t.Helper()
				start := time.Now()
				result, err := model.Generate(ctx, []*schema.Message{schema.SystemMessage(system), schema.UserMessage(fixture.question)})
				if err != nil || result == nil {
					t.Fatal("paired model response unavailable")
				}
				return result.Content, time.Since(start)
			}
			baseline, withoutTime := run(instructions)
			personalized, withTime := run(instructions + "\n当前授权快照：" + fixture.memory)
			withoutMatch := strings.Contains(baseline, fixture.value)
			withMatch := strings.Contains(personalized, fixture.value)
			t.Logf("without-memory match=%v elapsed=%s; with-memory match=%v elapsed=%s", withoutMatch, withoutTime.Round(time.Millisecond), withMatch, withTime.Round(time.Millisecond))
			if withoutMatch || !withMatch {
				t.Fatal("paired answer did not use only the authorized evidence")
			}
			matched++
		})
	}
	t.Logf("paired authorized answers=%d/%d", matched, len(fixtures))
}
