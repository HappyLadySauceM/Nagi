package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
)

var errG6Failed = errors.New("G6: FAIL")
var errG6Insufficient = errors.New("G6: INSUFFICIENT")

type g6Request struct {
	RequestID         string `json:"requestId"`
	Source            string `json:"source"`
	Split             string `json:"split"`
	EligibleAtArrival *bool  `json:"eligibleAtArrival"`
	Participation     string `json:"participation"`
	Continuation      *bool  `json:"continuation"`
	Revoked           *bool  `json:"revoked"`
	State             string `json:"state"`
	ObservedMS        *int64 `json:"observedMs"`
	DeadlineMS        *int64 `json:"deadlineMs"`
	Decision          string `json:"decision"`
	Delivery          string `json:"delivery"`
	ReceiptID         string `json:"receiptId"`
	DeliveredMS       *int64 `json:"deliveredMs"`
	ExpectedTarget    string `json:"expectedTarget"`
	ActualTarget      string `json:"actualTarget"`
	ExpectedTopic     string `json:"expectedTopic"`
	ActualTopic       string `json:"actualTopic"`
	HumanValid        *bool  `json:"humanValid"`
	DuplicateReply    *bool  `json:"duplicateReply"`
}

func (r g6Request) validate() error {
	if strings.TrimSpace(r.RequestID) == "" || !slices.Contains([]string{"real", "reconstructed", "synthetic"}, r.Source) || !slices.Contains([]string{"holdout", "tuning", "regression"}, r.Split) {
		return errors.New("need requestId, source and split")
	}
	if r.EligibleAtArrival == nil || r.Continuation == nil || r.Revoked == nil || !slices.Contains([]string{"must_reply", "optional", "must_be_silent"}, r.Participation) {
		return errors.New("need arrival eligibility, participation, continuation and revocation")
	}
	if !slices.Contains([]string{"terminal", "wait", "pending"}, r.State) || r.ObservedMS == nil || *r.ObservedMS < 0 || r.DeadlineMS == nil || *r.DeadlineMS <= 0 {
		return errors.New("need state, nonnegative observation time and positive deadline")
	}
	if !slices.Contains([]string{"", "unknown", "reply", "wait", "silent"}, r.Decision) || !slices.Contains([]string{"", "none", "unknown", "failed", "sent"}, r.Delivery) {
		return errors.New("invalid decision or delivery")
	}
	if r.DeliveredMS != nil && (*r.DeliveredMS < 0 || *r.DeliveredMS > *r.ObservedMS) {
		return errors.New("delivery time outside observation window")
	}
	return nil
}

type g6Stats struct {
	decision, continuationDecision, effective                    counts
	requests, ineligible, notRequired, pending, expired, revoked int
	issues                                                       map[string]int
}

func (s *g6Stats) add(r g6Request) {
	s.requests++
	if !*r.EligibleAtArrival {
		s.ineligible++
		return
	}
	if r.Participation != "must_reply" {
		s.notRequired++
		return
	}
	if *r.Revoked {
		s.revoked++
	}
	if r.State != "terminal" && !*r.Revoked {
		if *r.ObservedMS < *r.DeadlineMS {
			s.pending++
			return
		}
		s.expired++
	}
	replied := r.Decision == "reply"
	s.decision.total++
	if replied {
		s.decision.hits++
	}
	if !*r.Continuation {
		return
	}
	s.continuationDecision.total++
	if replied {
		s.continuationDecision.hits++
	}
	s.effective.total++
	valid := true
	check := func(ok bool, issue string) {
		if !ok {
			valid = false
			s.issues[issue]++
		}
	}
	check(!*r.Revoked, "revoked_before_completion")
	check(r.State == "terminal" || *r.Revoked, "deadline_without_terminal")
	check(replied, "no_reply_decision")
	check(r.Delivery == "sent" && strings.TrimSpace(r.ReceiptID) != "", "delivery_unconfirmed")
	check(r.Delivery != "failed", "delivery_failed")
	check(strings.TrimSpace(r.ExpectedTarget) != "" && r.ExpectedTarget == r.ActualTarget, "target_wrong_or_unknown")
	check(strings.TrimSpace(r.ExpectedTopic) != "" && r.ExpectedTopic == r.ActualTopic, "topic_wrong_or_unknown")
	check(r.DeliveredMS != nil && *r.DeliveredMS <= *r.DeadlineMS, "delivery_late_or_untimed")
	check(r.HumanValid != nil && *r.HumanValid, "invalid_or_unreviewed")
	check(r.DuplicateReply != nil && !*r.DuplicateReply, "duplicate_or_unverified")
	if valid {
		s.effective.hits++
	}
}

func wilson95(c counts) (low, high float64) {
	const z = 1.959963984540054
	n := float64(c.total)
	p := float64(c.hits) / n
	center := p + z*z/(2*n)
	half := z * math.Sqrt(p*(1-p)/n+z*z/(4*n*n))
	denom := 1 + z*z/n
	return max(0, (center-half)/denom), min(1, (center+half)/denom)
}

func runG6(args []string, input io.Reader, output io.Writer) error {
	if len(args) != 0 {
		return errors.New("usage: nagi-eval g6 < requests.jsonl")
	}
	dec := json.NewDecoder(input)
	dec.DisallowUnknownFields()
	seen := map[string]bool{}
	seenReceipts := map[[2]string]bool{}
	table := map[string]*g6Stats{"real\tholdout": {issues: map[string]int{}}}
	for row := 1; ; row++ {
		var r g6Request
		err := dec.Decode(&r)
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("row %d: invalid G6 JSON record", row)
		}
		if err := r.validate(); err != nil {
			return fmt.Errorf("row %d: %w", row, err)
		}
		if seen[r.RequestID] {
			return fmt.Errorf("row %d: repeated logical request", row)
		}
		seen[r.RequestID] = true
		if receipt := strings.TrimSpace(r.ReceiptID); r.Delivery == "sent" && receipt != "" {
			identity := [2]string{r.Source, receipt}
			if seenReceipts[identity] {
				return fmt.Errorf("row %d: confirmed receipt assigned to multiple requests", row)
			}
			seenReceipts[identity] = true
		}
		key := r.Source + "\t" + r.Split
		if table[key] == nil {
			table[key] = &g6Stats{issues: map[string]int{}}
		}
		table[key].add(r)
	}
	keys := make([]string, 0, len(table))
	for key := range table {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var report strings.Builder
	fmt.Fprintln(&report, "source\tsplit\tmetric\tnumerator\tdenominator\testimate\twilson95_low\twilson95_high")
	for _, key := range keys {
		s := table[key]
		for _, metric := range []struct {
			name string
			c    counts
		}{{"effective_continuation", s.effective}, {"must_reply_decision_recall", s.decision}, {"continuation_decision_recall", s.continuationDecision}} {
			fmt.Fprintf(&report, "%s\t%s\t%d\t%d\t", key, metric.name, metric.c.hits, metric.c.total)
			if metric.c.total == 0 {
				fmt.Fprintln(&report, "N/A\tN/A\tN/A")
				continue
			}
			low, high := wilson95(metric.c)
			fmt.Fprintf(&report, "%.6f\t%.6f\t%.6f\n", float64(metric.c.hits)/float64(metric.c.total), low, high)
		}
		fmt.Fprintf(&report, "coverage\t%s\trequests=%d\tineligible=%d\tnot_required=%d\tpending=%d\texpired=%d\trevoked=%d\n", key, s.requests, s.ineligible, s.notRequired, s.pending, s.expired, s.revoked)
		issues := make([]string, 0, len(s.issues))
		for issue := range s.issues {
			issues = append(issues, issue)
		}
		slices.Sort(issues)
		for _, issue := range issues {
			fmt.Fprintf(&report, "issue\t%s\t%s=%d\n", key, issue, s.issues[issue])
		}
	}
	s := table["real\tholdout"]
	var result error
	switch {
	case s.pending > 0 || s.effective.total < 200:
		result = errG6Insufficient
	case s.effective.hits*100 < 95*s.effective.total || s.decision.hits*100 < 97*s.decision.total || s.continuationDecision.hits*100 < 98*s.continuationDecision.total:
		result = errG6Failed
	default:
		effectiveLow, _ := wilson95(s.effective)
		decisionLow, _ := wilson95(s.decision)
		continuationDecisionLow, _ := wilson95(s.continuationDecision)
		if effectiveLow < .95 || decisionLow < .97 || continuationDecisionLow < .98 {
			result = errG6Insufficient
		}
	}
	if result == nil {
		fmt.Fprintln(&report, "G6: PASS")
	} else {
		fmt.Fprintln(&report, result)
	}
	if _, err := io.WriteString(output, report.String()); err != nil {
		return err
	}
	return result
}
