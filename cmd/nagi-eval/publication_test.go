package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicationRetryAfterAmbiguousRunItem(t *testing.T) {
	dir := t.TempDir()
	datasetHash := pubDigest(pilotInputs)
	pred := fmt.Sprintf(`{"id":"abcdef","runId":"550e8400-e29b-41d4-a716-446655440000","startedAt":"2026-01-02T03:04:05Z","revision":"%s","dirty":"false","datasetSHA256":"%s","destinationSHA256":"%s","source":"synthetic","split":"regression","mode":"stub","variant":"E0","model":"fixture-model","provider":"local","policy":"policy-v1","prompt":"prompt-v1","maxRequests":1,"maxOutputTokens":512,"status":"complete","requests":1,"payloadSHA256":"%s","private":"body-must-stay-local"}`, strings.Repeat("b", 40), datasetHash, datasetHash, datasetHash)
	p, m := filepath.Join(dir, "p"), filepath.Join(dir, "m")
	report := fmt.Sprintf(`{"schemaVersion":1,"predictionsSHA256":%q,"goldSHA256":%q,"rows":[{"id":"abcdef","scores":{"target_correct":1,"action_correct":0}}]}`, pubDigest([]byte(pred)), datasetHash)
	if err := os.WriteFile(p, []byte(pred), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m, []byte(report), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--dataset", "pilot", "--predictions", p, "--metrics", m}
	var out bytes.Buffer
	if err := runPublication(t.Context(), args, &out); err != nil || !strings.Contains(out.String(), "items=1 scores=2") {
		t.Fatalf("dry-run %s %v", out.String(), err)
	}
	var link publicationLink
	var visible bool
	creates := 0
	events := map[string]publishEvent{}
	var reject bool
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pub, secret, ok := r.BasicAuth()
		if !ok || pub != "public-fixture" || secret != "secret-fixture" {
			t.Error("wrong auth")
		}
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte("body-must-stay-local")) {
			t.Error("sent private data")
		}
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/public/datasets/pilot/runs/"):
			if !visible {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"name": link.DatasetRunName, "datasetRunItems": []publicationLink{link}})
		case r.Method == "GET" && r.URL.Path == "/api/public/dataset-items/abcdef":
			fmt.Fprintf(w, `{"id":"abcdef","datasetName":"pilot","status":"ACTIVE","metadata":{"datasetSHA256":%q}}`, datasetHash)
		case r.Method == "POST" && r.URL.Path == "/api/public/ingestion":
			var batch struct{ Batch []publishEvent }
			if err := json.Unmarshal(body, &batch); err != nil {
				t.Error(err)
			}
			ack := []map[string]any{}
			for _, e := range batch.Batch {
				if old, ok := events[e.ID]; ok {
					a, _ := json.Marshal(old)
					b, _ := json.Marshal(e)
					if !bytes.Equal(a, b) {
						t.Error("changed retry payload")
					}
				}
				events[e.ID] = e
				ack = append(ack, map[string]any{"id": e.ID, "status": 201})
			}
			w.WriteHeader(207)
			if reject {
				fmt.Fprint(w, `{"successes":[],"errors":[{"status":400}]}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"successes": ack, "errors": []any{}})
		case r.Method == "POST" && r.URL.Path == "/api/public/dataset-run-items":
			var b struct{ RunName, TraceID, DatasetItemID string }
			if err := json.Unmarshal(body, &b); err != nil {
				t.Error(err)
			}
			creates++
			link = publicationLink{b.DatasetItemID, b.TraceID, b.RunName}
			w.WriteHeader(503)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer s.Close()
	t.Setenv("NAGI_EVAL_PUBLIC_KEY", "public-fixture")
	t.Setenv("NAGI_EVAL_SECRET_KEY", "secret-fixture")
	args = append(args, "--upload", "--base-url", s.URL, "--ledger", filepath.Join(dir, "ledger"))
	runOnce := func() error { return run(t.Context(), append([]string{"publish"}, args...)) }
	reject = true
	if err := runOnce(); err == nil || creates != 0 {
		t.Fatalf("rejected ingestion err=%v creates=%d", err, creates)
	}
	reject = false
	if err := runOnce(); err == nil || creates != 1 {
		t.Fatalf("lost ack err=%v creates=%d", err, creates)
	}
	if err := runOnce(); err == nil || creates != 1 {
		t.Fatalf("invisible run link err=%v creates=%d", err, creates)
	}
	visible = true
	if err := runOnce(); err != nil || creates != 1 || len(events) != 3 {
		t.Fatalf("reconciled err=%v creates=%d events=%d", err, creates, len(events))
	}
	names := map[string]float64{}
	for _, e := range events {
		switch e.Type {
		case "trace-create":
			if e.Body["id"] != link.TraceID || e.Body["release"] != strings.Repeat("b", 40) {
				t.Fatal("unbound trace")
			}
		case "score-create":
			if e.Body["traceId"] != link.TraceID {
				t.Fatal("unbound score")
			}
			names[e.Body["name"].(string)] = e.Body["value"].(float64)
		default:
			t.Error("unexpected event")
		}
	}
	if len(names) != 2 || names["semantic.target_correct"] != 1 {
		t.Errorf("scores: %v", names)
	}
	if v, ok := names["decision.action_correct"]; !ok || v != 0 {
		t.Error("missing zero score")
	}
	if _, _, _, err := readPublication([]byte(pred+"\n"), []byte(report)); err == nil {
		t.Fatal("accepted scores for different predictions")
	}
}
