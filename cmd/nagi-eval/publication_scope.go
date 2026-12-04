package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/google/uuid"
)

type publicationStratum struct {
	Source, Split           string
	Count                   int
	Status                  map[string]int
	Focus                   struct{ Macro struct{ F1 *float64 } }
	InsufficientFocusSample *bool
}

func verifyPublicationScope(rows []publicationRow, report publicationReport, file, manifest, approval, base, dataset string, apply bool) error {
	if file == "" && manifest == "" && approval == "" {
		for _, r := range rows {
			if r.DatasetSHA256 != pubDigest(pilotInputs) || !publicationItem.MatchString(r.ID) || r.Source != "synthetic" || r.Split != "regression" {
				return errors.New("frozen dataset and manifest required")
			}
		}
		return nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err = runFreeze([]string{"--check", manifest}, bytes.NewReader(raw), io.Discard); err != nil {
		return err
	}
	digest := pubDigest(raw)
	if digest != rows[0].DatasetSHA256 || digest != report.GoldSHA256 {
		return errors.New("frozen dataset must match prediction dataset and metrics gold digests")
	}
	ids := map[string]freezeRow{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		var row freezeRow
		err := dec.Decode(&row)
		if err == io.EOF {
			break
		}
		if err != nil {
			return errors.New("invalid frozen row")
		}
		ids[row.ID] = freezeRow{Source: row.Source, Split: row.Split}
	}
	stats := map[string]map[string]int{}
	for _, r := range rows {
		v, found := ids[r.ID]
		if !found || v.Source != r.Source || v.Split != r.Split {
			return errors.New("prediction provenance differs from frozen record")
		}
		delete(ids, r.ID)
		key := v.Source + "/" + v.Split
		if stats[key] == nil {
			stats[key] = map[string]int{}
		}
		stats[key][r.Status]++
	}
	if len(ids) != 0 {
		return errors.New("missing frozen predictions")
	}
	seen := map[string]bool{}
	for _, s := range report.Strata {
		key := s.Source + "/" + s.Split
		actual := stats[key]
		if seen[key] || len(actual) == 0 || len(actual) != len(s.Status) {
			return errors.New("inconsistent score strata")
		}
		seen[key] = true
		n := 0
		for k, v := range actual {
			if s.Status[k] != v {
				return errors.New("score status coverage differs from predictions")
			}
			n += v
		}
		if s.Count != n || s.InsufficientFocusSample == nil || (s.Focus.Macro.F1 != nil && (*s.Focus.Macro.F1 < 0 || *s.Focus.Macro.F1 > 1)) {
			return errors.New("invalid stratum coverage or focus metric")
		}
	}
	if len(seen) != len(stats) {
		return errors.New("missing score strata")
	}
	if !apply {
		return nil
	}
	var grant struct {
		Dataset, BaseURL, DatasetSHA256, MetricsSHA256, PublicKeySHA256, ExpiresAt string
		Strata                                                                     []string
	}
	b, err := os.ReadFile(approval)
	if err != nil {
		return errors.New("current publication approval required")
	}
	if json.Unmarshal(b, &grant) != nil {
		return errors.New("invalid publication approval")
	}
	expiry, err := time.Parse(time.RFC3339, grant.ExpiresAt)
	if err != nil || !expiry.After(time.Now()) || grant.Dataset != dataset || grant.BaseURL != base || grant.DatasetSHA256 != digest || grant.MetricsSHA256 != report.digest || grant.PublicKeySHA256 != pubDigest([]byte(os.Getenv("NAGI_EVAL_PUBLIC_KEY"))) {
		return errors.New("publication outside approved dataset, scores, project or time window")
	}
	for key := range stats {
		if !slices.Contains(grant.Strata, key) {
			return errors.New("unapproved publication stratum")
		}
	}
	return nil
}

func (c *langfuseClient) publishRunScores(ctx context.Context, dataset, run string, rows []publicationRow, report publicationReport) error {
	if len(report.Strata) == 0 {
		return nil
	}
	var actual struct {
		ID, Name        string
		DatasetRunItems []publicationLink
	}
	status, err := c.request(ctx, "GET", "/datasets/"+url.PathEscape(dataset)+"/runs/"+run, nil, &actual)
	if err != nil {
		return err
	}
	if status != 200 || actual.ID == "" || actual.Name != run || len(actual.DatasetRunItems) != len(rows) {
		return errors.New("run items not yet fully visible; retry with the same files and ledger")
	}
	ids := map[string]bool{}
	for _, r := range rows {
		ids[r.ID] = true
	}
	for _, l := range actual.DatasetRunItems {
		if !ids[l.DatasetItemID] || l.DatasetRunName != run || l.TraceID != pubDigest([]byte(dataset + "/" + run + "/" + l.DatasetItemID))[:32] {
			return errors.New("run readback differs from expected traces")
		}
		delete(ids, l.DatasetItemID)
	}
	for _, s := range report.Strata {
		if s.Focus.Macro.F1 == nil {
			continue
		}
		key := dataset + "/" + run + "/" + s.Source + "/" + s.Split + "/focus_macro_f1"
		event := publishEvent{uuid.NewSHA1(uuid.NameSpaceURL, []byte("event/"+key)).String(), "score-create", rows[0].StartedAt, map[string]any{"id": uuid.NewSHA1(uuid.NameSpaceURL, []byte("score/"+key)).String(), "datasetRunId": actual.ID, "name": fmt.Sprintf("run.focus_macro_f1.%s.%s", s.Source, s.Split), "dataType": "NUMERIC", "value": *s.Focus.Macro.F1, "metadata": map[string]any{"count": s.Count, "status": s.Status, "insufficientFocusSample": s.InsufficientFocusSample, "metricsSHA256": report.digest, "goldSHA256": report.GoldSHA256, "predictionsSHA256": report.PredictionsSHA256}}}
		if err := c.ingestPublication(ctx, []publishEvent{event}); err != nil {
			return err
		}
	}
	return nil
}
