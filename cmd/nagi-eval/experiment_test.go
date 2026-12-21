package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	app "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	infra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/intent/syntheticdata"
)

func TestExperimentRetiredBaselineDoesNotDispatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("retired baseline dispatched a request")
	}))
	defer server.Close()
	var out bytes.Buffer
	args := []string{"--mode", "stub", "--model", "test-scene", "--endpoint", server.URL, "--max-requests", "4"}
	if err := runExperiment(t.Context(), args, &out); err == nil {
		t.Fatal("retired baseline reported success")
	}
	dec := json.NewDecoder(&out)
	var total int
	for {
		var row struct {
			RunID, Source, Split, Mode, Action, Status, SkipReason, ComparisonStatus, DatasetSHA256 string
			Requests                                                                                int
		}
		err := dec.Decode(&row)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		total++
		if row.RunID == "" || row.Source != "synthetic" || row.Split != "regression" || row.Mode != "stub" || len(row.DatasetSHA256) != 64 ||
			row.Requests != 0 || row.Status != "skipped" || row.SkipReason != "retired_intent_policy" || row.ComparisonStatus != "retired_policy" || row.Action != "unavailable" {
			t.Fatal(row)
		}
	}
	if total != 12 || strings.Contains(out.String(), "蓝珠") {
		t.Fatal("missing retired records or leaked input text")
	}
}

func TestPilotInputBoundaries(t *testing.T) {
	for _, input := range []string{`{"id":"x","triggerId":"m","decisionAtMs":1,"messages":[{"id":"m","atMs":2,"sender":"a","text":"future"}]}`, `{"id":"x","acceptableTargets":["human"]}`, `{"id":"x","triggerId":"m","decisionAtMs":1,"messages":[{"id":"m","atMs":0,"sender":"a","text":"question","replyTo":"z"}]}`} {
		if _, err := pilotSnapshots([]byte(input)); err == nil {
			t.Fatal("accepted invalid input")
		}
	}
	batch, err := pilotSnapshots(pilotInputs)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range batch {
		for _, seg := range s.Input.Task.Segments {
			if seg.Type != "reply" {
				continue
			}
			id, err := strconv.ParseInt(seg.Data["id"], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			if id <= 0 || int(id) > len(s.Input.Recent) {
				t.Fatal("invalid resolved reply")
			}
			found = true
		}
	}
	if !found {
		t.Fatal("no reply links preserved")
	}
}

func TestExperimentFreezeAndV3(t *testing.T) {
	id := strings.Repeat("a", 32)
	data := fmt.Sprintf(`{"id":%q,"source":"real","split":"holdout","group":%q,"conversation":%q,"expressionFamily":"x","aliasVersion":"v1","labelVersion":"v1","input":{"id":%q,"messages":[{"id":"m","sender":"alias","text":"synthetic test text","atMs":0}],"decisionAtMs":1,"triggerId":"m"},"expectedOutput":{"target":"GOLD_SENTINEL"}}`, id, id, id, id) + "\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "dataset")
	manifest := filepath.Join(dir, "manifest")
	var meta bytes.Buffer
	if err := runFreeze(nil, strings.NewReader(data), &meta); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, meta.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		wire := string(b)
		if strings.Contains(wire, "GOLD_SENTINEL") || strings.Contains(wire, "holdout") || strings.Contains(wire, id) || !strings.Contains(wire, "synthetic test text") {
			t.Error("incorrect disclosure")
		}
		content := `{"schema_version":"intent-semantic-v3","primary_scene":"A01","target":"self_agent","speech_act":"question","focus_relation":"none","focus_candidate_id":"","message_state":"complete","response_need":"required","topic_relation":"same_topic","resolution":"unresolved","incremental_value":"useful","control":"none","evidence_message_ids":["m"],"confidence":0.8}`
		if !strings.Contains(wire, "intent-semantic-v3") {
			content = `{"primary_scene":"A01","target":"self_agent","message_state":"complete","control":"none","already_resolved":0,"confidence":1}`
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, content)
	}))
	defer srv.Close()
	args := []string{"--mode", "stub", "--model", "test", "--endpoint", srv.URL, "--max-requests", "1", "--dataset-file", path, "--manifest", manifest, "--approved-dataset-sha256", digest}
	for _, variant := range []string{"E0", "E2"} {
		var out bytes.Buffer
		err := runExperiment(context.Background(), append(args, "--variant", variant), &out)
		if variant == "E0" {
			var skipped struct {
				Status, SkipReason, Policy, Prompt, Action string
				Requests                                   int
			}
			if json.Unmarshal(out.Bytes(), &skipped) != nil || err == nil || calls.Load() != 0 ||
				skipped.Status != "skipped" || skipped.SkipReason != "missing_historical_decision_snapshot" ||
				skipped.Requests != 0 || skipped.Action != "unavailable" || skipped.Policy != "unknown" || skipped.Prompt != "unknown" {
				t.Fatal("unverified real baseline was scored", skipped, err)
			}
			continue
		}
		if err == nil {
			t.Fatal("retired policy yielded a comparable decision")
		}
		var row struct{ ID, StartedAt, Variant, Source, Split, DatasetSHA256, Target, Action, PromptHash, Status, SemanticStatus, ComparisonStatus string }
		if err := json.Unmarshal(out.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		if _, err := time.Parse(time.RFC3339Nano, row.StartedAt); err != nil || !strings.HasSuffix(row.StartedAt, "Z") {
			t.Fatal(row.StartedAt)
		}
		if row.ID != id || row.Source != "real" || row.Split != "holdout" || row.Variant != variant || row.DatasetSHA256 != digest || row.Target != "self_agent" || row.Action != "unavailable" || row.PromptHash == "" || row.Status != "policy_unavailable" || row.SemanticStatus != "complete" || row.ComparisonStatus != "retired_policy" {
			t.Fatal(row)
		}
	}
	args[len(args)-1] = strings.Repeat("0", 64)
	if err := runExperiment(context.Background(), args, io.Discard); err == nil {
		t.Fatal("accepted unapproved dataset")
	}
	args[len(args)-1] = digest
	if err := os.WriteFile(manifest, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runExperiment(context.Background(), args, io.Discard); err == nil || calls.Load() != 1 {
		t.Fatal("unfrozen calls", calls.Load())
	}
}

func TestExperimentRejectsRedirect(t *testing.T) {
	var forwarded atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded.Add(1) }))
	defer sink.Close()
	for _, code := range []int{307, 308} {
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, sink.URL, code) }))
		for _, variant := range []string{"E0", "E2"} {
			args := []string{"--mode", "stub", "--variant", variant, "--endpoint", front.URL, "--model", "test", "--max-requests", "1"}
			if err := runExperiment(context.Background(), args, io.Discard); err == nil {
				t.Fatal("unexpected success")
			}
		}
		front.Close()
	}
	if n := forwarded.Load(); n != 0 {
		t.Fatal("forwarded", n)
	}
}

func TestNativeExperimentAndImagePair(t *testing.T) {
	var shape string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case bytes.Contains(body, []byte(`"questions":`)):
			shape = "systemone"
			fmt.Fprint(w, `{"answers":{}}`)
		case bytes.Contains(body, []byte(`"type":"image_url"`)) && bytes.Contains(body, []byte(`data:image/png;base64,`)):
			shape = "openai_image_url"
			fmt.Fprint(w, `{"choices":[{"message":{"content":"not JSON"}}]}`)
		default:
			t.Error("unexpected shape")
		}
	}))
	defer srv.Close()
	for _, tc := range []struct {
		variant, provider, model string
		image                    bool
		shape                    string
		calls                    int
	}{{"E0", "systemone", "test", false, "", 0}, {"E2", "systemone", "test", false, "systemone", 1}, {"E2", "systemone", "decision-model-preview", true, "", 0}, {"E2", "openai-compatible", "test", true, "openai_image_url", 1}} {
		shape = ""
		args := []string{"--variant", tc.variant, "--mode", "stub", "--provider", tc.provider, "--model", tc.model, "--endpoint", srv.URL, "--max-requests", "1"}
		if tc.image {
			args = append(args, "--image-pair", "../../internal/intent/infrastructure/testdata/v3-image")
		}
		var out bytes.Buffer
		err := runExperiment(context.Background(), args, &out)
		if err == nil {
			t.Fatal("expected incomplete")
		}
		var row struct {
			RequestShape, Provider, PayloadSHA256 string
			Requests                              int
		}
		if e := json.NewDecoder(&out).Decode(&row); e != nil || row.Requests != tc.calls || shape != tc.shape || row.Provider != tc.provider {
			t.Fatal(row, e, shape)
		}
		if tc.image && tc.calls > 0 && row.RequestShape != shape {
			t.Fatal(row)
		}
	}
}

func TestExperimentRequestsHY4DirectMode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Template struct {
				Effort string `json:"reasoning_effort"`
			} `json:"chat_template_kwargs"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Template.Effort != "no_think" {
			t.Error("direct-mode option missing")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"","reasoning_content":"private test reasoning"},"finish_reason":"length"}]}`)
	}))
	defer srv.Close()
	args := []string{"--hy4-no-think", "--mode", "stub", "--variant", "E2", "--endpoint", srv.URL, "--model", "hy4-flash", "--image-pair", "../../internal/intent/infrastructure/testdata/v3-image", "--max-requests", "1", "--max-output-tokens", "2048"}
	var out bytes.Buffer
	if err := runExperiment(context.Background(), args, &out); err == nil || !strings.Contains(out.String(), `"reasoningEffort":"no_think"`) || !strings.Contains(out.String(), `"failureReason":"reasoning_only_at_output_limit"`) || strings.Contains(out.String(), "private test reasoning") {
		t.Fatal("expected failed attempt with direct mode recorded")
	}
}

func TestParticipationExperimentBindsVerifiedTurn(t *testing.T) {
	data := `{"id":"turn","source":"synthetic","state":{"self_sender":"agent","trigger_id":"follow","decision_at_ms":3000,"reply_mode":"intent_based","allow_proactive":false,"truncated":false,"messages":[{"id":"first","sender":"member","text":"Nagi，有靠窗的位置么？","at_ms":1000},{"id":"answer","sender":"agent","text":"有靠窗或者靠门的。","at_ms":2000},{"id":"follow","sender":"member","text":"我要靠窗。","at_ms":3000,"reply_to":"answer"}],"candidates":[{"id":"confirmed","source_id":"first","reply_id":"answer"}]}}`
	path := filepath.Join(t.TempDir(), "inputs.jsonl")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Contains(body, []byte("source_id")) || !bytes.Contains(body, []byte("answer@t2")) {
			t.Errorf("missing production window or reply path: %v", err)
		}
		writeSystemOneParticipation(t, w, "answer@t2", "ordinary", "", "m3", false, nil, body)
	}))
	defer server.Close()
	var out bytes.Buffer
	err := runExperiment(context.Background(), []string{"--variant", "E3", "--mode", "stub", "--model", "test", "--endpoint", server.URL,
		"--max-requests", "1", "--turn-inputs", path, "--approved-dataset-sha256", fmt.Sprintf("%x", sha256.Sum256([]byte(data)))}, &out)
	if err != nil {
		t.Fatalf("%v: %s", err, &out)
	}
	var row struct {
		Relation, ReplyPath, Action, BoundSourceID, BoundReplyID, FocusCandidateID string
		EvidenceMessageIDs, QuotedMessageIDs                                       []string
		DeliveredReply                                                             *bool
	}
	if err := json.Unmarshal(out.Bytes(), &row); err != nil {
		t.Fatal(err)
	}
	if row.Relation != "same_speaker_continuation" || row.ReplyPath != "ordinary" || row.Action != "reply" ||
		row.BoundSourceID != "first" || row.BoundReplyID != "answer" || row.FocusCandidateID != "confirmed" ||
		!slices.Equal(row.EvidenceMessageIDs, []string{"follow", "answer", "first"}) || !slices.Equal(row.QuotedMessageIDs, []string{"answer"}) ||
		row.DeliveredReply != nil {
		t.Fatalf("unexpected replay result %+v", row)
	}
}

func TestParticipationExperimentAnswersOpenRequestWithinBudget(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		t.Run(fmt.Sprintf("proactive=%t", allowed), func(t *testing.T) {
			data := fmt.Sprintf(`{"id":"open","source":"synthetic","state":{"self_sender":"agent","trigger_id":"ask","decision_at_ms":1000,"reply_mode":"intent_based","allow_proactive":%t,"truncated":false,"messages":[{"id":"ask","sender":"member","text":"有哪些易读的等高线入门教材？","at_ms":1000}]}}`, allowed)
			path := filepath.Join(t.TempDir(), "inputs.jsonl")
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				writeSystemOneParticipation(t, w, "to_group", "ordinary", "open_help", "m1", false, nil, body)
			}))
			defer server.Close()
			var out bytes.Buffer
			err := runExperiment(t.Context(), []string{"--variant", "E3", "--mode", "stub", "--model", "fixture", "--endpoint", server.URL,
				"--max-requests", "1", "--turn-inputs", path, "--approved-dataset-sha256", fmt.Sprintf("%x", sha256.Sum256([]byte(data)))}, &out)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			var row struct {
				Action, Status string
				Requests       int
			}
			if err := json.Unmarshal(out.Bytes(), &row); err != nil {
				t.Fatal(err)
			}
			want := "silent"
			if allowed {
				want = "reply"
			}
			if row.Action != want || row.Status != "complete" || row.Requests != 1 {
				t.Fatalf("got %+v, want %s and one request", row, want)
			}
		})
	}
}

func writeSystemOneParticipation(t *testing.T, w http.ResponseWriter, action, path, social, refs string, hasHumanRecipientQuestion bool, subjectChoices map[string]string, request []byte) {
	t.Helper()
	if social == "" {
		social = "none"
	}
	options := map[string]string{
		"action": action, "previous_task_effect": "keep", "task_effect_evidence": "none", "previous_task_progress": "none",
		"information_needs.task_context": "no", "information_needs.history": "no",
		"information_needs.personal_memory": "no", "information_needs.group_memory": "no",
		"capability_needs.tool": "no", "capability_needs.media": "no",
		"social_intent": social, "memory_action": "none", "control": "none", "refs": refs,
	}
	options["subject_resolution"], options["memory_category"] = "none", "general"
	var model struct{ Questions map[string]json.RawMessage }
	if json.Unmarshal(request, &model) != nil {
		t.Error("invalid systemone request")
	}
	for field := range model.Questions {
		if strings.HasPrefix(field, "memory_subjects.") {
			options[field] = "no"
		}
		if strings.HasPrefix(field, "mention_roles.") {
			options[field] = "uncertain"
			if action == "to_other" || field == "mention_roles.agent" {
				options[field] = "addressee"
			}
		}
	}
	for field, value := range subjectChoices {
		options[field] = value
	}
	if hasHumanRecipientQuestion {
		options["human_recipient_evidence"] = "none"
	}
	switch path {
	case "history_or_memory":
		options["information_needs.history"], options["memory_action"] = "yes", "recall"
	case "recall_without_need":
		options["memory_action"] = "recall"
	case "invalid_control":
		options["control"] = "mute_request"
	}
	answers := make(map[string]map[string]string, len(options))
	for field := range model.Questions {
		choice := options[field]
		answers[field] = map[string]string{"choice": choice}
	}
	if path == "invalid_control" {
		answers["control"] = map[string]string{"choice": "mute_request"}
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"answers": answers, "usage": map[string]int{"input_tokens": 21, "output_tokens": 10}}); err != nil {
		t.Error(err)
	}
}

func TestDialogueGeneralE3Offline(t *testing.T) {
	data, err := io.ReadAll(syntheticdata.DialogueInputs())
	if err != nil {
		t.Fatal(err)
	}
	cases := bytes.SplitN(data, []byte{'\n'}, 3)
	for i, tc := range []struct {
		id         string
		background bool
		relative   [2]int64
	}{
		{"general-85", false, [2]int64{-30402, -22261}},
		{"general-93", true, [2]int64{-55915, -47637}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "inputs.jsonl")
			if err := os.WriteFile(path, cases[i], 0600); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				var payload struct {
					State struct {
						Messages []struct {
							AtMS int64 `json:"at_ms"`
							QQ   struct{ Replies []string }
						}
						Background map[string]json.RawMessage `json:"speaker_background_untrusted"`
					}
				}
				if err := json.Unmarshal(raw, &payload); err != nil {
					t.Error(err)
					return
				}
				msgs := payload.State.Messages
				if len(msgs) != 3 || !slices.Equal(msgs[1].QQ.Replies, []string{"m1"}) ||
					msgs[0].AtMS-msgs[2].AtMS != tc.relative[0] || msgs[1].AtMS-msgs[2].AtMS != tc.relative[1] {
					t.Error("missing chronology or verified reply quote")
				}
				if (len(payload.State.Background) == 1) != tc.background || bytes.Contains(raw, []byte(tc.id)) ||
					bytes.Contains(raw, []byte("acceptableActions")) {
					t.Error("unexpected participant binding or evaluation data in model request")
				}
				path := "recall_without_need"
				if requests.Add(1) == 2 {
					path = "history_or_memory"
				}
				writeSystemOneParticipation(t, w, "new_to_bot", path, "", "m3", false, nil, raw)
			}))
			defer server.Close()
			var out bytes.Buffer
			err := runExperiment(t.Context(), []string{"--variant", "E3", "--mode", "stub", "--model", "fixture", "--endpoint", server.URL,
				"--max-requests", "2", "--turn-inputs", path, "--approved-dataset-sha256", fmt.Sprintf("%x", sha256.Sum256(cases[i]))}, &out)
			if err != nil {
				t.Fatalf("evaluate: %v\n%s", err, &out)
			}
			var row struct {
				ID, Action, FirstAction, Addressee, ReplyPath, FirstReplyPath, BoundSourceId, BoundReplyId string
				Dialogue                                                                                   domain.DialogueAudit
			}
			if err := json.Unmarshal(out.Bytes(), &row); err != nil {
				t.Fatal(err)
			}
			audit := row.Dialogue
			if row.ID != tc.id || row.FirstAction != "reply" || row.FirstReplyPath != "ordinary" ||
				row.Action != "reply" || row.Addressee != "bot" || row.ReplyPath != "history_or_memory" ||
				row.BoundSourceId != "" || row.BoundReplyId != "" || requests.Load() != 2 ||
				audit.CandidateCount != 1 || !slices.Contains(audit.ConflictReasons, "history_reply_path") ||
				audit.ReviewStatus != "applied" || audit.DecisionSource != "review" ||
				audit.First == nil || !slices.Equal(audit.First.Refs, []string{"m3"}) ||
				audit.Final == nil || audit.Final.Action != "new_to_bot" {
				t.Fatalf("unexpected observation: %s", &out)
			}
			if bytes.Contains(out.Bytes(), []byte("小岚")) || bytes.Contains(out.Bytes(), []byte("栗子南瓜汤")) {
				t.Fatal("observation leaked fixture content")
			}
		})
	}
}

func TestDialogue85E3Offline(t *testing.T) {
	path := "testdata/dialogue-85/inputs.jsonl"
	input, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		reviewBot          bool
		reviewStatus       string
		first, final, path string
		calls              int
		historyAllowed     bool
	}{
		{true, "applied", "reply", "reply", "history_or_memory", 2, true},
		{false, "unavailable", "reply", "reply", "ordinary", 2, true},
		{false, "invalid_answer", "reply", "reply", "ordinary", 2, true},
		{false, "invalid_answer", "reply", "reply", "ordinary", 2, true},
		{true, "applied", "reply", "reply", "ordinary", 2, true},
		{true, "applied", "reply", "reply", "history_or_memory", 2, true},
		{false, "applied", "silent", "silent", "ordinary", 2, true},
		{false, "not_needed", "silent", "silent", "ordinary", 1, true},
		{false, "not_needed", "silent", "silent", "ordinary", 1, true},
		{true, "applied", "reply", "reply", "history_or_memory", 2, true},
		{false, "not_needed", "silent", "silent", "ordinary", 1, false},
		{false, "budget_skipped", "reply", "reply", "ordinary", 1, true},
	}
	var observedRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := int(observedRequests.Add(1))
		index := 0
		for index < len(cases) && n > cases[index].calls {
			n -= cases[index].calls
			index++
		}
		if index >= len(cases) {
			t.Error("request exceeded budget")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		tc := cases[index]
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var wire struct {
			Model string
			State struct {
				TriggerID string `json:"trigger_id"`
				Messages  []struct{ ID, Text, Sender string }
			}
			Questions map[string]struct {
				Instructions string
				Criteria     map[string]string
			}
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Error(err)
			return
		}
		isReview := n == 2
		if wire.Model != "fixture" || req.Header.Get("Authorization") != "" ||
			strings.Contains(string(raw), "acceptableActions") || strings.Contains(string(raw), "budget-review") ||
			strings.Contains(string(raw), "独立核对") != isReview {
			t.Errorf("unexpected request shape in case %d stage %d", index, n)
		}
		if isReview && strings.Contains(string(raw), "本周读书会") {
			t.Error("review retained unrelated pre-turn text")
		}
		if !tc.historyAllowed && len(wire.State.Messages) != 1 {
			t.Error("history authorization was bypassed")
		}
		if isReview && tc.reviewStatus == "unavailable" {
			http.Error(w, "PRIVATE_TEST_ERROR", http.StatusBadGateway)
			return
		}
		if isReview && tc.reviewStatus == "invalid_answer" && index != 3 {
			fmt.Fprint(w, `{"answers":{}}`)
			return
		}
		action, route := "to_other", "ordinary"
		if !isReview && tc.first == "reply" {
			action, route = "new_to_bot", "recall_without_need"
		}
		if isReview && tc.reviewBot {
			action, route = "new_to_bot", tc.path
		}
		if isReview && index == 3 {
			route = "invalid_control"
		}
		_, hasHumanRecipientQuestion := wire.Questions["human_recipient_evidence"]
		writeSystemOneParticipation(t, w, action, route, "", wire.State.TriggerID, hasHumanRecipientQuestion, nil, raw)
	}))
	defer server.Close()
	budget := 0
	for _, tc := range cases {
		budget += tc.calls
	}
	var out bytes.Buffer
	err = runExperiment(t.Context(), []string{"--variant", "E3", "--mode", "stub", "--model", "fixture", "--endpoint", server.URL,
		"--max-requests", strconv.Itoa(budget), "--turn-inputs", path, "--approved-dataset-sha256", fmt.Sprintf("%x", sha256.Sum256(input))}, &out)
	if err != nil {
		t.Fatalf("evaluate: %v\n%s", err, &out)
	}
	if strings.Contains(out.String(), "PRIVATE_TEST_ERROR") || strings.Contains(out.String(), "你知道我喜欢吃什么") {
		t.Fatal("observation leaked model bodies or chat text")
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != len(cases) || int(observedRequests.Load()) != budget {
		t.Fatalf("rows=%d, dispatched=%d, want %d and %d", len(lines), observedRequests.Load(), len(cases), budget)
	}
	for i, tc := range cases {
		var row struct {
			FirstAction, Action, ReplyPath, BoundReplyID, Policy, ObservationKind string
			Requests                                                              int
			Dialogue                                                              struct {
				ReviewStatus string `json:"review_status"`
				FinalStage   string `json:"final_stage"`
			}
		}
		if err := json.Unmarshal([]byte(lines[i]), &row); err != nil {
			t.Fatal(err)
		}
		if row.Requests != tc.calls || row.Dialogue.ReviewStatus != tc.reviewStatus ||
			row.FirstAction != tc.first || row.Action != tc.final || row.ReplyPath != tc.path ||
			row.BoundReplyID != "" || row.Policy == "" || row.ObservationKind != "stub" ||
			(row.Dialogue.FinalStage == "review") != (tc.reviewStatus == "applied") {
			t.Errorf("case %d: got %+v, expected %+v", i, row, tc)
		}
		t.Logf("E3_OBSERVATION %s", lines[i])
	}
}

func TestEmbeddedDialogueConsistencyMatchesSyntheticPreview(t *testing.T) {
	payloads := make(chan string, 128)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var req struct {
			State struct {
				Trigger string `json:"trigger_id"`
			}
			Questions map[string]json.RawMessage
		}
		if json.Unmarshal(raw, &req) != nil || req.State.Trigger == "" {
			t.Error("missing trigger in SystemOne request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		payloads <- string(raw)
		_, hasHumanRecipientQuestion := req.Questions["human_recipient_evidence"]
		writeSystemOneParticipation(t, w, "to_other", "ordinary", "", req.State.Trigger, hasHumanRecipientQuestion, nil, raw)
	}))
	defer server.Close()
	collect := func() []string {
		var calls []string
		for len(payloads) > 0 {
			calls = append(calls, <-payloads)
		}
		return calls
	}
	var out bytes.Buffer
	args := []string{"--variant", "E3", "--mode", "stub", "--model", "fixture", "--endpoint", server.URL,
		"--max-requests", "64", "--turn-inputs", syntheticdata.DialogueConsistency}
	if err := runExperiment(t.Context(), args, &out); err != nil {
		t.Fatalf("E3: %v", err)
	}
	e3Requests := collect()
	model, err := infra.NewSystemOneClient(infra.SystemOneConfig{Endpoint: server.URL, Model: "fixture"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	preview := app.NewSyntheticPreview(model, nil, domain.CallIdentity{CallName: "Nagi"}, domain.EngineConfig{})
	regression, err := preview.Regression(t.Context(), contracts.SyntheticRegressionRequest{Dataset: syntheticdata.DialogueConsistency})
	if err != nil {
		t.Fatal(err)
	}
	previewRequests := collect()
	if !slices.Equal(e3Requests, previewRequests) {
		t.Fatalf("the E3 and preview SystemOne payloads differ (%d and %d requests)", len(e3Requests), len(previewRequests))
	}
	if len(regression.Results) != 32 {
		t.Fatalf("preview returned %d cases", len(regression.Results))
	}
	cli := json.NewDecoder(&out)
	for _, result := range regression.Results {
		var row struct {
			ID, Action, Addressee, ReplyPath, BoundSourceID, BoundReplyID string
			Dialogue                                                      domain.DialogueAudit
		}
		if err := cli.Decode(&row); err != nil {
			t.Fatal(err)
		}
		if row.ID != result.ID || row.Action != result.Outcome || row.Addressee != result.Target ||
			row.ReplyPath != result.ReplyPath || row.BoundSourceID != result.BoundSourceID || row.BoundReplyID != result.BoundReplyID ||
			row.Dialogue.DecisionSource != result.DecisionSource || row.Dialogue.ResponseObligation != result.ResponseObligation ||
			row.Dialogue.ReviewVeto != result.ReviewVeto {
			t.Fatalf("E3 and preview decisions differ for %s", result.ID)
		}
	}
	if cli.More() {
		t.Fatal("unexpected extra E3 rows")
	}
}

func TestV41PreferenceDiagnosticProjectsConversationEvidence(t *testing.T) {
	inputFile, err := os.Open("testdata/dialogue-85/v41-inputs.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer inputFile.Close()
	goldFile, err := os.Open("testdata/dialogue-85/v41-gold.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer goldFile.Close()
	inputs, gold := json.NewDecoder(inputFile), json.NewDecoder(goldFile)
	for _, id := range []string{"general-107", "general-108", "general-110"} {
		var sample contracts.SyntheticCase
		var label struct {
			ID             string
			ExpectedOutput struct {
				AcceptableActions, AcceptableAddressees, AcceptableReplyPaths []string
				MemorySubjects                                                []string
				Quality                                                       struct{ Required, Forbidden []string }
			}
		}
		if err := inputs.Decode(&sample); err != nil {
			t.Fatal(err)
		}
		if err := gold.Decode(&label); err != nil {
			t.Fatal(err)
		}
		if sample.ID != id || label.ID != id {
			t.Fatalf("unexpected diagnostic inputs or labels: %s %s", sample.ID, label.ID)
		}
		t.Run(id, func(t *testing.T) {
			prepared, err := app.PrepareSyntheticParticipation(sample, domain.CallIdentity{CallName: "aa"}, domain.EngineConfig{})
			if err != nil {
				t.Fatal(err)
			}
			window, err := prepared.Window()
			if err != nil {
				t.Fatal(err)
			}
			if len(window.Messages) != 3 || window.Messages[0].Sender != window.Messages[2].Sender ||
				window.Messages[1].Sender != window.SelfSender || window.Messages[1].Text != "在呀怎么啦" ||
				!slices.Equal(window.Messages[1].QQ.Replies, []string{"m1"}) ||
				len(window.Interactions) != 1 || len(window.Interactions[0].Turns) != 1 ||
				window.Interactions[0].Turns[0].SourceID != "m1" || window.Interactions[0].Turns[0].ReplyID != "m2" {
				t.Fatalf("missing listener evidence: %+v", window)
			}
			expected := label.ExpectedOutput
			trigger := sample.State.Messages[2]
			wantMentions := 0
			wantSubject := trigger.Sender
			if len(trigger.Mentions) > 0 {
				wantMentions, wantSubject = 1, trigger.Mentions[0]
			}
			if len(window.Messages[2].QQ.Mentions) != wantMentions ||
				wantMentions > 0 && (window.Messages[2].QQ.Mentions[0] == window.SelfSender || window.Messages[2].QQ.Mentions[0] == window.Messages[2].Sender) ||
				!slices.Equal(expected.MemorySubjects, []string{wantSubject}) {
				t.Fatalf("lost distinction between speaker, bot, and queried subject: %+v", window.Messages)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				alias := window.Messages[2].Sender
				category := "food"
				options := map[string]string{"subject_resolution": "resolved", "information_needs.personal_memory": "yes", "memory_action": "recall"}
				if wantMentions > 0 {
					alias = window.Messages[2].QQ.Mentions[0]
					options["mention_roles."+alias] = "referent"
					category = "game"
				}
				options["memory_subjects."+alias] = "yes"
				options["memory_category"] = category
				writeSystemOneParticipation(t, w, "new_to_bot", "ordinary", "", "m3", false, options, raw)
			}))
			defer server.Close()
			model, err := infra.NewSystemOneClient(infra.SystemOneConfig{Endpoint: server.URL, Model: "fixture"}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			preview := app.NewSyntheticPreview(model, nil, domain.CallIdentity{CallName: "aa"}, domain.EngineConfig{})
			result, err := preview.Evaluate(t.Context(), sample)
			if err != nil || result.Status != "complete" || result.BoundSourceID != "" || result.BoundReplyID != "" {
				t.Fatalf("invalid diagnostic result or carried the presence check into the new task: %+v, %v", result, err)
			}
			if !slices.Contains(expected.AcceptableActions, result.Outcome) || !slices.Contains(expected.AcceptableAddressees, result.Target) ||
				!slices.Contains(expected.AcceptableReplyPaths, result.ReplyPath) || result.SubjectResolution != "resolved" ||
				!slices.Equal(expected.MemorySubjects, result.MemorySubjects) {
				t.Fatalf("routing or subject lost: %+v", result)
			}
		})
	}
}
