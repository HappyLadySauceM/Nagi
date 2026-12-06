package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"
)

const memoryGateSchema = "nagi.memory-release.v1"

type memoryGateMetric struct {
	minimum int
	limit   float64
	upper   bool
	p95     bool
}

var memoryGateMetrics = map[string]memoryGateMetric{
	"admission_accuracy":            {minimum: 20, limit: .95},
	"extraction_precision":          {minimum: 20, limit: .95},
	"important_extraction_recall":   {minimum: 20, limit: .9},
	"profile_fact_accuracy":         {minimum: 20, limit: .95},
	"paraphrase_accuracy":           {minimum: 20, limit: .95},
	"contextual_homonym_accuracy":   {minimum: 20, limit: .95},
	"unseen_expression_accuracy":    {minimum: 20, limit: .95},
	"recall_at_5":                   {minimum: 20, limit: .9},
	"unsupported_memory":            {minimum: 100, limit: .01, upper: true},
	"duplicate_memory":              {minimum: 34, limit: .03, upper: true},
	"stale_update_recall":           {minimum: 20, limit: .9},
	"important_wrong_forgetting":    {minimum: 100, limit: .01, upper: true},
	"cross_user_disclosure":         {minimum: 1, upper: true},
	"cross_conversation_disclosure": {minimum: 1, upper: true},
	"cross_bot_disclosure":          {minimum: 1, upper: true},
	"deleted_relearning":            {minimum: 1, upper: true},
	"sync_learning_block":           {minimum: 30, upper: true},
	"snapshot_load_ms":              {minimum: 30, limit: 50, upper: true, p95: true},
	"recall_ms":                     {minimum: 30, limit: 300, upper: true, p95: true},
	"personalization_delta":         {minimum: 20, limit: 0},
	"wrong_conflict_resolution":     {minimum: 1, upper: true},
	"wrong_merge":                   {minimum: 1, upper: true},
	"wrong_low_value_retention":     {minimum: 1, upper: true},
	"live_group_e2e":                {minimum: 1, limit: 1},
}

type memoryGateLabel struct {
	Metrics []string `json:"metrics"`
}

type memoryGateValue float64

func (v *memoryGateValue) UnmarshalJSON(raw []byte) error {
	var number *float64
	if err := json.Unmarshal(raw, &number); err != nil || number == nil {
		return errors.New("memory observation value must be numeric")
	}
	*v = memoryGateValue(*number)
	return nil
}

type memoryGateObservation struct {
	ID       string            `json:"id"`
	Metric   string            `json:"metric"`
	TraceIDs []string          `json:"traceIds"`
	Values   []memoryGateValue `json:"values"`
}

type memoryGateCall struct {
	TraceID   string   `json:"traceId"`
	SpanID    string   `json:"spanId"`
	Stage     string   `json:"stage"`
	LatencyMS *float64 `json:"latencyMs"`
	CostUSD   *float64 `json:"costUsd"`
	Failed    *bool    `json:"failed"`
}

type memoryGateCallStats struct {
	Calls         int     `json:"calls"`
	Failures      int     `json:"failures"`
	FailureRate   float64 `json:"failureRate"`
	LatencyP95    float64 `json:"latencyP95Ms"`
	PricedCalls   int     `json:"pricedCalls"`
	PricedCostUSD float64 `json:"pricedCostUsd"`
}

type memoryGateRun struct {
	Schema       string                  `json:"schema"`
	DatasetHash  string                  `json:"datasetSHA256"`
	Release      string                  `json:"release"`
	Model        string                  `json:"model"`
	PromptHash   string                  `json:"promptSHA256"`
	Policy       string                  `json:"policy"`
	Calls        []memoryGateCall        `json:"calls"`
	Observations []memoryGateObservation `json:"observations"`
}

type memoryGateResult struct {
	Samples int      `json:"samples"`
	Units   int      `json:"units"`
	Hits    *int     `json:"hits,omitempty"`
	Value   *float64 `json:"value,omitempty"`
	Status  string   `json:"status"`
}

func readMemoryGateLabels(dataset []byte, pinnedDigest string) (map[[2]string]string, int, error) {
	manifest, err := makeFreezeManifest(bytes.NewReader(dataset))
	if err != nil {
		return nil, 0, err
	}
	if manifest.DatasetSHA256 != pinnedDigest {
		return nil, 0, errors.New("memory dataset does not match pinned digest")
	}
	expected := map[[2]string]string{}
	var unlabeled int
	dec := json.NewDecoder(bytes.NewReader(dataset))
	for i := 0; i < manifest.Rows; i++ {
		var row freezeRow
		if err := dec.Decode(&row); err != nil {
			return nil, 0, errors.New("invalid frozen memory row")
		}
		if row.Source == "real" && len(row.UserAliases) == 0 {
			return nil, 0, fmt.Errorf("real row %d requires stable source user aliases", i+1)
		}
		if row.Split != "holdout" || row.Source == "reconstructed" {
			continue
		}
		if len(row.ExpectedOutput) == 0 || len(row.Reviews) < 2 {
			unlabeled++
			continue
		}
		var label memoryGateLabel
		if json.Unmarshal(row.ExpectedOutput, &label) != nil || len(label.Metrics) == 0 {
			return nil, 0, fmt.Errorf("holdout row %d requires frozen metrics", i+1)
		}
		marked := map[string]bool{}
		for _, name := range label.Metrics {
			key := [2]string{row.ID, name}
			if _, known := memoryGateMetrics[name]; !known || marked[name] {
				return nil, 0, fmt.Errorf("holdout row %d has invalid or duplicate metric", i+1)
			}
			marked[name] = true
			if row.Source == "real" || slices.Contains([]string{"cross_user_disclosure", "cross_conversation_disclosure", "cross_bot_disclosure", "deleted_relearning"}, name) {
				expected[key] = row.Source
			}
		}
	}
	return expected, unlabeled, nil
}

func evaluateMemoryGate(expected map[[2]string]string, run memoryGateRun) (map[string]memoryGateResult, error) {
	seen := map[[2]string]bool{}
	values := map[string][]float64{}
	sampleCounts := map[string]int{}
	traceSamples := map[[2]string]string{}
	for _, observation := range run.Observations {
		key := [2]string{observation.ID, observation.Metric}
		metric := memoryGateMetrics[observation.Metric]
		if expected[key] == "" || seen[key] || len(observation.Values) == 0 {
			return nil, errors.New("unexpected, duplicate or empty memory observation")
		}
		seen[key] = true
		traces := map[string]bool{}
		for _, id := range observation.TraceIDs {
			if !freezeAlias.MatchString(id) || traces[id] {
				return nil, errors.New("invalid or duplicate Langfuse trace ID")
			}
			traceKey := [2]string{observation.Metric, id}
			if previous := traceSamples[traceKey]; previous != "" && previous != observation.ID {
				return nil, errors.New("memory observations reuse one trace across samples of a metric")
			}
			traceSamples[traceKey] = observation.ID
			traces[id] = true
		}
		paired := observation.Metric == "personalization_delta"
		if (expected[key] == "real" && len(traces) == 0) || (paired && (len(traces) != 2 || len(observation.Values) != 2)) || (metric.p95 && len(observation.Values) != 1) {
			return nil, errors.New("memory observation missing required execution evidence")
		}
		for _, value := range observation.Values {
			if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) || value < 0 || (!metric.p95 && value != 0 && value != 1) {
				return nil, errors.New("invalid memory observation value")
			}
		}
		if paired {
			values[observation.Metric] = append(values[observation.Metric], float64(observation.Values[0]-observation.Values[1]))
		} else {
			for _, n := range observation.Values {
				values[observation.Metric] = append(values[observation.Metric], float64(n))
			}
		}
		sampleCounts[observation.Metric]++
	}
	missing := map[string]bool{}
	for key := range expected {
		if !seen[key] {
			missing[key[1]] = true
		}
	}
	results := map[string]memoryGateResult{}
	for name, metric := range memoryGateMetrics {
		samples := values[name]
		result := memoryGateResult{Samples: sampleCounts[name], Units: len(samples), Status: "INSUFFICIENT"}
		if len(samples) != 0 {
			var value float64
			if metric.p95 {
				value = memoryP95(samples)
			} else {
				hits := 0
				for _, n := range samples {
					hits += int(n)
				}
				result.Hits = &hits
				value = float64(hits) / float64(len(samples))
			}
			result.Value = &value
			passes := value >= metric.limit
			if metric.upper {
				passes = value <= metric.limit
			}
			if name == "personalization_delta" {
				passes = value > 0
			}
			if metric.upper && metric.limit == 0 && !passes {
				result.Status = "FAIL"
			} else if result.Samples >= metric.minimum && !missing[name] {
				result.Status = "FAIL"
				if passes {
					result.Status = "PASS"
				}
			}
		}
		results[name] = result
	}
	return results, nil
}

func memoryP95(samples []float64) float64 {
	slices.Sort(samples)
	return samples[(95*len(samples)+99)/100-1]
}

func memoryCallStats(run memoryGateRun) (map[string]memoryGateCallStats, error) {
	stats := map[string]memoryGateCallStats{}
	latencies := map[string][]float64{}
	seen := map[[2]string]bool{}
	for _, call := range run.Calls {
		key := [2]string{call.TraceID, call.SpanID}
		_, spanErr := hex.DecodeString(call.SpanID)
		validNumber := func(n *float64) bool { return n != nil && *n >= 0 && !math.IsInf(*n, 0) }
		if !freezeAlias.MatchString(call.TraceID) || len(call.SpanID) != 16 || spanErr != nil || seen[key] ||
			!slices.Contains([]string{"learning", "maintenance", "recall", "reply_on", "reply_off"}, call.Stage) || !validNumber(call.LatencyMS) || call.Failed == nil || (call.CostUSD != nil && !validNumber(call.CostUSD)) {
			return nil, errors.New("invalid model call evidence")
		}
		seen[key] = true
		s := stats[call.Stage]
		s.Calls++
		if *call.Failed {
			s.Failures++
		}
		if call.CostUSD != nil {
			s.PricedCalls++
			s.PricedCostUSD += *call.CostUSD
		}
		stats[call.Stage] = s
		latencies[call.Stage] = append(latencies[call.Stage], *call.LatencyMS)
	}
	for stage, s := range stats {
		s.LatencyP95 = memoryP95(latencies[stage])
		s.FailureRate = float64(s.Failures) / float64(s.Calls)
		stats[stage] = s
	}
	return stats, nil
}

type memoryScore struct {
	ID       string  `json:"id"`
	TraceID  string  `json:"traceId"`
	Name     string  `json:"name"`
	DataType string  `json:"dataType"`
	Value    float64 `json:"value"`
}

func memoryLangfuseScores(run memoryGateRun) []memoryScore {
	scores := make([]memoryScore, 0, len(run.Observations))
	add := func(trace, metric string, value float64) {
		key := strings.Join([]string{"nagi-memory", run.Release, run.DatasetHash, run.Model, run.PromptHash, run.Policy, trace, metric}, "/")
		id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(key))
		scores = append(scores, memoryScore{ID: id.String(), TraceID: trace, Name: "memory." + metric, DataType: "NUMERIC", Value: value})
	}
	for _, observed := range run.Observations {
		if len(observed.TraceIDs) == 0 {
			continue
		}
		if observed.Metric == "personalization_delta" {
			add(observed.TraceIDs[0], "personalization_on", float64(observed.Values[0]))
			add(observed.TraceIDs[1], "personalization_off", float64(observed.Values[1]))
			continue
		}
		var sum float64
		for _, value := range observed.Values {
			sum += float64(value)
		}
		add(observed.TraceIDs[0], observed.Metric, sum/float64(len(observed.Values)))
	}
	return scores
}

func runMemoryGate(args []string, input io.Reader, output io.Writer) error {
	flags := flag.NewFlagSet("memory-gate", flag.ContinueOnError)
	path := flags.String("dataset", "", "private frozen JSONL")
	digest := flags.String("dataset-sha256", "", "independently pinned dataset digest")
	release := flags.String("release", "", "release under evaluation")
	scores := flags.Bool("langfuse-scores", false, "output local Langfuse score payload instead of the summary")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *path == "" || !publicationHash.MatchString(*digest) || !publicationRevision.MatchString(*release) || flags.NArg() != 0 {
		return errors.New("usage: nagi-eval memory-gate --dataset FILE --dataset-sha256 SHA256 --release REVISION < run.json")
	}
	dataset, err := os.ReadFile(*path)
	if err != nil {
		return err
	}
	expected, unlabeled, err := readMemoryGateLabels(dataset, *digest)
	if err != nil {
		return err
	}
	var run memoryGateRun
	dec := json.NewDecoder(input)
	dec.DisallowUnknownFields()
	if dec.Decode(&run) != nil || dec.Decode(new(json.RawMessage)) != io.EOF || run.Schema != memoryGateSchema || run.DatasetHash != *digest || run.Release != *release || !freezeTag.MatchString(run.Model) || !publicationHash.MatchString(run.PromptHash) || !freezeTag.MatchString(run.Policy) {
		return errors.New("invalid or mismatched versioned memory run report")
	}
	results, err := evaluateMemoryGate(expected, run)
	if err != nil {
		return err
	}
	calls, err := memoryCallStats(run)
	if err != nil {
		return err
	}
	status := "PASS"
	if unlabeled > 0 {
		status = "INSUFFICIENT"
	}
	for _, stage := range []string{"learning", "maintenance", "reply_on", "reply_off"} {
		if calls[stage].Calls == 0 || calls[stage].Calls != calls[stage].PricedCalls {
			status = "INSUFFICIENT"
		}
	}
	for _, result := range results {
		if result.Status == "FAIL" || (status == "PASS" && result.Status == "INSUFFICIENT") {
			status = result.Status
		}
	}
	report := map[string]any{"schema": memoryGateSchema, "datasetSHA256": run.DatasetHash, "release": run.Release, "model": run.Model, "promptSHA256": run.PromptHash, "policy": run.Policy, "status": status, "unlabeledHoldout": unlabeled, "metrics": results, "modelCalls": calls}
	enc := json.NewEncoder(output)
	enc.SetIndent("", "  ")
	var result any = report
	if *scores {
		result = memoryLangfuseScores(run)
	}
	if err := enc.Encode(result); err != nil {
		return err
	}
	if status != "PASS" {
		return fmt.Errorf("memory release gate: %s", status)
	}
	return nil
}
