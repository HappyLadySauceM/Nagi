package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func freezeSample(n int) freezeRow {
	return freezeRow{ID: fmt.Sprintf("%032x", n), Group: strings.Repeat("a", 32), Conversation: strings.Repeat("b", 32), Source: "synthetic", Split: "regression", ExpressionFamily: "tea", AliasVersion: "demo-v1", LabelVersion: "manual-v2", Input: json.RawMessage(fmt.Sprintf(`{"turn":%d}`, n))}
}

func freezeJSONL(t *testing.T, rows ...freezeRow) []byte {
	t.Helper()
	var b bytes.Buffer
	for _, r := range rows {
		if err := json.NewEncoder(&b).Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

func TestFreezeAndCheck(t *testing.T) {
	a, b := freezeSample(1), freezeSample(2)
	a.PairID, b.PairID = "P1", "P1"
	a.ExpectedOutput = json.RawMessage(`{"target":"human"}`)
	a.Reviews = []freezeReview{{strings.Repeat("c", 32), a.ExpectedOutput}, {strings.Repeat("d", 32), json.RawMessage(`{"target":"group"}`)}}
	data := freezeJSONL(t, a, b)
	var out bytes.Buffer
	if err := runFreeze(nil, bytes.NewReader(data), &out); err != nil {
		t.Fatal(err)
	}
	var m freezeManifest
	if err := json.Unmarshal(out.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Schema != "nagi.freeze.v1" || m.Rows != 2 || m.Pairs != 1 || m.LabelVersion != a.LabelVersion || m.AliasVersion != a.AliasVersion || m.DatasetSHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) || m.Coverage["synthetic/regression"] != (freezeCoverage{Rows: 2, Labeled: 1, DoubleReviewed: 1}) {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(path, out.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	check := []string{"--check", path}
	out.Reset()
	if err := runFreeze(check, bytes.NewReader(data), &out); err != nil || out.Len() != 0 {
		t.Fatalf("check: %v %q", err, out.String())
	}
	for _, changed := range [][]byte{bytes.Replace(data, []byte(`"turn":1`), []byte(`"turn":3`), 1), bytes.Replace(data, []byte(`"human"`), []byte(`"group"`), 1), bytes.TrimSuffix(data, []byte("\n"))} {
		if err := runFreeze(check, bytes.NewReader(changed), &out); err == nil {
			t.Fatal("accepted changed dataset")
		}
	}
}

func TestFreezeIsolation(t *testing.T) {
	for _, test := range []struct {
		name, want string
		mutate     func(*freezeRow, *freezeRow)
	}{
		{"group", "group crosses", func(a, b *freezeRow) { b.Group = a.Group }},
		{"conversation", "conversation changed group", func(a, b *freezeRow) { b.Conversation = a.Conversation }},
		{"family across sources", "family crosses", func(a, b *freezeRow) { b.ExpressionFamily = a.ExpressionFamily }},
		{"pair", "pair crosses", func(a, b *freezeRow) { a.PairID = "pair"; b.PairID = a.PairID }},
		{"same input", "identical input crosses", func(a, b *freezeRow) { b.Input = a.Input }},
		{"orphan", "exactly two", func(a, b *freezeRow) { a.PairID = "pair" }},
		{"duplicate", "duplicate sample id", func(a, b *freezeRow) { b.ID = a.ID }},
		{"alias rotation", "inconsistent", func(a, b *freezeRow) { b.AliasVersion = "rotated" }},
		{"label revision", "inconsistent", func(a, b *freezeRow) { b.LabelVersion = "revised" }},
		{"source", "invalid source", func(a, b *freezeRow) { a.Source = "" }},
		{"raw account", "stable", func(a, b *freezeRow) { a.Group = "12345" }},
		{"repeated reviewer", "distinct reviewer", func(a, b *freezeRow) {
			r := freezeReview{a.ID, json.RawMessage(`{"x":1}`)}
			a.Reviews = []freezeReview{r, r}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, b := freezeSample(1), freezeSample(2)
			b.Source, b.Split, b.Group, b.Conversation, b.ExpressionFamily = "reconstructed", "tuning", strings.Repeat("d", 32), strings.Repeat("e", 32), "tides"
			test.mutate(&a, &b)
			var out bytes.Buffer
			err := runFreeze(nil, bytes.NewReader(freezeJSONL(t, a, b)), &out)
			if err == nil || !strings.Contains(err.Error(), test.want) || out.Len() != 0 {
				t.Fatalf("got err=%v output=%s", err, out.String())
			}
		})
	}
}
func TestFreezeInvalidJSONL(t *testing.T) {
	for _, data := range []string{"", "\n", "{}{}\n", `{"secret":"do-not-print"}`} {
		var out bytes.Buffer
		err := runFreeze(nil, strings.NewReader(data), &out)
		if err == nil || strings.Contains(err.Error(), "do-not-print") || out.Len() != 0 {
			t.Fatalf("err=%v output=%q", err, out.String())
		}
	}
}
