package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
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
)

func TestExperimentProductionReplay(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var req struct {
			Model    string
			Messages []struct{ Role, Content string }
			Max      int `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if r.Header.Get("Authorization") != "" || req.Model != "test-scene" || req.Max != 512 || len(req.Messages) != 2 || !strings.Contains(req.Messages[1].Content, "current_message") || (strings.Contains(req.Messages[1].Content, "acceptableTargets") || strings.Contains(req.Messages[1].Content, "expectedRecipient")) {
			t.Error("unexpected request shape or credentials")
		}
		switch n {
		case 1:
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"primary_scene\":\"A01\",\"target\":\"self_agent\",\"message_state\":\"complete\",\"control\":\"none\",\"already_resolved\":0,\"confidence\":1}"}}],"usage":{"prompt_tokens":110,"completion_tokens":20}}`)
		case 2:
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"target\":\"human\"}"}}]}`)
		case 3:
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"target\":\"other_agent\"}"}}]}`)
		default:
			http.Error(w, "private reply body", http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	var out bytes.Buffer
	args := []string{"--mode", "stub", "--model", "test-scene", "--endpoint", srv.URL, "--max-requests", "4"}
	err := runExperiment(context.Background(), args, &out)
	if err == nil || calls.Load() != 4 || strings.Contains(out.String(), "private reply body") || strings.Contains(out.String(), "蓝珠") {
		t.Fatalf("unexpected run: %v", err)
	}
	dec := json.NewDecoder(&out)
	var total, dispatched int
	for {
		var row struct {
			ID, RunID, Source, Split, Mode, Action, Target, Status, DatasetSHA256, PayloadSHA256 string
			Requests                                                                             int
			InputTokens                                                                          *int64
		}
		err := dec.Decode(&row)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		total++
		dispatched += row.Requests
		if row.RunID == "" || row.Source != "synthetic" || row.Split != "regression" || row.Mode != "stub" || len(row.DatasetSHA256) != 64 {
			t.Fatal(row)
		}
		switch total {
		case 1:
			if row.Target != "self_agent" || row.Action != "reply" || row.Status != "complete" || len(row.PayloadSHA256) != 64 || row.InputTokens == nil || *row.InputTokens != 110 {
				t.Fatal(row)
			}
		case 2:
			if row.Target != "human" || row.Action != "unavailable" || row.Status != "partial" {
				t.Fatal(row)
			}
		case 3:
			if row.Target != "unavailable" || row.Action != "unavailable" {
				t.Fatal(row)
			}
		case 4:
			if row.Status != "request_failed" || row.InputTokens != nil {
				t.Fatal(row)
			}
		default:
			if row.Status != "budget_skipped" || row.Requests != 0 {
				t.Fatal(row)
			}
		}
	}
	if total != 12 || dispatched != 4 {
		t.Fatal(total, dispatched)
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
		if err != nil {
			t.Fatal(err)
		}
		var row struct{ ID, StartedAt, Variant, Source, Split, DatasetSHA256, Target, Action, PromptHash string }
		if err := json.Unmarshal(out.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		if _, err := time.Parse(time.RFC3339Nano, row.StartedAt); err != nil || !strings.HasSuffix(row.StartedAt, "Z") {
			t.Fatal(row.StartedAt)
		}
		if row.ID != id || row.Source != "real" || row.Split != "holdout" || row.Variant != variant || row.DatasetSHA256 != digest || row.Target != "self_agent" || row.Action != "reply" || variant == "E2" && row.PromptHash == "" {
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

func TestExperimentReevaluation(t *testing.T) {
	id := strings.Repeat("a", 32)
	window := fmt.Sprintf(`{"id":%q,"messages":[{"id":"m1","atMs":0,"sender":"a","text":"origin"},{"id":"m2","atMs":1,"sender":"b","text":"older evidence"},{"id":"m3","atMs":2,"sender":"c","text":"fresh answer","replyTo":"m1"}],"triggerId":"m1","decisionAtMs":3,"reevaluation":true,"newEvidenceIds":["m3"]}`, id)
	cases, err := pilotSnapshots([]byte(window))
	if err != nil {
		t.Fatal(err)
	}
	in := cases[0].Input
	if in.Task.Message.Text != "origin" || len(in.Recent) != 0 || len(in.Request.Delta) != 1 || in.Request.Delta[0].Text != "fresh answer" {
		t.Fatal("trigger/history/delta changed")
	}
	for _, bad := range []string{strings.Replace(window, `["m3"]`, `["m1"]`, 1), strings.Replace(window, `["m3"]`, `["absent"]`, 1), strings.Replace(window, `["m3"]`, `["m3","m2"]`, 1), strings.Replace(window, `"reevaluation":true`, `"reevaluation":false`, 1)} {
		if _, err := pilotSnapshots([]byte(bad)); err == nil {
			t.Fatal("accepted invalid window")
		}
	}
	data := fmt.Sprintf(`{"id":%q,"source":"synthetic","split":"regression","group":%q,"conversation":%q,"expressionFamily":"w","aliasVersion":"v1","labelVersion":"v1","input":%s}`, id, id, id, window) + "\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "window.jsonl")
	manifest := filepath.Join(dir, "manifest.json")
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
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 {
			t.Error("invalid model request")
			return
		}
		var sent struct {
			Trigger  string   `json:"trigger_id"`
			Evidence []string `json:"new_evidence_ids"`
			Messages []struct{ ID string }
		}
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &sent); err != nil || sent.Trigger != "m1" || len(sent.Messages) != 3 || len(sent.Evidence) != 1 || sent.Evidence[0] != "m3" {
			t.Error("model did not see original trigger and new evidence")
		}
		answer := `{"schema_version":"intent-semantic-v3","primary_scene":"A01","target":"self_agent","speech_act":"question","focus_relation":"none","focus_candidate_id":"","message_state":"complete","response_need":"none","topic_relation":"same_topic","resolution":"resolved","incremental_value":"redundant","control":"none","evidence_message_ids":["m3"],"confidence":1}`
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	}))
	defer srv.Close()
	for _, variant := range []string{"E0", "E2"} {
		var out bytes.Buffer
		args := []string{"--mode", "stub", "--variant", variant, "--endpoint", srv.URL, "--model", "test", "--max-requests", "1", "--dataset-file", path, "--manifest", manifest, "--approved-dataset-sha256", fmt.Sprintf("%x", sha256.Sum256([]byte(data)))}
		err := runExperiment(context.Background(), args, &out)
		var row struct {
			Status, Action string
			Requests       int
		}
		if e := json.Unmarshal(out.Bytes(), &row); e != nil {
			t.Fatal(e)
		}
		if variant == "E0" {
			if err == nil || row.Status != "reevaluation_unsupported" || row.Requests != 0 || calls.Load() != 0 {
				t.Fatal(err, row)
			}
		} else if err != nil || row.Status != "complete" || row.Action != "silent" || row.Requests != 1 || calls.Load() != 1 {
			t.Fatal(err, row)
		}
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
	}{{"E0", "jev", "test", false, "systemone", 1}, {"E2", "jev", "test", false, "systemone", 1}, {"E2", "jev", "decision-model-preview", true, "", 0}, {"E2", "openai-compatible", "test", true, "openai_image_url", 1}} {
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
		if err != nil || !bytes.Contains(body, []byte("source_id")) || !bytes.Contains(body, []byte("reply_path")) {
			t.Errorf("missing production window or reply path: %v", err)
		}
		raw := `{"relation":"same_speaker_continuation","response_need":"needed","recipient_evidence":"turn","candidate_id":"i1","message_state":"complete","resolution":"unresolved","incremental_value":"useful","control":"none","ambiguity_preference":"none","refs":["m3","m1","m2"],"reply_path":"ordinary"}`
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, raw)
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
		!slices.Equal(row.EvidenceMessageIDs, []string{"follow", "first", "answer"}) || !slices.Equal(row.QuotedMessageIDs, []string{"answer"}) ||
		row.DeliveredReply != nil {
		t.Fatalf("unexpected replay result %+v", row)
	}
}
