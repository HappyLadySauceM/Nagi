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

func TestFrozenPublicationScope(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	var raw bytes.Buffer
	rows := []publicationRow{}
	report := publicationReport{digest: pubDigest([]byte("metrics"))}
	small := true
	for i, split := range []string{"tuning", "holdout"} {
		alias := strings.Repeat(fmt.Sprint(i+1), 32)
		fmt.Fprintf(&raw, `{"id":%q,"source":"real","split":%q,"group":%q,"conversation":%q,"expressionFamily":"family%d","aliasVersion":"v1","labelVersion":"v1","input":{"fixture":%d}}`+"\n", alias, split, alias, alias, i, i)
		rows = append(rows, publicationRow{ID: alias, Source: "real", Split: split, Status: "policy_unavailable"})
		report.Strata = append(report.Strata, publicationStratum{Source: "real", Split: split, Count: 1, Status: map[string]int{"policy_unavailable": 1}, InsufficientFocusSample: &small})
	}
	var manifest bytes.Buffer
	if err := runFreeze(nil, bytes.NewReader(raw.Bytes()), &manifest); err != nil {
		t.Fatal(err)
	}
	f, m := write("data", raw.Bytes()), write("manifest", manifest.Bytes())
	digest := pubDigest(raw.Bytes())
	for i := range rows {
		rows[i].DatasetSHA256 = digest
	}
	report.GoldSHA256 = digest
	t.Setenv("NAGI_EVAL_PUBLIC_KEY", "fixture")
	scope := map[string]any{"dataset": "test", "baseURL": "http://127.0.0.1", "datasetSHA256": digest, "metricsSHA256": report.digest, "publicKeySHA256": pubDigest([]byte("fixture")), "expiresAt": "2099-01-01T00:00:00Z", "strata": []string{"real/tuning", "real/holdout"}}
	data, _ := json.Marshal(scope)
	grant := write("approval", data)
	check := func() error {
		return verifyPublicationScope(rows, report, f, m, grant, "http://127.0.0.1", "test", true)
	}
	if err := check(); err != nil {
		t.Fatal(err)
	}
	report.digest = pubDigest([]byte("edited"))
	if check() == nil {
		t.Fatal("accepted edited score report")
	}
	report.digest = scope["metricsSHA256"].(string)
	rows[1].Status = "complete"
	if check() == nil {
		t.Fatal("accepted upgraded coverage")
	}
	rows[1].Status = "policy_unavailable"
	report.GoldSHA256 = pubDigest([]byte("different gold"))
	if check() == nil {
		t.Fatal("accepted unrelated gold")
	}
	report.GoldSHA256 = digest
	scope["strata"] = []string{"real/tuning"}
	data, _ = json.Marshal(scope)
	write("approval", data)
	if check() == nil {
		t.Fatal("accepted unauthorized holdout")
	}
}

func TestPublicationRunScoreRequiresAllLinks(t *testing.T) {
	rows := []publicationRow{{ID: "abc", publicationVersion: publicationVersion{StartedAt: "2026-01-01T00:00:00Z"}}}
	small := true
	value := 0.75
	s := publicationStratum{Source: "real", Split: "holdout", Count: 8, InsufficientFocusSample: &small}
	s.Focus.Macro.F1 = &value
	report := publicationReport{Strata: []publicationStratum{s, {Source: "real", Split: "tuning"}}}
	visible := false
	writes := 0
	scoreID := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			links := []publicationLink{}
			if visible {
				links = append(links, publicationLink{"abc", pubDigest([]byte("dataset/run/abc"))[:32], "run"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "run", "id": "server-run-id", "datasetRunItems": links})
			return
		}
		var b struct{ Batch []publishEvent }
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil || len(b.Batch) != 1 {
			t.Error("invalid run event")
			return
		}
		e := b.Batch[0]
		if e.Body["datasetRunId"] != "server-run-id" || e.Body["name"] != "run.focus_macro_f1.real.holdout" || e.Body["value"] != value {
			t.Error("unexpected run score")
		}
		if writes > 0 && e.Body["id"] != scoreID {
			t.Error("unstable retry score ID")
		}
		scoreID = e.Body["id"].(string)
		writes++
		w.WriteHeader(207)
		fmt.Fprintf(w, `{"errors":[],"successes":[{"id":%q,"status":201}]}`, e.ID)
	}))
	defer server.Close()
	c, err := newLangfuseClient(server.URL, "fixture", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	run := func() error { return c.publishRunScores(t.Context(), "dataset", "run", rows, report) }
	if run() == nil || writes != 0 {
		t.Fatal("published before complete run readback")
	}
	visible = true
	for i := range 2 {
		if err := run(); err != nil || writes != i+1 {
			t.Fatalf("run writes=%d err=%v", writes, err)
		}
	}
}
