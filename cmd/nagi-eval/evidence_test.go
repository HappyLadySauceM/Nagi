package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func syntheticSourceRequest() sourceRequest {
	yes, no, sla := true, false, int64(1000)
	arrival := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	label := evidenceLabel{Participation: "must_reply", Continuation: &yes, ExpectedTarget: "private-target", ExpectedTopic: "private-topic"}
	return sourceRequest{Authorized: true, BotID: 1, Request: "private-request", Group: "private-group", Conversation: "private-conversation", Messages: []string{"private-origin", "private-fragment"}, Source: "synthetic", Split: "regression", ExpressionFamily: "echo", LabelVersion: "example-v1", ArrivedAt: arrival, ObservedAt: arrival.Add(time.Second), DeadlineMS: &sla, Eligible: &yes, ArrivalEvidence: "private-ledger-entry", State: "wait", Revoked: &no, Decision: "wait", Delivery: "none", ExpectedOutput: &label, Reviews: []sourceReview{{"private-a", label}, {"private-b", label}}}
}
func projectSource(t *testing.T, rows ...sourceRequest) (bytes.Buffer, error) {
	t.Helper()
	var in, out bytes.Buffer
	for _, r := range rows {
		if err := json.NewEncoder(&in).Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	err := runEvidence([]string{"prepare", "synthetic-k1"}, &in, &out, bytes.Repeat([]byte{1}, 32))
	return out, err
}

func TestEvidenceSourceToScore(t *testing.T) {
	r := syntheticSourceRequest()
	data, err := projectSource(t, r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(data.String(), "private-") || strings.Contains(data.String(), "2026-") {
		t.Fatalf("raw source information exposed")
	}
	repeat, err := projectSource(t, r)
	if err != nil || !bytes.Equal(data.Bytes(), repeat.Bytes()) {
		t.Fatal("unstable projection")
	}
	m, err := makeFreezeManifest(bytes.NewReader(data.Bytes()))
	if err != nil || m.Coverage["synthetic/regression"] != (freezeCoverage{1, 1, 1}) {
		t.Fatalf("manifest: %+v, %v", m, err)
	}
	var g6, score bytes.Buffer
	if err := runEvidence([]string{"g6"}, &data, &g6, nil); err != nil {
		t.Fatal(err)
	}
	var g g6Request
	if err := json.Unmarshal(g6.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	if *g.ObservedMS != *g.DeadlineMS || g.ReceiptID != "" || g.ExpectedTarget == "" || g.Source != "synthetic" {
		t.Fatalf("projection: %+v", g)
	}
	if err := runG6(nil, &g6, &score); err != errG6Insufficient || !strings.Contains(score.String(), "synthetic\tregression\teffective_continuation\t0\t1") {
		t.Fatalf("score: %v %s", err, score.String())
	}
}

func TestEvidenceUnknownBlocksEntireBatch(t *testing.T) {
	known := syntheticSourceRequest()
	unknown := known
	unknown.Request = "another"
	unknown.Messages = []string{"another-origin"}
	unknown.Eligible, unknown.Revoked, unknown.ExpectedOutput, unknown.DeadlineMS = nil, nil, nil, nil
	unknown.ArrivalEvidence = ""
	unknown.ObservedAt = time.Time{}
	data, err := projectSource(t, known, unknown)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(data.String(), `"eligibleAtArrival":null`) {
		t.Fatal("lost unknown eligibility")
	}
	var out bytes.Buffer
	err = runEvidence([]string{"g6"}, &data, &out, nil)
	if err == nil || !strings.Contains(err.Error(), "unknown_eligibility=1 unlabeled=1 unknown_revocation=1 missing_window=1") || out.Len() != 0 {
		t.Fatalf("partial cohort: %v %q", err, out.String())
	}
}

func TestEvidenceRejectsUnverifiedSource(t *testing.T) {
	for _, edit := range []func(*sourceRequest){func(r *sourceRequest) { r.Authorized = false }, func(r *sourceRequest) { r.ArrivalEvidence = "" }, func(r *sourceRequest) { r.ObservedAt = r.ArrivedAt.Add(-time.Second) }, func(r *sourceRequest) { r.Receipt = "unconfirmed" }, func(r *sourceRequest) { r.Reviews[1].Reviewer = r.Reviews[0].Reviewer }} {
		r := syntheticSourceRequest()
		edit(&r)
		out, err := projectSource(t, r)
		if err == nil || out.Len() != 0 {
			t.Fatalf("accepted invalid source: %q", out.String())
		}
	}
	r := syntheticSourceRequest()
	duplicate := r
	duplicate.Request = "separate"
	out, err := projectSource(t, r, duplicate)
	if err == nil || out.Len() != 0 {
		t.Fatal("member counted twice")
	}
}
