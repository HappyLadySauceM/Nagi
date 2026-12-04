package assembly

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
)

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
