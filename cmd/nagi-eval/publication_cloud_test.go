package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishCloudCommand(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err = os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	id := "abcdef"
	hash := pubDigest(pilotInputs)
	rid := "bf380e17-1ec5-475a-94ca-63f000b00750"
	row := map[string]any{"id": id, "runId": rid, "startedAt": "2026-12-03T14:34:26Z", "revision": strings.Repeat("b", 40), "dirty": "true", "datasetSHA256": hash, "destinationSHA256": hash, "source": "synthetic", "split": "regression", "mode": "model", "model": "fixture", "provider": "systemone", "policy": "test", "prompt": "test", "variant": "E0", "maxRequests": 1, "status": "complete", "requests": 1, "payloadSHA256": hash}
	pred := write("pred", row)
	b, _ := os.ReadFile(pred)
	metrics := write("metrics", map[string]any{"schemaVersion": 1, "predictionsSHA256": pubDigest(b), "goldSHA256": hash, "rows": []any{map[string]any{"id": id, "scores": map[string]int{"target_correct": 1}}}})
	var score map[string]any
	var trace, span string
	posts := 0
	reject, wrong := false, false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pk, sk, ok := r.BasicAuth()
		if !ok || pk != "fixture-public" || sk != "fixture-secret" {
			t.Error("incorrect project authentication")
		}
		if r.Method == "POST" {
			posts++
		}
		switch r.URL.Path {
		case "/api/public/v2/datasets/pilot":
			fmt.Fprint(w, `{"id":"ds","name":"pilot","projectId":"project"}`)
		case "/api/public/dataset-items/abcdef":
			fmt.Fprintf(w, `{"id":"abcdef","status":"ACTIVE","datasetId":"ds","metadata":{"datasetSHA256":%q}}`, hash)
		case "/api/public/otel/v1/traces":
			var packet struct {
				ResourceSpans []struct {
					ScopeSpans []struct {
						Spans []struct {
							TraceID, SpanID string
							Attributes      []struct {
								Key   string
								Value struct{ StringValue string }
							}
						}
					}
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&packet); err != nil {
				t.Fatal(err)
			}
			s := packet.ResourceSpans[0].ScopeSpans[0].Spans[0]
			trace, span = s.TraceID, s.SpanID
			attrs := map[string]string{}
			for _, a := range s.Attributes {
				attrs[a.Key] = a.Value.StringValue
			}
			if attrs["langfuse.experiment.item.id"] != id || attrs["langfuse.experiment.id"] != rid || attrs["langfuse.experiment.dataset.id"] != "ds" || attrs["langfuse.experiment.item.root_observation_id"] != span {
				t.Error("incorrect span binding")
			}
			if reject {
				fmt.Fprint(w, `{"partialSuccess":{"rejectedSpans":"1"}}`)
			} else {
				fmt.Fprint(w, `{}`)
			}
		case "/api/public/scores":
			var bat []map[string]any
			if err := json.NewDecoder(r.Body).Decode(&bat); err != nil {
				t.Fatal(err)
			}
			score = bat[0]
			if score["traceId"] != trace || score["observationId"] != span || score["name"] != "semantic.target_correct" || score["value"] != float64(1) {
				t.Error("incorrect published score")
			}
			w.WriteHeader(202)
			fmt.Fprint(w, `{"message":"Accepted"}`)
		case "/api/public/experiment-items":
			if r.URL.Query().Get("experimentId") != rid {
				t.Error("unscoped readback")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"traceId": trace, "experimentId": rid, "experimentName": "diagnostic-E0-" + rid, "experimentDatasetId": "ds", "experimentItemId": id, "scores": []any{map[string]any{"id": score["id"], "name": score["name"], "value": !wrong}}}}})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("NAGI_EVAL_PUBLIC_KEY", "fixture-public")
	t.Setenv("NAGI_EVAL_SECRET_KEY", "fixture-secret")
	args := []string{"--api", "cloud-v4", "--dataset", "pilot", "--predictions", pred, "--metrics", metrics, "--base-url", server.URL}
	var out bytes.Buffer
	call := func(flag string) error { out.Reset(); return runPublication(t.Context(), append(args, flag), &out) }
	if err := call("--upload"); err != nil || posts != 2 || !strings.Contains(out.String(), "verified items=1 scores=1") {
		t.Fatalf("upload %s %v", out.String(), err)
	}
	if err := call("--readback"); err != nil || posts != 2 {
		t.Fatalf("readback %v; posts=%d", err, posts)
	}
	wrong = true
	if err := call("--readback"); err == nil || posts != 2 {
		t.Fatal("score mismatch accepted")
	}
	reject = true
	if err := call("--upload"); err == nil || posts != 3 {
		t.Fatal("rejected OTLP partial success accepted")
	}
}
