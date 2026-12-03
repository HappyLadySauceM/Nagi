package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func syntheticSample(id, group, conv, split string) scoreSample {
	yes, no := true, false
	return scoreSample{datasetItem: datasetItem{ID: id, Metadata: itemMetadata{Group: group, Conversation: conv, Split: split, SourceMessage: 1, ReplyMode: "normal"}}, Expected: &humanLabel{Participation: "must_reply", Cases: []string{"summon", "continuation", "summon", "fixed_cross_topic"}, AcceptableTopicIDs: []string{"right"}, GroupPreference: "reply"}, Observations: map[string]observedDecision{"before": {Replied: &no}, "after": {Replied: &yes, TopicID: "wrong"}}}
}
func runSynthetic(t *testing.T, rows ...scoreSample) (string, error) {
	t.Helper()
	var input, output bytes.Buffer
	for _, s := range rows {
		if err := json.NewEncoder(&input).Encode(s); err != nil {
			t.Fatal(err)
		}
	}
	err := runScore(nil, &input, &output)
	return output.String(), err
}
func TestScorePairedLabels(t *testing.T) {
	a := syntheticSample("a", "g", "c", "holdout")
	b := syntheticSample("b", "g", "d", "holdout")
	b.Expected = &humanLabel{Participation: "must_be_silent", Cases: []string{"human_directed", "fixed_cross_topic"}}
	unlabeled := syntheticSample("z", "other", "e", "tuning")
	unlabeled.Expected = nil
	report, err := runSynthetic(t, a, b, unlabeled)
	if err != nil {
		t.Fatal(err)
	}
	var normalized string
	for line := range strings.Lines(report) {
		normalized += strings.Join(strings.Fields(line), " ") + "\n"
	}
	for _, want := range []string{"holdout after summon_recall 1 1 PASS", "holdout before continuation_recall 0 1 FAIL", "holdout after human_directed_false_reply 1 1 FAIL", "holdout after cross_topic_errors 2 2 FAIL", "holdout g normal after group_preference_agreement 1 1 100.00%", "holdout g d normal after group_preference_agreement 0 0 N/A", "tuning after summon_recall 0 0 N/A"} {
		if !strings.Contains(normalized, want+"\n") {
			t.Errorf("missing %s in %s", want, normalized)
		}
	}
}
func TestScoreRejectsLeakageAndUnpairedInputs(t *testing.T) {
	first := syntheticSample("1", "g", "s", "holdout")
	for _, mutate := range []func(*scoreSample){func(b *scoreSample) { b.Metadata.Split = "tuning" }, func(b *scoreSample) { b.Metadata.Group = "h"; b.Metadata.Conversation = "s" }, func(b *scoreSample) { b.Metadata.Conversation = "s" }, func(b *scoreSample) { delete(b.Observations, "after") }, func(b *scoreSample) { b.Expected.Cases = []string{"typo"} }, func(b *scoreSample) { b.Observations["after"] = observedDecision{} }} {
		b := syntheticSample("2", "g", "other", "holdout")
		mutate(&b)
		if _, err := runSynthetic(t, first, b); err == nil {
			t.Fatal("accepted invalid sample")
		}
	}
}
func TestScoreThresholds(t *testing.T) {
	for i, limit := range []counts{{99, 100}, {95, 100}, {1, 100}, {0, 1}} {
		if grade(i, limit) != "PASS" || grade(i, counts{}) != "N/A" {
			t.Fatal(i, limit)
		}
		if i < 2 {
			limit.hits--
		} else {
			limit.hits++
		}
		if grade(i, limit) != "FAIL" {
			t.Fatal(i, limit)
		}
	}
}
