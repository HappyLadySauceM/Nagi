package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
)

func TestContinuationAdjudicationExactFrozenWorkerGroup(t *testing.T) {
	original := settingsdomain.Settings{ContinuationAdjudication: &settingsdomain.ContinuationAdjudication{Enabled: true, BotID: 1, GroupID: 20, Model: "alternate"}}
	provider := settingsapp.NewProvider(settingsapp.Snapshot{Settings: original})
	ctx := context.WithValue(context.Background(), runSettingsKey{}, provider.Settings())
	provider.Store(settingsapp.Snapshot{})
	for _, tc := range []struct {
		name      string
		ctx       context.Context
		task      intentdomain.Task
		fixed, v3 bool
		want      bool
	}{
		{"enabled frozen scope", ctx, intentdomain.Task{JobID: 2, BotID: 1, TargetID: 20, Kind: "group"}, false, true, true},
		{"wrong bot", ctx, intentdomain.Task{JobID: 2, BotID: 9, TargetID: 20, Kind: "group"}, false, true, false},
		{"wrong group", ctx, intentdomain.Task{JobID: 2, BotID: 1, TargetID: 21, Kind: "group"}, false, true, false},
		{"private", ctx, intentdomain.Task{JobID: 2, BotID: 1, TargetID: 20, Kind: "private"}, false, true, false},
		{"replay", ctx, intentdomain.Task{JobID: 2, BotID: 1, TargetID: 20, Kind: "group"}, true, true, false},
		{"simulation", context.Background(), intentdomain.Task{BotID: 1, TargetID: 20, Kind: "group"}, false, true, false},
		{"disabled", context.WithValue(context.Background(), runSettingsKey{}, provider.Settings()), intentdomain.Task{JobID: 2, BotID: 1, TargetID: 20, Kind: "group"}, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, config := continuationAdjudication(tc.ctx, intentdomain.Input{Task: tc.task, FixedBackground: tc.fixed, SemanticV3: tc.v3})
			if (config != nil) != tc.want || config != nil && config.Model != "alternate" {
				t.Fatalf("unexpected config: %+v", config)
			}
		})
	}
}

func TestContinuationRepairRequestUsesConfiguredAuthenticationAndRejectsTruncation(t *testing.T) {
	for _, finish := range []string{"stop", "length"} {
		t.Run(finish, func(t *testing.T) {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Model     string
					MaxTokens int `json:"max_tokens"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "alternate" || body.MaxTokens != 2048 || r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture-key" || r.Header.Get("X-Model-Tenant") != "fixture-team" {
					t.Error("request did not keep the configured endpoint and credentials")
				}
				fmt.Fprintf(w, `{"choices":[{"message":{"content":"example"},"finish_reason":%q}],"usage":{"prompt_tokens":27,"completion_tokens":700}}`, finish)
			}))
			defer h.Close()
			resolved := models.Resolved{APIKey: "fixture-key", Profile: models.Profile{Model: "alternate", HTTPHeaders: map[string]string{"X-Model-Tenant": "fixture-team"}}}
			raw, usage, err := requestContinuationRepair(t.Context(), nil, h.URL+"/v1/chat/completions", resolved, "system", "user")
			if finish == "stop" && (err != nil || raw != "example") || finish == "length" && (!errors.Is(err, errContinuationTruncated) || raw != "") || usage.InputTokens != 27 || usage.OutputTokens != 700 {
				t.Fatalf("response raw=%q usage=%+v error=%v", raw, usage, err)
			}
		})
	}
}
