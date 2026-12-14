package infrastructure

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

type decisionsTransport func(*http.Request) (*http.Response, error)

func (f decisionsTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOpenAIDecisionsParticipationWire(t *testing.T) {
	req := contracts.GroupParticipationRequest{
		State:     []byte(`{"trigger_id":"m1","messages":[{"id":"m1","sender":"u1","text":"虚构证据","current_image_description":"纸画栗子"}]}`),
		TriggerID: "m1",
		Choices: map[string][]string{
			"action":               {"to_other", "new_to_bot"},
			"previous_task_effect": {"keep"},
		},
		Refs: []string{"m1", "m2"},
	}
	for _, row := range []struct {
		name, answers string
		valid         bool
	}{
		{"out of order", `[{"name":"refs","type":"choice","choice":"m1,m2"},{"name":"action","type":"choice","choice":"new_to_bot"}]`, true},
		{"missing", `[{"name":"action","type":"choice","choice":"new_to_bot"}]`, false},
		{"extra", `[{"name":"refs","type":"choice","choice":"m1,m2"},{"name":"action","type":"choice","choice":"new_to_bot"},{"name":"invented","type":"choice","choice":"yes"}]`, false},
		{"unknown name", `[{"name":"invented","type":"choice","choice":"m1"},{"name":"action","type":"choice","choice":"new_to_bot"}]`, false},
		{"duplicate", `[{"name":"action","type":"choice","choice":"to_other"},{"name":"action","type":"choice","choice":"new_to_bot"}]`, false},
		{"locally fixed", `[{"name":"previous_task_effect","type":"choice","choice":"keep"},{"name":"action","type":"choice","choice":"new_to_bot"}]`, false},
		{"refusal", `[{"name":"refs","type":"refusal"},{"name":"action","type":"choice","choice":"new_to_bot"}]`, false},
		{"invalid value", `[{"name":"refs","type":"choice","choice":"m3"},{"name":"action","type":"choice","choice":"new_to_bot"}]`, false},
		{"malformed answer container", `{"action":{"type":"choice","choice":"new_to_bot"}}`, false},
		{"malformed name", `[{"name":7,"type":"choice","choice":"m1"},{"name":"action","type":"choice","choice":"new_to_bot"}]`, false},
		{"wrong type", `[{"name":"refs","type":"choice","choice":true},{"name":"action","type":"choice","choice":"new_to_bot"}]`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			requests := 0
			transport := decisionsTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				if r.Method != http.MethodPost || r.URL.String() != modelhttp.OpenAIDecisionsEndpoint ||
					r.Header.Get("Authorization") != "Bearer fixture-key" || r.Header.Get("Content-Type") != "application/json" {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
				}
				var wire struct {
					Model, Input string
					Questions    []decisionsQuestion
					State        json.RawMessage
					Messages     json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
					t.Fatal(err)
				}
				if wire.Model != modelhttp.OpenAIDecisionsModel || wire.Input != string(req.State) || len(wire.State)+len(wire.Messages) != 0 {
					t.Fatalf("unexpected evidence input: %+v", wire)
				}
				if len(wire.Questions) != 2 || wire.Questions[0].Name != "action" || wire.Questions[1].Name != "refs" ||
					wire.Questions[0].Type != "choice" || wire.Questions[0].Instructions == "" ||
					len(wire.Questions[0].Choices) != 2 || wire.Questions[0].Choices[0].Value != "new_to_bot" ||
					wire.Questions[0].Choices[0].Description == "" {
					t.Fatalf("unexpected questions: %+v", wire.Questions)
				}
				prompt, _ := json.Marshal(wire.Questions)
				if string(prompt) != GroupParticipationPrompt(req, modelhttp.OpenAIDecisionsProtocol) {
					t.Fatal("audit did not capture dispatched questions")
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
					`{"model":"gpt-6-luna","usage":{"input_tokens":27,"output_tokens":0},"answers":` + row.answers + `}`))}, nil
			})
			client, err := NewOpenAIDecisionsClient(modelhttp.OpenAIDecisionsEndpoint, modelhttp.OpenAIDecisionsModel, "fixture-key", time.Second, transport, nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, usage, err := client.GroupParticipation(t.Context(), req)
			if requests != 1 || usage.InputTokens != 27 || usage.OutputTokens != 0 || usage.Responses != 1 {
				t.Fatalf("unexpected usage: requests=%d usage=%+v", requests, usage)
			}
			if !row.valid {
				if !errors.Is(err, contracts.ErrParticipationInvalidAnswer) || len(raw) != 0 {
					t.Fatalf("malformed response accepted: %s, %v", raw, err)
				}
				return
			}
			var fields struct {
				Action string
				Effect struct{ Effect string } `json:"previous_task_effect"`
				Refs   []string
			}
			if err != nil || json.Unmarshal(raw, &fields) != nil || fields.Action != "new_to_bot" ||
				fields.Effect.Effect != "keep" || !slices.Equal(fields.Refs, []string{"m1", "m2"}) {
				t.Fatalf("incorrect answer mapping: %s, %v", raw, err)
			}
		})
	}
}

func TestOpenAIDecisionsRejectsRedirect(t *testing.T) {
	requests := 0
	client, err := NewOpenAIDecisionsClient(modelhttp.OpenAIDecisionsEndpoint, modelhttp.OpenAIDecisionsModel, "fixture-key", time.Second,
		decisionsTransport(func(r *http.Request) (*http.Response, error) {
			requests++
			return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://other.example/receive"}},
				Body: http.NoBody}, nil
		}), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = client.GroupParticipation(t.Context(), contracts.GroupParticipationRequest{
		State: []byte(`{}`), TriggerID: "m1", Choices: map[string][]string{"action": {"to_other", "new_to_bot"}},
	})
	if err == nil || requests != 1 {
		t.Fatalf("redirect produced %d calls and error %v", requests, err)
	}
}
