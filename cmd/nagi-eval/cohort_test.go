package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvidenceCohortBindsBlindInputAndFrozenArrival(t *testing.T) {
	var arrival bytes.Buffer
	const src = `{"authorized":true,"botId":3,"request":"origin:8","group":"g","conversation":"c","messages":["8"],"source":"synthetic","split":"regression","expressionFamily":"q","labelVersion":"v1","arrivedAt":"2026-01-01T00:00:00Z","observedAt":"2026-01-01T00:00:01Z","deadlineMs":1000,"eligibleAtArrival":true,"arrivalEvidence":"proof","revoked":false,"state":"terminal","decision":"silent","delivery":"none"}`
	if err := runEvidence([]string{"prepare", "v1"}, strings.NewReader(src), &arrival, bytes.Repeat([]byte("x"), 32)); err != nil {
		t.Fatal(err)
	}
	var row freezeRow
	if err := json.Unmarshal(arrival.Bytes(), &row); err != nil {
		t.Fatal(err)
	}
	origin := row.Evidence.Members[0]
	row.Evidence = nil
	row.Input, _ = json.Marshal(map[string]any{"id": row.ID, "triggerId": origin, "decisionAtMs": 0, "messages": []map[string]any{{"id": origin, "sender": "u", "text": "hello", "atMs": 0}}})
	row.ExpectedOutput = json.RawMessage(`{"participation":"must_reply","continuation":true,"acceptableActions":["reply"],"note":"GOLD_ONLY"}`)
	row.Reviews = []freezeReview{{Reviewer: strings.Repeat("a", 32), Label: json.RawMessage(`{"note":"REVIEW_ONLY"}`)}}
	wire, _ := json.Marshal(row)
	combined, err := combineCohort(arrival.Bytes(), wire)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dataset := filepath.Join(dir, "cohort")
	manifest := filepath.Join(dir, "manifest")
	if err = os.WriteFile(dataset, combined, 0600); err != nil {
		t.Fatal(err)
	}
	m, err := makeFreezeManifest(bytes.NewReader(combined))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err = runFreeze(nil, bytes.NewReader(combined), &buf); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(manifest, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	batch, _, err := experimentBatch(dataset, manifest, m.DatasetSHA256)
	if err != nil || len(batch) != 1 {
		t.Fatal(err)
	}
	blind, _ := json.Marshal(batch[0].semantic)
	if !bytes.Contains(blind, []byte("hello")) || bytes.Contains(blind, []byte("ONLY")) || bytes.Contains(blind, []byte("eligibleAtArrival")) {
		t.Fatal("model projection crossed evidence boundary")
	}
	var got freezeRow
	if err = json.Unmarshal(combined, &got); err != nil {
		t.Fatal(err)
	}
	if got.Evidence.G6.Decision != "" || got.Evidence.G6.EligibleAtArrival == nil || len(got.Reviews) != 1 || *got.InboundCount != 1 {
		t.Fatal("incorrect frozen projection")
	}
	for _, bad := range [][]byte{bytes.Replace(wire, []byte(row.ID), []byte(strings.Repeat("f", 32)), 1), append(append([]byte{}, wire...), append([]byte("\n"), wire...)...), bytes.Replace(wire, []byte(origin), []byte("unrelated"), 1), bytes.Replace(wire, []byte(`"split":"regression"`), []byte(`"split":"holdout"`), 1)} {
		if _, err := combineCohort(arrival.Bytes(), bad); err == nil {
			t.Fatal("accepted conflicting identity")
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "prepared"), arrival.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	labels := filepath.Join(dir, "labels")
	if err := os.WriteFile(labels, wire, 0600); err != nil {
		t.Fatal(err)
	}
	if err := runCohort([]string{filepath.Join(dir, "prepared"), labels, labels}); err == nil {
		t.Fatal("replaced existing source")
	}
	after, _ := os.ReadFile(labels)
	if !bytes.Equal(after, wire) {
		t.Fatal("source changed")
	}
}
