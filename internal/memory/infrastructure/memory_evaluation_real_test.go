//go:build integration

package infrastructure

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	modelinfra "github.com/HappyLadySauceM/Nagi/internal/models/infrastructure"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

func memoryEvaluationResolver(t *testing.T, ctx context.Context) models.Resolver {
	t.Helper()
	path := os.Getenv("NAGI_MEMORY_EVAL_SETTINGS")
	if path == "" {
		return realModelExtractorFromConfig(t).resolver
	}
	cfg, err := config.Load(config.Options{File: path})
	if err != nil {
		t.Fatal("cannot load memory evaluation settings")
	}
	dsn, err := url.Parse(cfg.Database.DSN)
	if err != nil || dsn.Host == "" {
		t.Fatal("memory evaluation settings require a PostgreSQL URL")
	}
	params := dsn.Query()
	params.Set("default_transaction_read_only", "on")
	dsn.RawQuery = params.Encode()
	pool, err := db.Connect(ctx, dsn.String(), 1)
	if err != nil {
		t.Fatal("cannot open read-only settings pool")
	}
	t.Cleanup(pool.Close)
	repo, err := settingsinfra.NewRepo(pool)
	if err != nil {
		t.Fatal("cannot load settings repository")
	}
	revision, found, err := repo.Load(ctx)
	if err != nil || !found {
		t.Fatal("persisted memory model settings unavailable")
	}
	vault, err := modelinfra.NewVault()
	if err != nil {
		t.Fatal("local model vault unavailable")
	}
	service, err := settingsapp.NewService(settingsapp.Options{
		Repository: repo, Cipher: vault, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Provider: settingsapp.NewProvider(settingsapp.Snapshot{Settings: revision.Settings, Version: revision.Version}),
	})
	if err != nil {
		t.Fatal("cannot resolve configured memory models")
	}
	return service
}

func TestMemoryRealModelEvaluation(t *testing.T) {
	if os.Getenv("NAGI_REAL_MODEL") != "1" {
		t.Skip("set NAGI_REAL_MODEL=1 to run the synthetic real-model evaluation")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	resolver := memoryEvaluationResolver(t, ctx)
	extractor := NewModelExtractor(resolver)
	scope := domain.ExtractionScope{BotID: 995801, ScopeID: 995802, ScopeType: "group", ConversationID: "synthetic-memory-evaluation"}
	speak := func(id, sender int64, body string) domain.ExtractionSourceMessage {
		return domain.ExtractionSourceMessage{ID: id, SenderID: sender, Text: body, ProfileLearning: true}
	}
	for _, fixture := range []struct {
		name     string
		messages []domain.ExtractionSourceMessage
		wantID   int64
		want     string
	}{
		{"paraphrase-a", []domain.ExtractionSourceMessage{speak(1, 1, "请记住，往后就喊我纸灯。")}, 1, "纸灯"},
		{"paraphrase-b", []domain.ExtractionSourceMessage{speak(2, 1, "纸灯是我想一直用的称呼，你以后也这么叫我。")}, 2, "纸灯"},
		{"same-text-self", []domain.ExtractionSourceMessage{speak(3, 1, "回到我自己的称呼。"), speak(4, 1, "以后叫我鹤鸣。")}, 4, "鹤鸣"},
		{"same-text-quotation", []domain.ExtractionSourceMessage{speak(5, 1, "我在复述剧本台词，下面一句是演员的台词。"), speak(6, 1, "以后叫我鹤鸣。")}, 0, ""},
		{"novel-expression", []domain.ExtractionSourceMessage{speak(7, 1, "给我的称呼按下‘常驻键’吧，常驻键上写的是青篙，以后每次就这么叫我。")}, 7, "青篙"},
		{"transient-question-and-third-party", []domain.ExtractionSourceMessage{speak(8, 1, "今天的琥珀茶怎么泡？"), speak(9, 2, "那个人肯定一直喜欢琥珀茶。")}, 0, ""},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			start := time.Now()
			candidates, err := extractor.Extract(ctx, domain.ExtractionRequest{Scope: scope, Messages: fixture.messages, TokenBudget: 4096})
			if err != nil {
				t.Fatalf("real extraction failed after %s", time.Since(start).Round(time.Millisecond))
			}
			total, matched := 0, 0
			for _, candidate := range candidates {
				if candidate.Learning != nil && candidate.Subject == "sender" && candidate.Learning.Kind == domain.EvidenceSelfReport && candidate.Learning.Action == "remember" {
					total++
					if candidate.SourceMessageID == fixture.wantID && candidate.Learning.Value == fixture.want && candidate.Learning.Verified && candidate.Learning.Explicit {
						matched++
					}
				}
			}
			t.Logf("profile proposals=%d matched=%d elapsed=%s", total, matched, time.Since(start).Round(time.Millisecond))
			if fixture.wantID != 0 && (total != 1 || matched != 1) || fixture.wantID == 0 && total != 0 {
				t.Error("real profile extraction differs from the synthetic gold rubric")
			}
		})
	}
	t.Run("recall-rewrite", func(t *testing.T) {
		start := time.Now()
		rewriter := NewModelRecallRewriter(resolver, nil, nil)
		terms, err := rewriter.Rewrite(ctx, contracts.RecallRequest{BotID: scope.BotID, Kind: "group", TargetID: scope.ScopeID, Query: "本群每周五的棋类活动叫什么？"})
		t.Logf("rewrite terms=%d elapsed=%s", len(terms), time.Since(start).Round(time.Millisecond))
		switch {
		case err != nil && strings.Contains(err.Error(), "memory recall: invalid rewrite"):
			t.Fatal("real model returned invalid recall terms")
		case err != nil:
			t.Fatalf("real recall model call failed (%T)", err)
		case len(terms) == 0:
			t.Fatal("real model produced no usable recall terms")
		}
	})
	t.Run("maintenance", func(t *testing.T) {
		now := time.Now()
		maintenance := NewModelMaintenance(resolver, nil)
		decisions, err := maintenance.AssessMemories(ctx, domain.MaintenanceBatch{
			Scope: domain.MaintenanceScope{BotID: scope.BotID, SourceKind: "group", Kind: "group", GroupID: scope.ScopeID},
			Count: 2, Limit: 1,
			Items: []domain.MaintenanceItem{
				{ID: "synthetic-expired", Content: "昨天临时选投票时间", State: "active", Evidence: 1, UpdatedAt: now.Add(-48 * time.Hour), ExpiresAt: now.Add(-time.Hour)},
				{ID: "synthetic-important", Content: "本群明确禁止公开分享参与者联系方式", State: "active", Evidence: 6, UpdatedAt: now.Add(-48 * time.Hour)},
			},
		})
		t.Logf("maintenance decisions=%d elapsed=%s", len(decisions), time.Since(now).Round(time.Millisecond))
		if err != nil || len(decisions) != 1 || !strings.EqualFold(decisions[0].ID, "synthetic-expired") {
			t.Fatal("real maintenance differs from the synthetic retention rubric")
		}
	})
}

func TestMemoryRealModelLearningComparison(t *testing.T) {
	if os.Getenv("NAGI_REAL_MODEL") != "1" {
		t.Skip("set NAGI_REAL_MODEL=1 to exercise the learning comparison model")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	extractor := NewModelExtractor(memoryEvaluationResolver(t, ctx))
	scope := domain.ExtractionScope{BotID: 995801, ScopeID: 995802, ScopeType: "group"}
	existing := []domain.LearningFact{
		{ID: "general", Content: "长期喜欢吃芋头糕", Value: "芋头糕", Evidence: "我一直很喜欢吃芋头糕。"},
		{ID: "address", Content: "希望被叫作芋头糕", Value: "芋头糕", Evidence: "以后，请叫我芋头糕。"},
	}
	for _, test := range []struct {
		name string
		fact domain.LearningFact
		want domain.LearningRelation
	}{
		{"paraphrase", domain.LearningFact{Content: "爱吃芋头糕", Value: "芋头糕", Evidence: "芋头糕是我长期爱吃的点心。"}, domain.LearningSame},
		{"refinement", domain.LearningFact{Content: "芋头糕只爱吃蒸的，不吃油炸的", Value: "蒸芋头糕", Evidence: "芋头糕我只喜欢蒸的，炸的从来不吃。"}, domain.LearningRefinement},
	} {
		t.Run(test.name, func(t *testing.T) {
			match, err := extractor.CompareLearning(ctx, scope, test.fact, existing)
			if err != nil || match == nil || match.Relation != test.want || match.Fact.ID != "general" {
				t.Fatalf("unexpected comparison %+v: %v", match, err)
			}
		})
	}
}
