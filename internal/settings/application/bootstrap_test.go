package application

import (
	"context"
	"testing"

	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

// TestFromConfigMapsRoleAndContext verifies the bootstrap model reads the new
// Role/Context sections and defaults the generation budget to 256K.
// TestFromConfigMapsRoleAndContext 验证引导模型读取新的 Role/Context 分区，
// 且生成预算默认为 256K。
func TestFromConfigMapsRoleAndContext(t *testing.T) {
	cfg, err := config.Load(config.Options{LookupEnv: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	settings := FromConfig(cfg)
	if settings.Context.AgentTokens != 262144 {
		t.Fatalf("agent tokens = %d, want 262144", settings.Context.AgentTokens)
	}
	cfg.Role.BotName = "Nagi"
	cfg.Context.AgentTokens = 131072
	settings = FromConfig(cfg)
	if settings.Role.BotName != "Nagi" || settings.Context.AgentTokens != 131072 {
		t.Fatalf("role/context = %+v/%+v", settings.Role, settings.Context)
	}
}

// TestEnsureMigratesLegacyIntentFields verifies an old persisted settings row
// still exposes its bot name and history budget after loading.
// TestEnsureMigratesLegacyIntentFields 验证旧持久化配置加载后仍保留机器人名与历史预算。
func TestEnsureMigratesLegacyIntentFields(t *testing.T) {
	repo := &fakeRepo{exists: true, revision: settingsdomain.Revision{
		Version: 1,
		Settings: settingsdomain.Settings{
			Intent: settingsdomain.Intent{
				Enabled: true, Provider: "systemone", Endpoint: "https://api.example/v1/systemone",
				Model: "fixture", TimeoutSeconds: 3,
				BotName: "LegacyBot", HistoryLimit: 42,
			},
			Context: settingsdomain.Context{},
		},
	}}
	service, provider := newService(t, repo, testSettings())
	if err := service.Ensure(context.Background()); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	got := provider.Settings()
	if got.Role.BotName != "LegacyBot" || got.Context.AgentTokens != 262144 {
		t.Fatalf("migrated role/context = %+v/%+v", got.Role, got.Context)
	}
	if got.Intent.BotName != "" || got.Intent.HistoryLimit != 0 {
		t.Fatalf("legacy fields not cleared: %+v", got.Intent)
	}
}
