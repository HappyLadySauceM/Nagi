// Tests for the settings validation model.
// 配置校验模型的测试。
package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
	"strings"
	"testing"
)

func validSettings() Settings {
	return Settings{
		Role:    Role{BotName: "Nagi"},
		Context: contextbudget.Default(),
		AI: AI{
			Enabled: true, BaseURL: "https://llm.example/v1", Model: "test-model",
			MaxOutputTokens: 400, GenerationTimeoutSeconds: 25,
		},
		Intent: Intent{
			Enabled: true, Provider: "systemone", Endpoint: "https://api.typesafe.ai/v1/systemone",
			Model: "fixture-systemone", TimeoutSeconds: 3,
		},
		Agent: Agent{
			MaxSteps: 6, MaxToolCalls: 5, MaxRunDurationSeconds: 30,
			Sending: Sending{MaxMessagesPerRun: 0, MaxCharsPerMessage: 4500, MaxTotalCharsPerRun: 0},
		},
		Messages: Messages{RetentionDays: 30},
		Tools: Tools{
			TimeoutSeconds: 5, MaxResultBytes: 8192,
			PermissionDefaults: map[string]bool{"qq.reply.current": true},
		},
	}
}

func fieldsOf(t *testing.T, err error) map[string]string {
	t.Helper()
	var invalid *ValidationError
	if !errors.As(err, &invalid) {
		t.Fatalf("error = %v, want ValidationError", err)
	}
	return invalid.Fields
}

func TestValidateLangfuseEndpoint(t *testing.T) {
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{"https://tracing.example/path", true},
		{"http://localhost:3000", true},
		{"http://127.0.0.1:3000", true},
		{"http://[::1]:3000", true},
		{"http://tracing.example", false},
		{"https://user:pass@tracing.example", false},
		{"https://tracing.example?", false},
		{"https://tracing.example#", false},
		{"https:///path", false},
		{"", false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			s := validSettings()
			s.Langfuse = &Langfuse{Enabled: true, BaseURL: tc.url, PublicKey: "fixture-public", Secret: "fixture-ciphertext"}
			err := s.Validate(nil)
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
			} else if fieldsOf(t, err)["Langfuse.BaseURL"] == "" {
				t.Fatal("expected a base URL validation error")
			}
		})
	}
}

func TestValidateAcceptsCompleteSettings(t *testing.T) {
	// 验证完整配置通过校验。
	settings := validSettings()
	if err := settings.Validate(nil); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestValidateRejectsAIDisabledPipeline(t *testing.T) {
	// 只开生成不开流水线会让消息只入库不回复，必须拒绝。
	settings := validSettings()
	settings.Intent.Enabled = false
	fields := fieldsOf(t, settings.Validate(nil))
	if fields["AI.Enabled"] == "" {
		t.Fatalf("fields = %+v, want AI.Enabled", fields)
	}
}

func TestValidateRejectsBadURLAndRanges(t *testing.T) {
	// 验证地址与数值边界。
	settings := validSettings()
	settings.AI.BaseURL = "ftp://example.com"
	settings.Agent.MaxSteps = 0
	settings.Tools.MaxResultBytes = 8
	fields := fieldsOf(t, settings.Validate(nil))
	for _, key := range []string{"AI.BaseURL", "Agent.MaxSteps", "Tools.MaxResultBytes"} {
		if fields[key] == "" {
			t.Fatalf("missing %s in %+v", key, fields)
		}
	}
}

func TestValidateAllowsStalePermissionKeys(t *testing.T) {
	// 权限默认值是内部基线：提供方下线留下的陈旧键不得阻塞保存。
	settings := validSettings()
	settings.Tools.PermissionDefaults["qq.unknown"] = true
	if err := settings.Validate(map[string]bool{"qq.reply.current": true}); err != nil {
		t.Fatalf("stale permission key must not fail validation: %v", err)
	}
}

func TestValidateRejectsBadRetention(t *testing.T) {
	// 留存天数必须在 0-3650 之间，0 表示不清理。
	settings := validSettings()
	settings.Messages.RetentionDays = -1
	fields := fieldsOf(t, settings.Validate(nil))
	if fields["Messages.RetentionDays"] == "" {
		t.Fatalf("fields = %+v", fields)
	}
}

func TestValidateAllowsUnlimitedSending(t *testing.T) {
	// 0 表示不限：整轮为 0 时不再比较单条与整轮。
	settings := validSettings()
	settings.Agent.Sending = Sending{MaxMessagesPerRun: 0, MaxCharsPerMessage: 4500, MaxTotalCharsPerRun: 0}
	if err := settings.Validate(nil); err != nil {
		t.Fatalf("unlimited sending must be valid: %v", err)
	}
}

func TestNormalizeTrimsAndFillsMap(t *testing.T) {
	// 规范化去空格并补全权限映射，使语义相同的配置逐字段可比。
	settings := validSettings()
	settings.AI.Model = "  model-x  "
	settings.Tools.PermissionDefaults = nil
	settings.Normalize()
	if settings.AI.Model != "model-x" || settings.Tools.PermissionDefaults == nil {
		t.Fatalf("settings = %+v", settings)
	}
}

func TestCloneIsDeep(t *testing.T) {
	// 深拷贝后修改副本不得影响原值。
	settings := validSettings()
	clone := settings.Clone()
	clone.Tools.PermissionDefaults["qq.reply.current"] = false
	if !settings.Tools.PermissionDefaults["qq.reply.current"] {
		t.Fatal("clone mutated the source settings")
	}
}

func TestNormalizeMigratesLegacyIntentFields(t *testing.T) {
	// 旧持久化字段在规范化时迁移到 Role/Context，随后从公开模型清空。
	settings := validSettings()
	settings.Role = Role{}
	settings.Context = Context{}
	settings.Intent.BotName = "LegacyBot"
	settings.Intent.HistoryLimit = 42
	settings.Normalize()
	if settings.Role.BotName != "LegacyBot" || settings.Context.AgentTokens != 262144 {
		t.Fatalf("migrated = %+v/%+v", settings.Role, settings.Context)
	}
	if settings.Intent.BotName != "" || settings.Intent.HistoryLimit != 0 {
		t.Fatalf("legacy fields must be cleared: %+v", settings.Intent)
	}
}

func TestValidateRejectsInvalidContextHistory(t *testing.T) {
	// Context.AgentTokens 独立校验，即使意图流水线关闭也必须有效。
	settings := validSettings()
	settings.Context.AgentTokens = 0
	settings.Intent.Enabled = false
	settings.AI.Enabled = false
	fields := fieldsOf(t, settings.Validate(nil))
	if fields["Context.AgentTokens"] == "" {
		t.Fatalf("fields = %+v, want Context.AgentTokens", fields)
	}
}

func TestIntentUnmarshalReadsLegacyFieldsWithoutSerializingThem(t *testing.T) {
	// 旧数据库 payload 的 Intent.BotName/HistoryLimit 可被读取，但公开 JSON 不再输出。
	raw := []byte(`{"Intent":{"Enabled":true,"Provider":"systemone","Endpoint":"https://api.example/v1/systemone","Model":"fixture","TimeoutSeconds":3,"ContinuationThreshold":0.8,"InterjectionThreshold":0.95,"AddressedOtherMax":0.6,"BotName":"LegacyBot","HistoryLimit":42}}`)
	var settings Settings
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if settings.Intent.BotName != "LegacyBot" || settings.Intent.HistoryLimit != 42 {
		t.Fatalf("legacy fields = %+v", settings.Intent)
	}
	settings.Normalize()
	if settings.Role.BotName != "LegacyBot" || settings.Context.AgentTokens != 262144 {
		t.Fatalf("migrated = %+v/%+v", settings.Role, settings.Context)
	}
	encoded, err := json.Marshal(settings.Intent)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if bytes.Contains(encoded, []byte("BotName")) || bytes.Contains(encoded, []byte("HistoryLimit")) {
		t.Fatalf("legacy fields leaked: %s", encoded)
	}
}

func TestValidateAcceptsCustomPromptVariables(t *testing.T) {
	// 合法自定义变量通过校验，并且顺序保持不变。
	settings := validSettings()
	settings.Role.Variables = []PromptVariable{
		{Name: "user_name", Value: "小明"},
		{Name: "topic", Value: "天气"},
	}
	if err := settings.Validate(nil); err != nil {
		t.Fatalf("valid variables rejected: %v", err)
	}
	if settings.Role.Variables[0].Name != "user_name" || settings.Role.Variables[1].Name != "topic" {
		t.Fatalf("order changed: %+v", settings.Role.Variables)
	}
}

func TestValidateRejectsInvalidCustomPromptVariables(t *testing.T) {
	// 非法名称、重复、保留名、超长取值与超量条目都必须被拒绝。
	cases := map[string][]PromptVariable{
		"leading digit":           {{Name: "1bad", Value: "x"}},
		"empty name":              {{Name: "  ", Value: "x"}},
		"too long name":           {{Name: strings.Repeat("a", maxPromptVariableNameLen+1), Value: "x"}},
		"reserved name":           {{Name: "bot_name", Value: "x"}},
		"reserved bot id":         {{Name: "bot_id", Value: "x"}},
		"reserved target id":      {{Name: "target_id", Value: "x"}},
		"reserved sender id":      {{Name: "sender_id", Value: "x"}},
		"reserved group nickname": {{Name: "bot_group_nickname", Value: "x"}},
		"duplicate":               {{Name: "user_name", Value: "a"}, {Name: "user_name", Value: "b"}},
		"long value":              {{Name: "user_name", Value: strings.Repeat("v", maxPromptVariableValueLen+1)}},
		"too many":                manyPromptVariables(maxPromptVariables + 1),
	}
	for name, variables := range cases {
		t.Run(name, func(t *testing.T) {
			settings := validSettings()
			settings.Role.Variables = variables
			fields := fieldsOf(t, settings.Validate(nil))
			if fields["Role.Variables"] == "" {
				t.Fatalf("fields = %+v", fields)
			}
		})
	}
}

func manyPromptVariables(count int) []PromptVariable {
	out := make([]PromptVariable, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, PromptVariable{Name: fmt.Sprintf("var_%d", i), Value: "v"})
	}
	return out
}

func TestNormalizeTrimsPromptVariables(t *testing.T) {
	// 规范化去除变量名与值的首尾空格，同时保持顺序。
	settings := validSettings()
	settings.Role.Variables = []PromptVariable{{Name: "  user_name ", Value: "  小明  "}}
	settings.Normalize()
	got := settings.Role.Variables[0]
	if got.Name != "user_name" || got.Value != "小明" {
		t.Fatalf("normalized = %+v", got)
	}
}

func TestCloneDeepCopiesPromptVariables(t *testing.T) {
	// 深拷贝后修改副本变量不得影响原值。
	settings := validSettings()
	settings.Role.Variables = []PromptVariable{{Name: "user_name", Value: "小明"}}
	clone := settings.Clone()
	clone.Role.Variables[0].Value = "changed"
	if settings.Role.Variables[0].Value != "小明" {
		t.Fatal("clone mutated source prompt variables")
	}
}

func TestPromptVariableMapTrimsAndSkipsEmpty(t *testing.T) {
	// 映射按去空格后的名称构建，跳过空名称，取值同样去空格。
	role := Role{BotName: "Nagi", Variables: []PromptVariable{
		{Name: " user_name ", Value: " 小明 "},
		{Name: "  ", Value: "skip"},
	}}
	got := role.PromptVariableMap()
	if got["user_name"] != "小明" {
		t.Fatalf("map = %+v", got)
	}
	if _, ok := got[""]; ok {
		t.Fatalf("empty name leaked: %+v", got)
	}
	if len(got) != 1 {
		t.Fatalf("map size = %d, want 1", len(got))
	}
}

func TestPromptVariableMapReturnsNilForNoVariables(t *testing.T) {
	// 没有自定义变量时返回 nil，运行时可将 nil 视为空集。
	if got := (Role{BotName: "Nagi"}).PromptVariableMap(); got != nil {
		t.Fatalf("map = %+v, want nil", got)
	}
}

func TestSearXNGSettingsURL(t *testing.T) {
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{" https://search.example.org/instance/ ", true},
		{"http://search.example.org:8080", true},
		{"", false},
		{"ftp://search.example.org", false},
		{"https://user:password@search.example.org", false},
		{"https://search.example.org?format=json", false},
		{"https://search.example.org#fragment", false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			settings := Settings{Tools: Tools{TimeoutSeconds: 5, MaxResultBytes: 8192, WebSearch: &WebSearch{Providers: []string{"searxng"}, SearXNGBaseURL: tc.url}}}
			settings.Normalize()
			problems := &ValidationError{}
			settings.validateTools(problems, nil)
			if (len(problems.Fields) == 0) != tc.valid {
				t.Fatalf("validation = %v", problems.Fields)
			}
		})
	}
}

func TestObsoleteTopicSettingsAreIgnored(t *testing.T) {
	var intent Intent
	if err := json.Unmarshal([]byte(`{"Enabled":true,"TopicContinuationEnabled":true,"TopicIdleSeconds":7,"BotName":"Nagi","HistoryLimit":20}`), &intent); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	if !intent.Enabled || intent.BotName != "Nagi" || intent.HistoryLimit != 20 ||
		strings.Contains(string(encoded), "Topic") {
		t.Fatalf("intent = %+v, JSON = %s", intent, encoded)
	}
}

func TestValidateLangfuseEnvironment(t *testing.T) {
	for _, v := range []string{"langfuse-internal", "Dev", "two words", strings.Repeat("a", 41)} {
		s := validSettings()
		s.Langfuse = &Langfuse{Environment: v}
		if fieldsOf(t, s.Validate(nil))["Langfuse.Environment"] == "" {
			t.Errorf("accepted %q", v)
		}
	}
}
