package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

type publicationVersion struct {
	RunID, StartedAt, Revision, Dirty              string
	DatasetSHA256, DestinationSHA256               string
	Mode, Model, Provider, Policy, Prompt, Variant string
	MaxRequests                                    int
	MaxOutputTokens                                int   `json:",omitempty"`
	SettingsRevision                               int64 `json:",omitempty"`
	DecisionTimeoutMs                              int   `json:",omitempty"`
}
type publicationRow struct {
	publicationVersion
	Source, Split                         string
	ID, Status, PayloadSHA256, PromptHash string
	Target, Action, FocusRelation         string
	Requests                              int
	LatencyMs, InputTokens, OutputTokens  *int64
}
type metricRow struct {
	ID     string
	Scores map[string]*int
}
type publicationReport struct {
	digest                        string
	SchemaVersion                 int
	TargetLabelVersion            string
	PredictionsSHA256, GoldSHA256 string
	Strata                        []publicationStratum
	Rows                          []metricRow
}

var publicationHash = regexp.MustCompile(`^[a-f0-9]{64}$`)
var publicationRevision = regexp.MustCompile(`^[a-f0-9]{40}$`)
var publicationItem = regexp.MustCompile(`^[a-f0-9]{6}$`)
var publishedNames = map[string]string{"target_correct": "semantic.target_correct", "recipient_correct": "semantic.recipient_correct", "focus_correct": "semantic.focus_relation_correct", "action_correct": "decision.action_correct",
	"relation_correct": "participation.relation_correct", "bound_turn_correct": "participation.bound_turn_correct",
	"evidence_correct": "participation.evidence_correct", "quote_correct": "participation.quote_correct",
	"reply_path_correct": "participation.reply_path_correct", "qq_receipt_correct": "participation.qq_receipt_correct"}

func pubDigest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func readPublication(pred, metrics []byte) ([]publicationRow, publicationReport, map[string]metricRow, error) {
	var report publicationReport
	if json.Unmarshal(metrics, &report) != nil || report.SchemaVersion != 1 || report.PredictionsSHA256 != pubDigest(pred) || !publicationHash.MatchString(report.GoldSHA256) {
		return nil, report, nil, errors.New("invalid metrics report or predictions digest")
	}
	report.digest = pubDigest(metrics)
	scores := map[string]metricRow{}
	for _, r := range report.Rows {
		if _, duplicate := scores[r.ID]; duplicate || r.Scores == nil {
			return nil, report, nil, errors.New("invalid or duplicate metrics row")
		}
		for name, v := range r.Scores {
			if publishedNames[name] == "" || v == nil || (*v != 0 && *v != 1) {
				return nil, report, nil, errors.New("invalid row score")
			}
		}
		scores[r.ID] = r
	}
	var rows []publicationRow
	seen := map[string]bool{}
	scan := bufio.NewScanner(bytes.NewReader(pred))
	for scan.Scan() {
		var r publicationRow
		if json.Unmarshal(scan.Bytes(), &r) != nil || !(publicationItem.MatchString(r.ID) || freezeAlias.MatchString(r.ID)) || seen[r.ID] || scores[r.ID].ID == "" || (len(rows) > 0 && rows[0].publicationVersion != r.publicationVersion) {
			return nil, report, nil, errors.New("unmatched, duplicate or inconsistent prediction row")
		}
		if _, err := uuid.Parse(r.RunID); err != nil {
			return nil, report, nil, errors.New("invalid run ID")
		}
		if _, err := time.Parse(time.RFC3339Nano, r.StartedAt); err != nil {
			return nil, report, nil, errors.New("invalid run timestamp")
		}
		diagnostic := r.Dirty == "true" && r.Source == "synthetic" && r.Split == "regression" && r.DatasetSHA256 == pubDigest(pilotInputs)
		if !publicationHash.MatchString(r.DatasetSHA256) || !publicationHash.MatchString(r.DestinationSHA256) || !publicationRevision.MatchString(r.Revision) || (r.Dirty != "false" && !diagnostic) {
			return nil, report, nil, errors.New("verified dataset, endpoint and clean code revision required")
		}
		if !slices.Contains([]string{"stub", "model"}, r.Mode) || r.Model == "" || r.Provider == "" || r.Prompt == "" || r.Policy == "" {
			return nil, report, nil, errors.New("versioned synthetic experiment required")
		}
		if !slices.Contains([]string{"E0", "E2", "E3"}, r.Variant) || (r.Variant != "E0" && !publicationHash.MatchString(r.PromptHash)) {
			return nil, report, nil, errors.New("invalid experiment variant or prompt digest")
		}
		if !slices.Contains([]string{"complete", "partial", "invalid_answer", "request_failed", "budget_skipped", "cancelled", "policy_unavailable"}, r.Status) || r.MaxRequests < 1 || (r.MaxOutputTokens < 0 || r.MaxOutputTokens == 0 && r.Provider != "systemone") || r.Requests < 0 || r.Requests > r.MaxRequests || (r.Requests > 0 && !publicationHash.MatchString(r.PayloadSHA256)) || (r.Requests == 0 && r.PayloadSHA256 != "") {
			return nil, report, nil, errors.New("invalid experiment status, budget or payload digest")
		}
		seen[r.ID] = true
		rows = append(rows, r)
	}
	if scan.Err() != nil || len(rows) == 0 || len(rows) != len(scores) {
		return nil, report, nil, errors.New("invalid or incomplete prediction batch")
	}
	return rows, report, scores, nil
}

type publishEvent struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	Timestamp string         `json:"timestamp"`
	Body      map[string]any `json:"body"`
}

func (c *langfuseClient) ingestPublication(ctx context.Context, events []publishEvent) error {
	var ack struct {
		Successes []struct {
			ID     string
			Status int
		}
		Errors []json.RawMessage
	}
	status, err := c.request(ctx, "POST", "/ingestion", map[string]any{"batch": events}, &ack)
	if err != nil {
		return err
	}
	if status != 207 || ack.Errors == nil || len(ack.Errors) != 0 || len(ack.Successes) != len(events) {
		return fmt.Errorf("incomplete ingestion acknowledgement (HTTP %d)", status)
	}
	pending := map[string]bool{}
	for _, e := range events {
		pending[e.ID] = true
	}
	for _, a := range ack.Successes {
		if !pending[a.ID] || a.Status < 200 || a.Status >= 300 {
			return errors.New("invalid ingestion acknowledgement")
		}
		delete(pending, a.ID)
	}
	return nil
}

type publicationLink struct{ DatasetItemID, TraceID, DatasetRunName string }

func (c *langfuseClient) publishResults(ctx context.Context, dataset, run, ledger string, rows []publicationRow, report publicationReport, scores map[string]metricRow) error {
	var prior struct {
		Name            string
		DatasetRunItems []publicationLink
	}
	status, err := c.request(ctx, "GET", "/datasets/"+url.PathEscape(dataset)+"/runs/"+run, nil, &prior)
	if err != nil {
		return err
	}
	if status != 404 && (status != 200 || prior.Name != run || prior.DatasetRunItems == nil) {
		return fmt.Errorf("unrecognized run lookup (HTTP %d)", status)
	}
	linked := map[string]string{}
	for _, l := range prior.DatasetRunItems {
		if _, ok := scores[l.DatasetItemID]; !ok || l.DatasetRunName != run || l.TraceID == "" {
			return errors.New("unexpected existing run item")
		}
		if _, ok := linked[l.DatasetItemID]; ok {
			return errors.New("duplicate existing run item")
		}
		linked[l.DatasetItemID] = l.TraceID
	}
	for _, r := range rows {
		var item struct {
			ID, DatasetName, Status string
			Metadata                struct{ DatasetSHA256 string }
		}
		status, err = c.request(ctx, "GET", "/dataset-items/"+r.ID, nil, &item)
		if err != nil {
			return err
		}
		if status != 200 || item.ID != r.ID || item.DatasetName != dataset || item.Status != "ACTIVE" || item.Metadata.DatasetSHA256 != r.DatasetSHA256 {
			return fmt.Errorf("missing or mismatched frozen dataset item (HTTP %d)", status)
		}
		trace := pubDigest([]byte(dataset + "/" + run + "/" + r.ID))[:32]
		if existing, ok := linked[r.ID]; ok {
			if existing != trace {
				return errors.New("existing run item trace differs")
			}
			continue
		}
		metadata := map[string]any{"source": r.Source, "split": r.Split, "promptHash": r.PromptHash, "experiment": r.publicationVersion, "predictionsSHA256": report.PredictionsSHA256, "goldSHA256": report.GoldSHA256, "schemaVersion": report.SchemaVersion, "targetLabelVersion": report.TargetLabelVersion}
		var events []publishEvent
		add := func(kind, key string, body map[string]any) {
			events = append(events, publishEvent{uuid.NewSHA1(uuid.NameSpaceURL, []byte(trace+"/"+key)).String(), kind, r.StartedAt, body})
		}
		add("trace-create", "trace", map[string]any{"id": trace, "timestamp": r.StartedAt, "name": "nagi.eval." + r.Mode, "release": r.Revision, "metadata": metadata, "output": map[string]any{"item": r.ID, "status": r.Status, "requests": r.Requests, "payloadSHA256": r.PayloadSHA256, "latencyMs": r.LatencyMs, "inputTokens": r.InputTokens, "outputTokens": r.OutputTokens}})
		for key, name := range publishedNames {
			if v := scores[r.ID].Scores[key]; v != nil {
				add("score-create", key, map[string]any{"id": uuid.NewSHA1(uuid.NameSpaceURL, []byte(trace+"/score/"+key)).String(), "traceId": trace, "name": name, "dataType": "BOOLEAN", "value": *v})
			}
		}
		if err := c.ingestPublication(ctx, events); err != nil {
			return err
		}
		// The API assigns run item IDs. Reserve the POST locally before dispatch, even if its acknowledgement is lost.
		// API 在服务端分配关联 ID。发送前先在本地占位，避免回执丢失时重复创建。
		marker := filepath.Join(ledger, trace)
		if err := os.Mkdir(marker, 0700); err != nil {
			return fmt.Errorf("cannot reserve run item %s; reconcile pending link before retry", r.ID)
		}
		var link publicationLink
		status, err = c.request(ctx, "POST", "/dataset-run-items", map[string]any{"runName": run, "datasetItemId": r.ID, "traceId": trace, "metadata": map[string]any{"experiment": r.publicationVersion, "predictionsSHA256": report.PredictionsSHA256, "goldSHA256": report.GoldSHA256}}, &link)
		if err != nil {
			return err
		}
		if (status != 200 && status != 201) || link.DatasetRunName != run || link.DatasetItemID != r.ID || link.TraceID != trace {
			return fmt.Errorf("run item acknowledgement missing or mismatched (HTTP %d)", status)
		}
	}
	return c.publishRunScores(ctx, dataset, run, rows, report)
}
func runPublication(ctx context.Context, args []string, out io.Writer) error {
	f := flag.NewFlagSet("publish", flag.ContinueOnError)
	pred := f.String("predictions", "", "experiment JSONL")
	metric := f.String("metrics", "", "semantic metrics JSON report")
	dataset := f.String("dataset", "", "existing frozen pilot dataset")
	base := f.String("base-url", "", "explicit evaluation project origin")
	apply := f.Bool("upload", false, "publish using verified v3.100.0 API contract")
	apiVersion := f.String("api", "v3", "v3 or cloud-v4")
	readback := f.Bool("readback", false, "verify an existing Cloud v4 experiment using GET only")
	ledger := f.String("ledger", "", "persistent directory shared by all retries")
	frozen := f.String("dataset-file", "", "frozen labeled dataset used as scoring gold")
	manifest := f.String("manifest", "", "freeze manifest")
	approval := f.String("approval", "", "operator-approved publication scope JSON")
	if err := f.Parse(args); err != nil {
		return err
	}
	if (*apiVersion != "v3" && *apiVersion != "cloud-v4") || (*readback && (*apply || *apiVersion != "cloud-v4")) {
		return errors.New("invalid publication API or readback mode")
	}
	if f.NArg() != 0 || *dataset == "" || *dataset == "." || *dataset == ".." || strings.ContainsAny(*dataset, "/\\") {
		return errors.New("a single-segment dataset name is required")
	}
	predictions, err := os.ReadFile(*pred)
	if err != nil {
		return err
	}
	metrics, err := os.ReadFile(*metric)
	if err != nil {
		return err
	}
	rows, report, scores, err := readPublication(predictions, metrics)
	if err != nil {
		return err
	}
	if err := verifyPublicationScope(rows, report, *frozen, *manifest, *approval, *base, *dataset, *apply); err != nil {
		return err
	}
	if *frozen == "" {
		report.Strata = nil
	}
	run := rows[0].Mode + "-" + rows[0].RunID + "-" + pubDigest(metrics)[:16]
	if rows[0].Dirty == "true" {
		run = "diagnostic-" + run
	}
	if *apiVersion == "cloud-v4" {
		run = cloudExperimentName(rows[0])
	}
	if *apply || *readback {
		u, err := url.Parse(*base)
		if err != nil || u == nil || (u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) || (*apiVersion == "v3" && *ledger == "") {
			return errors.New("explicit HTTPS endpoint (or loopback HTTP) and persistent ledger required")
		}
		c, err := newLangfuseClient(*base, os.Getenv("NAGI_EVAL_PUBLIC_KEY"), os.Getenv("NAGI_EVAL_SECRET_KEY"))
		if err != nil {
			return err
		}
		if *apiVersion == "cloud-v4" {
			return c.cloudExperiment(ctx, *dataset, rows, report, scores, *apply, out)
		}
		if err = os.MkdirAll(*ledger, 0700); err != nil {
			return err
		}
		if err = c.publishResults(ctx, *dataset, run, *ledger, rows, report, scores); err != nil {
			return err
		}
	}
	total := 0
	for _, r := range scores {
		total += len(r.Scores)
	}
	_, err = fmt.Fprintf(out, "upload=%t run=%s items=%d scores=%d\n", *apply, run, len(rows), total)
	return err
}
