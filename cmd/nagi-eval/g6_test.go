package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

func g6Example() g6Request {
	yes, no := true, false
	deadline, observed, sent := int64(5000), int64(6000), int64(5000)
	return g6Request{RequestID: "r1", Source: "synthetic", Split: "regression", EligibleAtArrival: &yes, Participation: "must_reply", Continuation: &yes, Revoked: &no, State: "terminal", DeadlineMS: &deadline, ObservedMS: &observed, Decision: "reply", Delivery: "sent", ReceiptID: "ack1", DeliveredMS: &sent, ExpectedTarget: "m1", ActualTarget: "m1", ExpectedTopic: "t1", ActualTopic: "t1", HumanValid: &yes, DuplicateReply: &no}
}

func TestG6RequestOutcomes(t *testing.T) {
	yes, no := true, false
	before, late := int64(4999), int64(5001)
	for _, tc := range []struct {
		name                string
		change              func(*g6Request)
		decision, effective counts
		issue               string
	}{
		{"on deadline", func(*g6Request) {}, counts{1, 1}, counts{1, 1}, ""},
		{"non continuation", func(r *g6Request) { r.Continuation = &no }, counts{1, 1}, counts{}, ""},
		{"optional", func(r *g6Request) { r.Participation = "optional" }, counts{}, counts{}, ""},
		{"ineligible", func(r *g6Request) { r.EligibleAtArrival = &no }, counts{}, counts{}, ""},
		{"unmatured WAIT", func(r *g6Request) { r.State = "wait"; r.Decision = "wait"; r.ObservedMS = &before; r.DeliveredMS = nil }, counts{}, counts{}, ""},
		{"expired WAIT", func(r *g6Request) {
			r.State = "wait"
			r.Decision = "wait"
			r.ObservedMS = r.DeadlineMS
			r.Delivery = "none"
			r.DeliveredMS = nil
		}, counts{0, 1}, counts{0, 1}, "deadline_without_terminal"},
		{"revoked before SLA", func(r *g6Request) {
			r.State = "wait"
			r.Revoked = &yes
			r.Decision = "silent"
			r.ObservedMS = &before
			r.DeliveredMS = nil
		}, counts{0, 1}, counts{0, 1}, "revoked_before_completion"},
		{"missing decision", func(r *g6Request) { r.Decision = "" }, counts{0, 1}, counts{0, 1}, "no_reply_decision"},
		{"unknown delivery", func(r *g6Request) { r.Delivery = "unknown" }, counts{1, 1}, counts{0, 1}, "delivery_unconfirmed"},
		{"failed delivery", func(r *g6Request) { r.Delivery = "failed" }, counts{1, 1}, counts{0, 1}, "delivery_failed"},
		{"no receipt", func(r *g6Request) { r.ReceiptID = "" }, counts{1, 1}, counts{0, 1}, "delivery_unconfirmed"},
		{"wrong target", func(r *g6Request) { r.ActualTarget = "m2" }, counts{1, 1}, counts{0, 1}, "target_wrong_or_unknown"},
		{"no topic evidence", func(r *g6Request) { r.ActualTopic = ""; r.ExpectedTopic = "" }, counts{1, 1}, counts{0, 1}, "topic_wrong_or_unknown"},
		{"late", func(r *g6Request) { r.DeliveredMS = &late }, counts{1, 1}, counts{0, 1}, "delivery_late_or_untimed"},
		{"missing delivery time", func(r *g6Request) { r.DeliveredMS = nil }, counts{1, 1}, counts{0, 1}, "delivery_late_or_untimed"},
		{"unreviewed", func(r *g6Request) { r.HumanValid = nil }, counts{1, 1}, counts{0, 1}, "invalid_or_unreviewed"},
		{"irrelevant", func(r *g6Request) { r.HumanValid = &no }, counts{1, 1}, counts{0, 1}, "invalid_or_unreviewed"},
		{"duplicate", func(r *g6Request) { r.DuplicateReply = &yes }, counts{1, 1}, counts{0, 1}, "duplicate_or_unverified"},
		{"duplicate unknown", func(r *g6Request) { r.DuplicateReply = nil }, counts{1, 1}, counts{0, 1}, "duplicate_or_unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := g6Example()
			tc.change(&r)
			s := g6Stats{issues: map[string]int{}}
			s.add(r)
			if s.decision != tc.decision || s.effective != tc.effective || (tc.issue != "" && s.issues[tc.issue] != 1) {
				t.Fatalf("unexpected tally: %+v", s)
			}
		})
	}
}

func TestG6OfflineReportAndExit(t *testing.T) {
	for _, tc := range []struct {
		src, split    string
		n, miss, exit int
	}{
		{"synthetic", "holdout", 210, 0, 3}, {"reconstructed", "holdout", 210, 0, 3}, {"real", "tuning", 210, 0, 3}, {"real", "holdout", 0, 0, 3}, {"real", "holdout", 1, 0, 3}, {"real", "holdout", 200, 0, 0}, {"real", "holdout", 200, 1, 3}, {"real", "holdout", 200, 5, 2}, {"real", "holdout", 200, 7, 2},
	} {
		var input, out bytes.Buffer
		for i := 0; i < tc.n; i++ {
			r := g6Example()
			r.Source = tc.src
			r.Split = tc.split
			r.RequestID = fmt.Sprint(i)
			r.ReceiptID = fmt.Sprint(i)
			if i < tc.miss {
				r.Decision = "silent"
				r.Delivery = "none"
				r.ReceiptID = ""
				r.DeliveredMS = nil
			}
			if err := json.NewEncoder(&input).Encode(r); err != nil {
				t.Fatal(err)
			}
		}
		err := runG6(nil, &input, &out)
		if evalExitCode(err) != tc.exit {
			t.Fatalf("%+v got %v: %s", tc, err, out.String())
		}
		if (tc.src != "real" || tc.split != "holdout" || tc.n == 0) && !strings.Contains(out.String(), "real\tholdout\teffective_continuation\t0\t0\tN/A\tN/A\tN/A") {
			t.Fatal(out.String())
		}
	}
	lo, hi := wilson95(counts{1, 1})
	if math.Abs(lo-.2065493) > .000001 || math.Abs(hi-1) > .000001 {
		t.Fatal(lo, hi)
	}
}

func TestG6StandaloneRepliesCannotMaskMissedContinuations(t *testing.T) {
	var input, out bytes.Buffer
	enc := json.NewEncoder(&input)
	for i := 0; i < 2000; i++ {
		r := g6Example()
		r.Source, r.Split = "real", "holdout"
		r.RequestID, r.ReceiptID = fmt.Sprint(i), fmt.Sprint(i)
		continuation := i < 1000
		r.Continuation = &continuation
		if i < 25 {
			r.Decision, r.Delivery, r.ReceiptID, r.DeliveredMS = "silent", "none", "", nil
		}
		if err := enc.Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := runG6(nil, &input, &out); err != errG6Failed ||
		!strings.Contains(out.String(), "must_reply_decision_recall\t1975\t2000") ||
		!strings.Contains(out.String(), "continuation_decision_recall\t975\t1000") {
		t.Fatalf("unexpected G6 outcome %v: %s", err, &out)
	}
}

func TestG6RejectsInvalidRecordsWithoutPartialReport(t *testing.T) {
	good, err := json.Marshal(g6Example())
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{string(good), `{}`, `{`, strings.Replace(string(good), `"eligibleAtArrival":true`, `"eligibleAtArrival":null`, 1), strings.Replace(string(good), `"deadlineMs":5000`, `"deadlineMs":-1`, 1), strings.Replace(string(good), `"delivery":"sent"`, `"delivery":"typo"`, 1), strings.Replace(string(good), `"requestId":`, `"unused":`, 1)} {
		var out bytes.Buffer
		err := runG6(nil, strings.NewReader(string(good)+"\n"+bad), &out)
		if evalExitCode(err) != 1 || out.Len() != 0 {
			t.Fatalf("unexpected %v: %s", err, out.String())
		}
	}
}

func TestG6ReceiptOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, source, split, delivery string
		exit                          int
	}{
		{"same stratum", "synthetic", "regression", "sent", 1},
		{"across splits", "synthetic", "holdout", "sent", 1},
		{"other source", "reconstructed", "regression", "sent", 3},
		{"unconfirmed", "synthetic", "regression", "unknown", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := g6Example()
			b := a
			b.RequestID, b.Source, b.Split, b.Delivery = "r2", tc.source, tc.split, tc.delivery
			var input, out bytes.Buffer
			for _, record := range []g6Request{a, b} {
				if err := json.NewEncoder(&input).Encode(record); err != nil {
					t.Fatal(err)
				}
			}
			err := runG6(nil, &input, &out)
			if evalExitCode(err) != tc.exit || tc.exit == 1 && out.Len() != 0 {
				t.Fatalf("unexpected %v: %s", err, &out)
			}
		})
	}
}
