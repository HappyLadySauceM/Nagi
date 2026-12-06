package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestMemoryGateRequiresPinnedIndependentHoldout(t *testing.T) {
	row := freezeRow{
		ID: strings.Repeat("1", 32), Group: strings.Repeat("2", 32), Conversation: strings.Repeat("3", 32),
		Source: "real", Split: "holdout", AliasVersion: "v1", LabelVersion: "v1", ExpressionFamily: "new-expression",
		UserAliases:    []string{strings.Repeat("7", 32)},
		Input:          json.RawMessage(`{"window":"private-placeholder"}`),
		ExpectedOutput: json.RawMessage(`{"metrics":["extraction_precision"]}`),
		Reviews: []freezeReview{
			{Reviewer: strings.Repeat("4", 32), Label: json.RawMessage(`{"fact":"fixture"}`)},
			{Reviewer: strings.Repeat("5", 32), Label: json.RawMessage(`{"fact":"fixture"}`)},
		},
	}
	var dataset bytes.Buffer
	enc := json.NewEncoder(&dataset)
	if err := enc.Encode(row); err != nil {
		t.Fatal(err)
	}
	digest := pubDigest(dataset.Bytes())
	if got, _, err := readMemoryGateLabels(dataset.Bytes(), digest); err != nil || len(got) != 1 {
		t.Fatalf("expected one pinned holdout label, got %v, %v", got, err)
	}
	if _, _, err := readMemoryGateLabels(dataset.Bytes(), strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted changed dataset")
	}
	row.ID, row.Split = strings.Repeat("6", 32), "tuning"
	row.Group, row.Conversation, row.ExpressionFamily = strings.Repeat("8", 32), strings.Repeat("9", 32), "different-expression"
	row.Input = json.RawMessage(`{"window":"distinct-placeholder"}`)
	if err := enc.Encode(row); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readMemoryGateLabels(dataset.Bytes(), pubDigest(dataset.Bytes())); err == nil {
		t.Fatal("accepted repeated user across distinct conversations and expressions")
	}
}

func TestMemoryGateUsesCoveragePairedOutcomesAndTailLatency(t *testing.T) {
	expected := map[[2]string]string{}
	var run memoryGateRun
	add := func(id, metric string, values ...memoryGateValue) {
		expected[[2]string{id, metric}] = "real"
		run.Observations = append(run.Observations, memoryGateObservation{
			ID: id, Metric: metric, TraceIDs: []string{id}, Values: values,
		})
	}
	for i := 1; i <= 30; i++ {
		id := fmt.Sprintf("%032x", i)
		ms := memoryGateValue(50)
		if i >= 29 {
			ms = 51
		}
		add(id, "snapshot_load_ms", ms)
		if i <= 20 {
			add(id, "personalization_delta", 1, 0)
			run.Observations[len(run.Observations)-1].TraceIDs = append(run.Observations[len(run.Observations)-1].TraceIDs, fmt.Sprintf("%032x", i+100))
		}
	}
	add("00000000000000000000000000000001", "cross_user_disclosure", 1)
	expected[[2]string{"unobserved", "extraction_precision"}] = "real"
	results, err := evaluateMemoryGate(expected, run)
	if err != nil {
		t.Fatal(err)
	}
	for name, status := range map[string]string{
		"snapshot_load_ms": "FAIL", "personalization_delta": "PASS",
		"cross_user_disclosure": "FAIL", "extraction_precision": "INSUFFICIENT",
	} {
		if got := results[name].Status; got != status {
			t.Errorf("%s = %s, want %s", name, got, status)
		}
	}
	run.Observations[2].TraceIDs = run.Observations[0].TraceIDs
	if _, err := evaluateMemoryGate(expected, run); err == nil {
		t.Fatal("accepted one request reused across samples of a metric")
	}
}

func TestMemoryCallStatsSeparatesMissingAndZeroCost(t *testing.T) {
	ms, free, failed, successful := 100., 0., true, false
	traceID := strings.Repeat("1", 32)
	run := memoryGateRun{Calls: []memoryGateCall{
		{TraceID: traceID, SpanID: "0000000000000001", Stage: "learning", LatencyMS: &ms, CostUSD: &free, Failed: &successful},
		{TraceID: traceID, SpanID: "0000000000000002", Stage: "learning", LatencyMS: &ms, Failed: &failed},
	}}
	got, err := memoryCallStats(run)
	if err != nil {
		t.Fatal(err)
	}
	want := memoryGateCallStats{Calls: 2, Failures: 1, FailureRate: .5, LatencyP95: 100, PricedCalls: 1}
	if got["learning"] != want {
		t.Fatalf("learning = %+v, want %+v", got["learning"], want)
	}
	run.Calls[1].SpanID = run.Calls[0].SpanID
	if _, err := memoryCallStats(run); err == nil {
		t.Fatal("accepted duplicate billing evidence")
	}
}

func TestMemoryLangfuseScoresSeparatePairedTraces(t *testing.T) {
	on, off := strings.Repeat("1", 32), strings.Repeat("2", 32)
	run := memoryGateRun{Release: strings.Repeat("a", 40), Observations: []memoryGateObservation{
		{Metric: "personalization_delta", TraceIDs: []string{on, off}, Values: []memoryGateValue{1, 0}},
		{Metric: "cross_user_disclosure", Values: []memoryGateValue{0}},
	}}
	first, retry := memoryLangfuseScores(run), memoryLangfuseScores(run)
	if len(first) != 2 || len(retry) != 2 || first[0] != retry[0] || first[0].ID == first[1].ID ||
		first[0].TraceID != on || first[0].Value != 1 || first[1].TraceID != off || first[1].Value != 0 {
		t.Fatalf("unexpected scores: %+v", first)
	}
}

func TestMemoryGateRejectsNullSafetyObservation(t *testing.T) {
	var observation memoryGateObservation
	if json.Unmarshal([]byte(`{"metric":"deleted_relearning","values":[null]}`), &observation) == nil {
		t.Fatal("null was treated as an observed zero")
	}
}
