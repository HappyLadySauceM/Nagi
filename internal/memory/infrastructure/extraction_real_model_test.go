//go:build integration

package infrastructure

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

// realModelExtractorFromConfig builds the real model extractor from NAGI_CONFIG.
// The caller must gate the test on NAGI_REAL_MODEL and keep credentials out of logs.
func realModelExtractorFromConfig(t *testing.T) *ModelExtractor {
	t.Helper()
	configPath := os.Getenv("NAGI_CONFIG")
	if configPath == "" {
		t.Skip("NAGI_CONFIG is required for the real model probe")
	}
	cfg, err := config.Load(config.Options{File: configPath, LookupEnv: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.AI.APIKey == "" || cfg.AI.BaseURL == "" || cfg.AI.Model == "" {
		t.Skip("AI endpoint or credential is not configured")
	}
	return NewModelExtractor(staticModelResolver{
		profile: models.Profile{
			BaseURL:         cfg.AI.BaseURL,
			Model:           cfg.AI.Model,
			MaxOutputTokens: cfg.AI.MaxOutputTokens,
			TimeoutSeconds:  int(cfg.AI.GenerationTimeout.D() / time.Second),
		},
		apiKey: cfg.AI.APIKey,
	})
}

// TestModelExtractorRealModelProbe exercises the real OpenAI-compatible
// extractor with synthetic messages. It is opt-in so ordinary tests make no
// network calls or spend tokens.
// TestModelExtractorRealModelProbe 使用合成消息验证真实 OpenAI 兼容抽取器；
// 该用例显式开启，普通测试不会发起网络调用或消耗额度。
func TestModelExtractorRealModelProbe(t *testing.T) {
	if os.Getenv("NAGI_REAL_MODEL") != "1" {
		t.Skip("set NAGI_REAL_MODEL=1 to run the real model probe")
	}
	extractor := NewModelExtractor(memoryEvaluationResolver(t, t.Context()))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	candidates, err := extractor.Extract(ctx, domain.ExtractionRequest{
		Scope: domain.ExtractionScope{BotID: 1, ConversationID: "real-model-probe", ScopeType: "group", ScopeID: 700},
		Messages: []domain.ExtractionSourceMessage{
			{ID: 1, SenderID: 9001, Text: "请把这个记下来：我遇到的小众爱好是修复旧织物。", ProfileLearning: true},
			{ID: 2, SenderID: 9002, Text: "本群每月最后一个周五在图书馆交流编织作品。", ProfileLearning: true},
			{ID: 3, SenderID: 9003, Text: "铜版画怎么入门？", ProfileLearning: true},
			{ID: 4, SenderID: 9004, Text: "听说有个同学喜欢爵士鼓。", ProfileLearning: true},
		},
		TokenBudget: 4096,
	})
	if err != nil {
		t.Fatalf("real model extraction: %v", err)
	}
	seen := make(map[int64]bool)
	for _, candidate := range candidates {
		if candidate.SourceMessageID != 1 && candidate.SourceMessageID != 2 {
			t.Fatalf("unexpected source=%d subject=%s", candidate.SourceMessageID, candidate.Subject)
		}
		if candidate.Learning == nil || candidate.Learning.Category == "" || candidate.Learning.Evidence == "" {
			t.Fatalf("missing semantic fields for source=%d", candidate.SourceMessageID)
		}
		seen[candidate.SourceMessageID] = true
	}
	if !seen[1] || !seen[2] {
		t.Fatalf("positive sources covered=%d/2", len(seen))
	}
	t.Logf("positive sources covered=%d/2 negative sources emitted=0/2 candidates=%d", len(seen), len(candidates))
}
