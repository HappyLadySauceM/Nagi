package domain

import (
	"strconv"
	"testing"
	"time"
)

func TestEvolvingImpression(t *testing.T) {
	now := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)
	var rows []Behavior
	for i, d := range []int{0, 1, 2, 3, 7} {
		rows = append(rows, Behavior{Trait: "接梗", At: now.AddDate(0, 0, -d), Digest: strconv.Itoa(i)})
		v := SummarizeBehavior(rows, false, now)
		if (v.Summary != "") != (i >= 2) || (v.Traits[0].Level == "稳定印象") != (i == 4) {
			t.Fatal(i, v)
		}
	}
	if SummarizeBehavior(rows, true, now).Summary != "" || SummarizeBehavior(rows, false, now.AddDate(0, 7, 0)).Summary != "" {
		t.Fatal("one speaker or stale")
	}
	for i := range rows {
		rows[i].Trait = "希望先给结论"
	}
	rows = append([]Behavior{{At: now, Trait: "希望详细说明"}}, rows...)
	if SummarizeBehavior(rows, false, now).Summary != "" {
		t.Fatal("conflict")
	}
	for i := range rows {
		rows[i].At = now.Add(-time.Duration(i) * time.Minute)
	}
	if SummarizeBehavior(rows, false, now).Summary != "" {
		t.Fatal("single discussion")
	}
}
