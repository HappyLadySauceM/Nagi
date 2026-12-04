package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
)

func combineCohort(prepared, labels []byte) ([]byte, error) {
	for _, data := range [][]byte{prepared, labels} {
		if _, err := makeFreezeManifest(bytes.NewReader(data)); err != nil {
			return nil, err
		}
	}
	arrivals := map[string]freezeRow{}
	dec := json.NewDecoder(bytes.NewReader(prepared))
	for dec.More() {
		var r freezeRow
		if err := dec.Decode(&r); err != nil {
			return nil, err
		}
		arrivals[r.ID] = r
	}
	var out bytes.Buffer
	dec = json.NewDecoder(bytes.NewReader(labels))
	members := map[string]bool{}
	for dec.More() {
		var r freezeRow
		if err := dec.Decode(&r); err != nil {
			return nil, err
		}
		a, ok := arrivals[r.ID]
		if !ok {
			return nil, errors.New("missing request in prepared evidence")
		}
		delete(arrivals, r.ID)
		if r.Source != a.Source || r.Split != a.Split || r.Group != a.Group || r.Conversation != a.Conversation || r.AliasVersion != a.AliasVersion || r.LabelVersion != a.LabelVersion || r.PairID != a.PairID || r.ExpressionFamily != a.ExpressionFamily {
			return nil, errors.New("cohort identity or partition mismatch")
		}
		e := a.Evidence
		if r.Evidence != nil || e == nil || len(e.Members) == 0 {
			return nil, errors.New("need one unambiguous source of arrival evidence")
		}
		g := e.G6
		for _, m := range e.Members {
			if !freezeAlias.MatchString(m) || members[m] {
				return nil, errors.New("invalid or reused request member")
			}
			members[m] = true
		}
		var origin struct {
			ID string `json:"originMessageId"`
		}
		if json.Unmarshal(a.Input, &origin) != nil || origin.ID != e.Members[0] || g.RequestID != r.ID || g.Source != r.Source || g.Split != r.Split || g.EligibleAtArrival == nil || g.DeadlineMS == nil || *g.DeadlineMS <= 0 || !freezeAlias.MatchString(e.ArrivalEvidence) {
			return nil, errors.New("incomplete frozen arrival identity or eligibility")
		}
		cases, err := pilotSnapshots(r.Input)
		if err != nil || len(cases) != 1 || cases[0].RunID != r.ID || cases[0].semantic.TriggerID != origin.ID {
			return nil, errors.New("semantic input must identify the same logical request and origin message")
		}
		if !includesLabel(r.ExpectedOutput, a.ExpectedOutput) {
			return nil, errors.New("conflicting or missing adjudication")
		}
		reviewed := map[string]json.RawMessage{}
		for _, v := range r.Reviews {
			reviewed[v.Reviewer] = v.Label
		}
		for _, v := range a.Reviews {
			if !includesLabel(reviewed[v.Reviewer], v.Label) {
				return nil, errors.New("conflicting or missing reviewer label")
			}
		}
		var gold evidenceLabel
		if json.Unmarshal(r.ExpectedOutput, &gold) != nil || gold.Continuation == nil || (gold.Participation != "must_reply" && gold.Participation != "must_be_silent" && gold.Participation != "optional") {
			return nil, errors.New("missing adjudicated participation or continuation")
		}
		n := len(e.Members)
		if r.InboundCount != nil && *r.InboundCount != n {
			return nil, errors.New("inboundCount conflicts with request membership")
		}
		r.InboundCount = &n
		e.G6 = g6Request{RequestID: r.ID, Source: r.Source, Split: r.Split, EligibleAtArrival: g.EligibleAtArrival, DeadlineMS: g.DeadlineMS}
		r.Evidence = e
		if err := json.NewEncoder(&out).Encode(r); err != nil {
			return nil, err
		}
	}
	if len(arrivals) != 0 {
		return nil, errors.New("prepared request missing from labeled cohort")
	}
	if _, err := makeFreezeManifest(bytes.NewReader(out.Bytes())); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func includesLabel(complete, previous json.RawMessage) bool {
	if len(previous) == 0 {
		return true
	}
	var full, prior map[string]any
	if json.Unmarshal(complete, &full) != nil || json.Unmarshal(previous, &prior) != nil {
		return false
	}
	for key, v := range prior {
		if current, ok := full[key]; !ok || !reflect.DeepEqual(current, v) {
			return false
		}
	}
	return true
}

func runCohort(args []string) error {
	if len(args) != 3 {
		return errors.New("usage: nagi-eval evidence cohort PREPARED.jsonl LABELED.jsonl NEW.jsonl")
	}
	data := make([][]byte, 2)
	for i, path := range args[:2] {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(f, 64<<20+1))
		_ = f.Close()
		if err != nil {
			return err
		}
		if len(b) > 64<<20 {
			return errors.New("cohort input exceeds 64 MiB")
		}
		data[i] = b
	}
	combined, err := combineCohort(data[0], data[1])
	if err != nil {
		return err
	}
	if len(combined) > 64<<20 {
		return errors.New("combined cohort exceeds experiment input limit")
	}
	f, err := os.OpenFile(args[2], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(combined)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(args[2])
		return errors.Join(err, closeErr)
	}
	return nil
}
