package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

func cloudExperimentName(r publicationRow) string {
	prefix := ""
	if r.Dirty == "true" {
		prefix = "diagnostic-"
	}
	return prefix + r.Variant + "-" + r.RunID
}

func cloudSpan(r publicationRow, dataset string, report publicationReport) (map[string]any, string, string) {
	name := cloudExperimentName(r)
	trace := pubDigest([]byte(name + r.ID))[:32]
	span := pubDigest([]byte(name + r.ID + "span"))[:16]
	start, _ := time.Parse(time.RFC3339Nano, r.StartedAt)
	end := start
	if r.LatencyMs != nil {
		end = start.Add(time.Duration(*r.LatencyMs) * time.Millisecond)
	}
	output, _ := json.Marshal(map[string]any{"item": r.ID, "status": r.Status, "target": r.Target, "action": r.Action, "focusRelation": r.FocusRelation, "requests": r.Requests, "latencyMs": r.LatencyMs, "payloadSHA256": r.PayloadSHA256, "promptHash": r.PromptHash})
	metadata, _ := json.Marshal(map[string]any{"experiment": r.publicationVersion, "predictionsSHA256": report.PredictionsSHA256, "goldSHA256": report.GoldSHA256, "targetLabelVersion": report.TargetLabelVersion, "metricsSHA256": report.digest})
	var attrs []map[string]any
	for k, v := range map[string]string{"langfuse.observation.type": "span", "langfuse.experiment.id": r.RunID, "langfuse.experiment.name": name, "langfuse.experiment.dataset.id": dataset, "langfuse.experiment.item.id": r.ID, "langfuse.experiment.item.root_observation_id": span, "langfuse.experiment.metadata": string(metadata), "langfuse.observation.output": string(output), "langfuse.trace.name": "nagi.eval." + r.Variant} {
		attrs = append(attrs, map[string]any{"key": k, "value": map[string]string{"stringValue": v}})
	}
	return map[string]any{"traceId": trace, "spanId": span, "name": "nagi.eval." + r.Variant, "kind": 1, "startTimeUnixNano": strconv.FormatInt(start.UnixNano(), 10), "endTimeUnixNano": strconv.FormatInt(end.UnixNano(), 10), "attributes": attrs}, trace, span
}

func (c *langfuseClient) cloudExperiment(ctx context.Context, dataset string, rows []publicationRow, report publicationReport, scores map[string]metricRow, upload bool, out io.Writer) error {
	var ds struct{ ID, Name, ProjectID string }
	status, err := c.request(ctx, "GET", "/v2/datasets/"+url.PathEscape(dataset), nil, &ds)
	if err != nil {
		return err
	}
	if status != 200 || ds.Name != dataset || ds.ID == "" || ds.ProjectID == "" {
		return fmt.Errorf("invalid Cloud dataset (HTTP %d)", status)
	}
	traces := map[string]string{}
	for _, r := range rows {
		span, trace, spanID := cloudSpan(r, ds.ID, report)
		traces[r.ID] = trace
		if !upload {
			continue
		}
		var item struct {
			ID, DatasetID, Status string
			Metadata              struct{ DatasetSHA256 string }
		}
		status, err = c.request(ctx, "GET", "/dataset-items/"+r.ID, nil, &item)
		if err != nil {
			return err
		}
		if status != 200 || item.ID != r.ID || item.Status != "ACTIVE" || item.DatasetID != ds.ID || item.Metadata.DatasetSHA256 != r.DatasetSHA256 {
			return errors.New("Cloud dataset item does not match frozen dataset")
		}
		var otlp struct {
			PartialSuccess struct {
				Rejected     json.RawMessage `json:"rejectedSpans"`
				ErrorMessage string
			}
		}
		pack := map[string]any{"resourceSpans": []any{map[string]any{"resource": map[string]any{"attributes": []any{map[string]any{"key": "service.name", "value": map[string]string{"stringValue": "nagi-semantic-eval"}}}}, "scopeSpans": []any{map[string]any{"scope": map[string]string{"name": "nagi-semantic-eval"}, "spans": []any{span}}}}}}
		status, err = c.request(ctx, "POST", "/otel/v1/traces", pack, &otlp)
		if err != nil {
			return err
		}
		reject := strings.Trim(string(otlp.PartialSuccess.Rejected), `"`)
		if status != 200 || (reject != "" && reject != "0") || otlp.PartialSuccess.ErrorMessage != "" {
			return fmt.Errorf("Cloud OTLP rejected span (HTTP %d)", status)
		}
		var batch []map[string]any
		for k, v := range scores[r.ID].Scores {
			name := publishedNames[k]
			batch = append(batch, map[string]any{"id": uuid.NewSHA1(uuid.NameSpaceURL, []byte(trace+name)).String(), "traceId": trace, "observationId": spanID, "name": name, "value": *v, "dataType": "BOOLEAN", "timestamp": r.StartedAt})
		}
		if len(batch) == 0 {
			continue
		}
		var ack struct {
			Message            string
			Accepted, Rejected int
		}
		status, err = c.request(ctx, "POST", "/scores", batch, &ack)
		if err != nil {
			return err
		}
		if !(status == 202 && ack.Message == "Accepted" || status == 207 && ack.Accepted == len(batch) && ack.Rejected == 0) {
			return fmt.Errorf("Cloud score acknowledgement incomplete (HTTP %d)", status)
		}
	}
	first := rows[0]
	q := url.Values{"experimentId": {first.RunID}, "fromStartTime": {first.StartedAt[:10] + "T00:00:00Z"}, "fields": {"core,dataset,scores"}, "limit": {"100"}}
	seen := map[string]bool{}
	cursors := map[string]bool{}
	count := 0
	for {
		var page struct {
			Data []struct {
				ExperimentID, ExperimentName, ExperimentItemID, ExperimentDatasetID, TraceID string
				Scores                                                                       []struct {
					Name, ID string
					Value    *bool
				}
			}
			Meta struct{ Cursor, NextCursor string }
		}
		status, err = c.request(ctx, "GET", "/experiment-items?"+q.Encode(), nil, &page)
		if err != nil {
			return err
		}
		if status != 200 {
			return fmt.Errorf("Cloud experiment readback returned HTTP %d", status)
		}
		for _, item := range page.Data {
			k := item.ExperimentItemID
			if seen[k] || traces[k] == "" || item.ExperimentID != first.RunID || item.ExperimentName != cloudExperimentName(first) || item.ExperimentDatasetID != ds.ID || item.TraceID != traces[k] {
				return errors.New("Cloud experiment item binding differs")
			}
			seen[k] = true
			expected := map[string]bool{}
			for n, v := range scores[k].Scores {
				expected[publishedNames[n]] = *v == 1
			}
			actual := map[string]bool{}
			for _, v := range item.Scores {
				if v.Value == nil || v.ID != uuid.NewSHA1(uuid.NameSpaceURL, []byte(item.TraceID+v.Name)).String() {
					return errors.New("Cloud score identity differs")
				}
				actual[v.Name] = *v.Value
			}
			if len(item.Scores) != len(expected) || !reflect.DeepEqual(actual, expected) {
				return errors.New("scores not fully visible or values differ; retry --readback")
			}
			count += len(expected)
		}
		next := page.Meta.Cursor
		if next == "" {
			next = page.Meta.NextCursor
		}
		if next == "" {
			break
		}
		if cursors[next] {
			return errors.New("repeated Cloud pagination cursor")
		}
		cursors[next] = true
		q.Set("cursor", next)
	}
	if len(seen) != len(rows) {
		return errors.New("experiment not fully visible; retry --readback")
	}
	_, err = fmt.Fprintf(out, "verified items=%d scores=%d %s/project/%s/experiments/results?baseline=%s\n", len(seen), count, strings.TrimSuffix(c.base, "/api/public"), url.PathEscape(ds.ProjectID), url.QueryEscape(first.RunID))
	return err
}
