package infrastructure

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type decisionsTransport func(*http.Request) (*http.Response, error)

func TestParticipationIdentityWireOnFirstAndReview(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer provider.Shutdown(t.Context())
	defer otel.SetTracerProvider(otel.GetTracerProvider())
	defer observability.SetContentExport(observability.ContentEnabled())
	observability.SetContentExport(true)
	otel.SetTracerProvider(provider)
	const text = "手写 member_2 和 member_20。问 member_2"
	makeReq := func(review bool) contracts.GroupParticipationRequest {
		req := contracts.GroupParticipationRequest{
			State:     json.RawMessage(`{"trigger_id":"m2","messages":[{"id":"m1","sender":"member_20","text":"旁观消息"},{"id":"m2","sender":"member_1","text":"` + text + `"}]}`),
			TriggerID: "m2", Refs: []string{"m2"}, Choices: map[string][]string{
				"action": {"new_to_bot", "to_other"}, "memory_subjects": {"member_1", "member_2"},
			},
			MentionSpans: []domain.ParticipationMentionSpan{{Alias: "member_2", Offset: strings.LastIndex(text, "member_2")}},
		}
		if review {
			req.ReviewReasons = []string{"address_conflict"}
		}
		req.SetIdentities([]domain.ParticipantIdentity{
			{Alias: "member_1", QQID: "9007199254740993", DisplayName: "发言者"},
			{Alias: "member_2", QQID: "9007199254740994", DisplayName: "群名片", Nickname: "平台昵称"},
			{Alias: "member_20", QQID: "9007199254740995", DisplayName: "旁观者"},
		})
		return req
	}
	check := func(state, prompt string, review bool) {
		t.Helper()
		var value struct {
			Identities []domain.ParticipantIdentity `json:"participant_identities"`
			Messages   []struct{ Text string }
		}
		if json.Unmarshal([]byte(state), &value) != nil || len(value.Identities) != 2 ||
			value.Identities[0].QQID != "9007199254740993" ||
			value.Identities[1].Nickname != "平台昵称" || strings.Contains(state, "9007199254740995") ||
			len(value.Messages) != 2 || value.Messages[1].Text != "手写 member_2 和 member_20。问 @群名片（9007199254740994） [member_2]" ||
			!strings.Contains(prompt, "participant_identities") || strings.Contains(prompt, "这是小窗复核") != review {
			t.Errorf("unexpected request state=%s prompt=%s", state, prompt)
		}
	}
	for _, review := range []bool{false, true} {
		req := makeReq(review)
		raw, err := json.Marshal(req)
		if err != nil || strings.Contains(string(raw), "900719925474099") || strings.Contains(string(raw), "participant_identities") {
			t.Fatalf("captured request contained live identities: %s, %v", raw, err)
		}
		systemone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var wire struct{ State, Questions json.RawMessage }
			if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
				t.Error(err)
				return
			}
			check(string(wire.State), string(wire.Questions), review)
			var questions map[string]systemOneQuestion
			if err := json.Unmarshal(wire.Questions, &questions); err != nil {
				t.Error(err)
			}
			options := 0
			for _, q := range questions {
				options += len(q.Criteria)
			}
			if _, n, m := ParticipationPromptStats(req, "systemone"); n != len(questions) || m != options || m == 0 {
				t.Errorf("unexpected counts %d/%d", n, m)
			}
			_, _ = io.WriteString(w, `{"answers":{"action":{"choice":"new_to_bot"},"refs":{"choice":"m2"},"memory_subjects.member_1":{"choice":"no"},"memory_subjects.member_2":{"choice":"no"}}}`)
		}))
		defer systemone.Close()
		sys, err := NewSystemOneClient(SystemOneConfig{Endpoint: systemone.URL, Model: "fixture"}, slog.Default())
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := sys.GroupParticipation(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		transport := decisionsTransport(func(r *http.Request) (*http.Response, error) {
			var wire struct {
				Input     string
				Questions json.RawMessage
			}
			if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
				t.Fatal(err)
			}
			check(wire.Input, string(wire.Questions), review)
			var questions []decisionsQuestion
			if err := json.Unmarshal(wire.Questions, &questions); err != nil {
				t.Fatal(err)
			}
			options := 0
			for _, q := range questions {
				options += len(q.Choices)
			}
			if _, n, m := ParticipationPromptStats(req, modelhttp.OpenAIDecisionsProtocol); n != len(questions) || m != options || m == 0 {
				t.Fatalf("unexpected counts %d/%d", n, m)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"answers":[{"name":"action","type":"choice","choice":"new_to_bot"},{"name":"memory_subjects.member_1","type":"choice","choice":"no"},{"name":"memory_subjects.member_2","type":"choice","choice":"no"}]}`))}, nil
		})
		decisions, err := NewOpenAIDecisionsClient(modelhttp.OpenAIDecisionsEndpoint, modelhttp.OpenAIDecisionsModel, "fixture", time.Second, transport, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := decisions.GroupParticipation(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	for _, span := range recorder.Ended() {
		if span.Name() != "nagi.intent.model" {
			continue
		}
		count++
		values := map[string]string{}
		for _, attr := range span.Attributes() {
			values[string(attr.Key)] = attr.Value.Emit()
		}
		if !strings.Contains(values["langfuse.observation.input"], "旁观消息") || !strings.Contains(values["langfuse.observation.output"], "new_to_bot") {
			t.Fatal("incomplete intent trace")
		}
	}
	if count != 4 {
		t.Fatalf("got %d intent spans, expected separate first and review calls for both clients", count)
	}
}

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

func TestOpenAIDecisionsProjectsSubjectRolesAndMultipleChoices(t *testing.T) {
	req := contracts.GroupParticipationRequest{
		State:     []byte(`{"trigger_id":"m1","subject_candidates":[{"alias":"member_1"},{"alias":"member_2"}]}`),
		TriggerID: "m1", Refs: []string{"m1"}, SubjectInstructions: "分别核对角色与记忆主体",
		Choices: map[string][]string{
			"action":                 {"new_to_bot", "to_other"},
			"memory_subjects":        {"member_1", "member_2"},
			"mention_roles.member_2": {"addressee", "referent", "both", "uncertain"},
			"subject_resolution":     {"none", "ambiguous", "resolved"},
			"memory_category":        {"game", "general"},
		},
	}
	wanted := map[string]string{"action": "new_to_bot", "memory_subjects.member_1": "yes", "memory_subjects.member_2": "yes",
		"mention_roles.member_2": "referent", "subject_resolution": "resolved", "memory_category": "game"}
	client, err := NewOpenAIDecisionsClient(modelhttp.OpenAIDecisionsEndpoint, modelhttp.OpenAIDecisionsModel, "fixture-key", time.Second,
		decisionsTransport(func(r *http.Request) (*http.Response, error) {
			var wire struct{ Questions []decisionsQuestion }
			if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
				t.Fatal(err)
			}
			if len(wire.Questions) != len(wanted) {
				t.Fatalf("questions = %+v", wire.Questions)
			}
			var answers []map[string]string
			for _, q := range wire.Questions {
				choice := wanted[q.Name]
				if len(q.Choices) < 2 || !slices.ContainsFunc(q.Choices, func(item decisionsChoice) bool { return item.Value == choice }) {
					t.Fatalf("invalid choices for %s: %v", q.Name, q.Choices)
				}
				answers = append(answers, map[string]string{"type": "choice", "name": q.Name, "choice": choice})
			}
			raw, err := json.Marshal(map[string]any{"answers": answers})
			if err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
		}), nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := client.GroupParticipation(t.Context(), req)
	var got struct {
		Subjects   []string          `json:"memory_subjects"`
		Roles      map[string]string `json:"mention_roles"`
		Resolution string            `json:"subject_resolution"`
		Category   string            `json:"memory_category"`
	}
	if err != nil || json.Unmarshal(raw, &got) != nil || !slices.Equal(got.Subjects, []string{"member_1", "member_2"}) ||
		got.Roles["member_2"] != "referent" || got.Resolution != "resolved" || got.Category != "game" {
		t.Fatalf("combined response %s: %v", raw, err)
	}
}

func TestLocalReviewRejectsUnrequestedChanges(t *testing.T) {
	req := contracts.GroupParticipationRequest{Fixed: map[string]any{"action": "new_to_bot", "control": "none", "previous_task_effect": domain.PreviousTaskEffect{Effect: "keep"}}}
	for _, raw := range []string{`{"action":"ack"}`, `{"control":"stop_task"}`, `{"previous_task_effect":{"effect":"cancel"}}`, `{"refs":[],"refs":["m1"]}`} {
		if _, err := completeParticipation(req, []byte(raw)); !errors.Is(err, contracts.ErrParticipationInvalidAnswer) {
			t.Fatalf("accepted %s", raw)
		}
	}
	raw, err := completeParticipation(req, []byte(`{"refs":["m1"]}`))
	var result domain.ParticipationDecision
	if err != nil || json.Unmarshal(raw, &result) != nil || result.Action != "new_to_bot" || result.PreviousTaskEffect.Effect != "keep" {
		t.Fatal("did not preserve the first decision")
	}
}

func TestParticipationPromptMarksOnlyVerifiedGreeting(t *testing.T) {
	for _, protocol := range []string{"systemone", modelhttp.OpenAIDecisionsProtocol} {
		for _, adjacent := range []bool{false, true} {
			req := contracts.GroupParticipationRequest{AdjacentListener: adjacent, TriggerID: "m3", Choices: map[string][]string{"action": {"new_to_bot", "to_other"}}}
			if strings.Contains(GroupParticipationPrompt(req, protocol), "机器人自己的回复不能作为真人证据") != adjacent {
				t.Fatalf("%s adjacent=%v", protocol, adjacent)
			}
		}
	}
}

func TestClarificationReviewDoesNotAddChoices(t *testing.T) {
	req := contracts.GroupParticipationRequest{ClarificationID: "t2", TriggerID: "m3", Choices: map[string][]string{"action": {"answer@t2", "ack"}}}
	q := groupParticipationQuestions(req)["action"]
	if len(q.Criteria) != 2 || !strings.Contains(q.Criteria["answer@t2"], "完整术语") || !strings.Contains(req.SystemPrompt(), "answer@t2") {
		t.Fatal("clarification changed scoped review options or lost the task")
	}
}
