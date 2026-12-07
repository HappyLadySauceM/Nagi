package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	app "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	infra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	"github.com/google/uuid"
)

//go:embed testdata/semantic-pilot/inputs.jsonl
var pilotInputs []byte

type experimentCase struct {
	domain.DecisionSnapshot
	semantic      domain.SemanticV3Input
	proactive     *bool
	historyGap    bool
	source, split string
}

type pilotCase struct {
	Reevaluation   bool                         `json:"reevaluation,omitempty"`
	NewEvidenceIDs []string                     `json:"newEvidenceIds,omitempty"`
	Candidates     []domain.SemanticV3Candidate `json:"candidates,omitempty"`
	ID             string                       `json:"id"`
	TriggerID      string                       `json:"triggerId"`
	DecisionAtMS   *int64                       `json:"decisionAtMs"`
	Messages       []struct {
		ID       string   `json:"id"`
		Sender   string   `json:"sender"`
		Text     string   `json:"text"`
		AtMS     *int64   `json:"atMs"`
		ReplyTo  string   `json:"replyTo"`
		Mentions []string `json:"mentions,omitempty"`
	} `json:"messages"`
}

func pilotSnapshots(input []byte) ([]experimentCase, error) {
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	var batch []experimentCase
	cases := map[string]bool{}
	for {
		var c pilotCase
		err := decoder.Decode(&c)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("invalid pilot input schema")
		}
		if c.ID == "" || cases[c.ID] || len(c.Messages) == 0 || c.TriggerID == "" || c.DecisionAtMS == nil || !c.Reevaluation && (len(c.NewEvidenceIDs) != 0 || c.Messages[len(c.Messages)-1].ID != c.TriggerID) {
			return nil, errors.New("invalid pilot id, trigger or clock")
		}
		cases[c.ID] = true
		in := domain.SnapshotInput{IntentAsked: true, BotName: "Nagi", CallIdentity: &domain.CallIdentity{BotID: 1, CallName: "Nagi"}, Policy: scope.Policy{Enabled: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}, Now: time.UnixMilli(*c.DecisionAtMS).UTC()}
		v3 := domain.SemanticV3Input{SelfSender: "Nagi", SelfNames: map[string]string{"call_name": "Nagi"}, TriggerID: c.TriggerID, DecisionAtMS: *c.DecisionAtMS, Candidates: c.Candidates, Reevaluation: c.Reevaluation, NewEvidenceIDs: c.NewEvidenceIDs}
		senders := map[string]int64{"Nagi": 1}
		messages := map[string]int64{}
		prevMS := int64(0)
		var replayMessages []domain.Message
		for i, m := range c.Messages {
			if m.ID == "" || messages[m.ID] != 0 || m.Sender == "" || m.Text == "" || m.AtMS == nil || *m.AtMS < prevMS || *m.AtMS > *c.DecisionAtMS {
				return nil, errors.New("invalid pilot message or future context")
			}
			prevMS = *m.AtMS
			v3.Messages = append(v3.Messages, domain.SemanticV3Message{ID: m.ID, Sender: m.Sender, Text: m.Text, AtMS: *m.AtMS, Bot: m.Sender == "Nagi", ReplyTo: m.ReplyTo, Mentions: m.Mentions})
			if senders[m.Sender] == 0 {
				senders[m.Sender] = int64(len(senders) + 1)
			}
			var segments []ob.Segment
			if m.ReplyTo != "" {
				reply := messages[m.ReplyTo]
				if reply == 0 {
					return nil, errors.New("unknown pilot reply reference")
				}
				segments = append(segments, ob.Segment{Type: ob.SegReply, Data: map[string]string{"id": strconv.FormatInt(reply, 10)}})
			}
			for _, mention := range m.Mentions {
				target := mention
				if mention != "all" {
					if mention == "" {
						return nil, errors.New("invalid pilot mention")
					}
					if senders[mention] == 0 {
						senders[mention] = int64(len(senders) + 1)
					}
					target = strconv.FormatInt(senders[mention], 10)
				}
				segments = append(segments, ob.Segment{Type: ob.SegAt, Data: map[string]string{"qq": target}})
			}
			segments = append(segments, ob.Text(m.Text))
			messages[m.ID] = int64(i + 1)
			msg := domain.Message{RowID: messages[m.ID], MessageID: messages[m.ID], SenderID: senders[m.Sender], IsBot: m.Sender == "Nagi", Text: m.Text, CreatedAt: time.UnixMilli(*m.AtMS).UTC(), Segments: segments}
			replayMessages = append(replayMessages, msg)
			if m.ID == c.TriggerID {
				in.Task = domain.Task{JobID: 1, BotID: 1, Kind: "group", TargetID: 1, ConversationID: c.ID, Message: msg, Segments: segments}
			} else if in.Task.Message.MessageID == 0 {
				in.Recent = append(in.Recent, msg)
			}
		}
		trigger := messages[c.TriggerID]
		if trigger == 0 {
			return nil, errors.New("unknown pilot trigger")
		}
		if c.Reevaluation {
			in.Request = &domain.RequestContext{ID: c.ID, OriginJobID: in.Task.JobID, OriginSenderID: in.Task.Message.SenderID, Reevaluations: 1, WaitStartedAt: in.Task.Message.CreatedAt}
			last := trigger
			for _, id := range c.NewEvidenceIDs {
				index := messages[id]
				if index <= last {
					return nil, errors.New("new evidence must follow original trigger in arrival order")
				}
				last = index
				in.Request.Delta = append(in.Request.Delta, replayMessages[index-1])
			}
		}
		if len(c.Candidates) > 3 {
			return nil, errors.New("too many focus candidates")
		}
		candidateIDs := map[string]bool{}
		for _, candidate := range c.Candidates {
			src, reply := messages[candidate.SourceID]-1, messages[candidate.ReplyID]-1
			if candidate.ID == "" || candidateIDs[candidate.ID] || src < 0 || src >= reply || reply >= int64(len(in.Recent)) || in.Recent[src].IsBot || !in.Recent[reply].IsBot {
				return nil, errors.New("invalid confirmed focus candidate")
			}
			candidateIDs[candidate.ID] = true
			if len(c.Candidates) == 1 && in.Recent[src].SenderID == in.Task.Message.SenderID {
				in.Policy.StoreMessages = true
				in.Focus = &domain.FocusTurn{SourceText: in.Recent[src].Text, Text: in.Recent[reply].Text, SentAt: in.Recent[reply].CreatedAt, MessageID: in.Recent[reply].MessageID}
			}
		}
		batch = append(batch, experimentCase{DecisionSnapshot: domain.DecisionSnapshot{Version: domain.SnapshotVersion, RunID: c.ID, Input: in}, semantic: v3, source: "synthetic", split: "regression"})
	}
	if len(batch) == 0 {
		return nil, errors.New("empty pilot")
	}
	return batch, nil
}

func experimentBatch(path, manifest, approved string) ([]experimentCase, string, error) {
	if path == "" && manifest == "" && approved == "" {
		batch, err := pilotSnapshots(pilotInputs)
		return batch, fmt.Sprintf("%x", sha256.Sum256(pilotInputs)), err
	}
	if path == "" || manifest == "" || len(approved) != 64 {
		return nil, "", errors.New("frozen experiments need --dataset-file, --manifest and --approved-dataset-sha256")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	const maxBytes = 64 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxBytes {
		return nil, "", errors.New("dataset exceeds 64 MiB")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if digest != approved {
		return nil, "", errors.New("dataset differs from approved SHA-256")
	}
	if err := runFreeze([]string{"--check", manifest}, bytes.NewReader(data), io.Discard); err != nil {
		return nil, "", err
	}
	var batch []experimentCase
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var envelope struct {
			ID, Source, Split string
			Input             json.RawMessage
		}
		err := dec.Decode(&envelope)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", errors.New("invalid freeze envelope")
		}
		cases, err := pilotSnapshots(envelope.Input)
		if err != nil || len(cases) != 1 || cases[0].RunID != envelope.ID {
			return nil, "", fmt.Errorf("row %d: input must be an unlabeled pilot case with matching id", len(batch)+1)
		}
		c := cases[0]
		c.source, c.split = envelope.Source, envelope.Split
		batch = append(batch, c)
	}
	return batch, digest, nil
}

// pilotReplay supplies frozen synthetic context and rejects business-state access.
// pilotReplay 只提供冻结的合成上下文，拒绝读写业务状态。
type pilotReplay struct{ snapshot domain.DecisionSnapshot }

func (p *pilotReplay) Snapshot(context.Context, int64) (domain.DecisionSnapshot, error) {
	return p.snapshot, nil
}
func (*pilotReplay) Resolve(context.Context, int64, scope.ScopeType, int64) (scope.Policy, error) {
	return scope.Policy{}, errors.New("pilot cannot resolve live policy")
}
func (*pilotReplay) Record(context.Context, int64, domain.FinalDecision, ...string) error {
	return errors.New("pilot cannot persist decisions")
}

type pilotClassifier struct {
	client interface {
		participationModel
		app.SemanticDecider
		DecideV3(context.Context, domain.SemanticV3Input) (domain.SemanticV3Result, error)
	}
	answer domain.Classification
	input  *domain.SemanticV3Input
	v3     domain.SemanticV3Result
}

func (p *pilotClassifier) Decide(ctx context.Context, in domain.Input) (domain.Classification, error) {
	if p.input != nil {
		v, err := p.client.DecideV3(ctx, *p.input)
		p.v3 = v
		answer := domain.Classification{Usage: v.Usage, ModelEvidence: domain.ClassificationEvidence{Target: v.Prediction.Target, FocusRelation: v.Prediction.FocusRelation, Partial: v.Status == "partial", CallFailed: err != nil}}
		p.answer = answer
		if err != nil {
			return answer, err
		}
		if v.Status != "complete" || v.Prediction.Resolution == "unknown" {
			return answer, errors.New("unavailable V3 policy input")
		}
		q := v.Prediction
		answer.Available = true
		answer.PrimaryScene = q.PrimaryScene
		answer.Target = q.Target
		answer.FocusRelation = q.FocusRelation
		answer.MessageState = q.MessageState
		answer.Control = q.Control
		answer.Confidence = *q.Confidence
		answer.AlreadyResolved = map[string]float64{"resolved": 1, "partial": 0.5, "unresolved": 0}[q.Resolution]
		p.answer = answer
		return answer, nil
	}
	answer, err := p.client.Decide(ctx, in)
	p.answer = answer
	return answer, err
}

// pilotTransport enforces the cap at HTTP dispatch and hashes the exact adapter payload.
// pilotTransport 在 HTTP 分发处限制次数，记录实际适配器请求体的摘要。
type pilotTransport struct {
	limit, calls, status int
	payloadHash          string
	endpoint             string
	shape                string
	diagnostics          map[string]any
	noThink              bool
}

func (t *pilotTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.endpoint != "" && (req.URL.String() != t.endpoint || req.Method != http.MethodPost) {
		return nil, errors.New("dispatch differs from approved experiment endpoint")
	}
	if t.calls >= t.limit {
		return nil, errors.New("pilot request budget exhausted")
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	if t.noThink {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, err
		}
		payload["chat_template_kwargs"] = json.RawMessage(`{"reasoning_effort":"no_think"}`)
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		req.ContentLength = int64(len(body))
	}
	req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(body))
	t.payloadHash = fmt.Sprintf("%x", sha256.Sum256(body))
	t.shape = "text"
	if bytes.Contains(body, []byte(`"type":"image_url"`)) {
		t.shape = "openai_image_url"
	} else if bytes.Contains(body, []byte(`"image":{"url":"data:image/`)) {
		t.shape = "systemone_image"
	}
	t.calls++
	resp, err := http.DefaultTransport.RoundTrip(req)
	if resp != nil {
		t.status = resp.StatusCode
		if t.shape == "openai_image_url" && resp.StatusCode == 200 {
			wire, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			if readErr != nil {
				return nil, readErr
			}
			resp.Body = io.NopCloser(bytes.NewReader(wire))
			var result struct {
				Choices []struct {
					Finish  string `json:"finish_reason"`
					Message struct {
						Content   string `json:"content"`
						Reasoning string `json:"reasoning_content"`
					}
				}
			}
			if json.Unmarshal(wire, &result) == nil && len(result.Choices) > 0 {
				c := result.Choices[0]
				reason := c.Finish
				switch reason {
				case "stop", "length", "content_filter", "tool_calls", "":
				default:
					reason = "other"
				}
				t.diagnostics = map[string]any{"finishReason": reason, "contentBytes": len(c.Message.Content), "reasoningBytes": len(c.Message.Reasoning), "contentValidJSON": json.Valid([]byte(c.Message.Content))}
			}
		}
	}
	return resp, err
}

func runExperiment(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("experiment", flag.ContinueOnError)
	outputLimit := flags.Int("max-output-tokens", 512, "OpenAI compatible output token budget per request (1..4096)")
	noThink := flags.Bool("hy4-no-think", false, "request HY4 flash direct responses for the frozen image experiment")
	allowInternalHTTP := flags.Bool("allow-internal-http", false, "use an explicitly approved .local HTTP gateway for the frozen synthetic image pair")
	provider := flags.String("provider", "openai-compatible", "openai-compatible or jev")
	endpoint := flags.String("endpoint", "", "authorized OpenAI-compatible chat completions URL")
	model := flags.String("model", "", "provider model identifier")
	mode := flags.String("mode", "", "stub or model")
	variant := flags.String("variant", "E0", "E0 baseline, E2 semantic V3 or E3 GroupParticipation")
	settingsRevision := flags.Int64("settings-revision", 0, "saved settings revision used to select the E3 model, if known")
	turnInputs := flags.String("turn-inputs", "", "frozen synthetic turn-link input JSONL; E3 only")
	dataset := flags.String("dataset-file", "", "frozen dataset JSONL")
	manifest := flags.String("manifest", "", "freeze manifest")
	imageDir := flags.String("image-pair", "", "directory with frozen synthetic pair a.png/b.png; E2 only")
	approved := flags.String("approved-dataset-sha256", "", "exact dataset approved for this experimental endpoint")
	limit := flags.Int("max-requests", 0, "maximum dispatched requests for this run")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*model) == "" || (*mode != "stub" && *mode != "model") || *limit <= 0 {
		return errors.New("experiment requires --mode stub|model, --endpoint, --model and positive --max-requests")
	}
	if *noThink && (*imageDir == "" || *provider != "openai-compatible" || !strings.HasSuffix(*model, "hy4-flash")) {
		return errors.New("HY4 direct mode requires the HY4 flash image experiment")
	}
	if *outputLimit < 1 || *outputLimit > 4096 || *provider == "jev" && *outputLimit != 512 {
		return errors.New("unsupported output limit")
	}
	if *provider != "openai-compatible" && *provider != "jev" {
		return errors.New("invalid experiment provider")
	}
	if *variant != "E0" && *variant != "E2" && *variant != "E3" {
		return errors.New("variant must be E0, E2 or E3")
	}
	u, err := url.Parse(*endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid experiment endpoint")
	}
	loopback := net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost"
	namedInternal := *allowInternalHTTP && *mode == "model" && *provider == "openai-compatible" && *imageDir != "" && strings.HasSuffix(u.Hostname(), ".local")
	if !(u.Scheme == "https" || u.Scheme == "http" && (loopback || namedInternal)) || *mode == "stub" && !loopback {
		return errors.New("use HTTPS or loopback HTTP; stub requires loopback")
	}
	var batch []experimentCase
	var dataHash string
	if *turnInputs != "" {
		if *variant != "E3" || *dataset != "" || *manifest != "" {
			return errors.New("turn inputs require E3 and their approved SHA-256")
		}
		batch, dataHash, err = participationTurnBatch(*turnInputs, *approved)
	} else {
		batch, dataHash, err = experimentBatch(*dataset, *manifest, *approved)
	}
	if err != nil {
		return err
	}
	if *imageDir != "" {
		if *variant != "E2" || *dataset != "" {
			return errors.New("image pair requires E2 and the built-in synthetic cases")
		}
		const base = `{"id":"image-%s","triggerId":"m2","decisionAtMs":2000,"messages":[{"id":"m1","sender":"Nagi","text":"请给我物品名和数量，以便登记。","atMs":0},{"id":"m2","sender":"member","text":"这个够了吗？","atMs":2000}]}`
		batch = nil
		hash := sha256.New()
		for i, name := range []string{"a", "b"} {
			data, err := os.ReadFile(filepath.Join(*imageDir, name+".png"))
			if err != nil {
				return err
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(data))
			if digest != []string{"9b28a173af662590af983d9aabd136d93e793a0d0a1b44ee02c09b6ae69c633e", "de408073f7fb0fccd61f9a75bae3d20c5c942c7336ad2df8d090602dabcd5851"}[i] {
				return errors.New("unexpected synthetic image hash")
			}
			input := []byte(fmt.Sprintf(base, name))
			cs, err := pilotSnapshots(input)
			if err != nil {
				return err
			}
			cs[0].semantic.CurrentImages = []domain.SemanticV3Image{{MIME: "image/png", Data: data, Segment: 0}}
			batch = append(batch, cs[0])
			hash.Write(input)
			hash.Write(data)
		}
		dataHash = fmt.Sprintf("%x", hash.Sum(nil))
	}
	transport := &pilotTransport{limit: *limit, noThink: *noThink, endpoint: u.String()}
	cfg := infra.JevConfig{Endpoint: u.String(), Model: *model, BotName: "Nagi", Timeout: 30 * time.Second, MaxOutputTokens: *outputLimit}
	if *mode == "model" {
		cfg.APIKey = os.Getenv("NAGI_EVAL_MODEL_API_KEY")
	}
	classifier := &pilotClassifier{client: &infra.LocalClient{Config: cfg, Client: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if *provider == "jev" {
		cfg.Transport = transport
		classifier.client, err = infra.NewJevClient(cfg, logger)
		if err != nil {
			return err
		}
	}
	store := &pilotReplay{}
	engine := domain.EngineConfig{Mode: domain.ModeBalanced, Thresholds: domain.ThresholdsForMode(domain.ModeBalanced), AllowProactive: true}
	decider, err := app.NewDecider(app.Options{Logger: logger, Scopes: store, Recorder: store, Semantic: classifier, Engine: engine})
	if err != nil {
		return err
	}
	replay := app.NewReplayService(decider, nil, store)
	runID := uuid.NewString()
	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	destinationHash := fmt.Sprintf("%x", sha256.Sum256([]byte(u.String())))
	revision := "unknown"
	dirty := "unknown"
	if build, ok := debug.ReadBuildInfo(); ok {
		for _, s := range build.Settings {
			switch s.Key {
			case "vcs.revision":
				revision = s.Value
			case "vcs.modified":
				dirty = s.Value
			}
		}
	}
	enc := json.NewEncoder(out)
	incomplete := 0
	for _, s := range batch {
		if s.proactive != nil && *s.proactive != engine.AllowProactive {
			engine.AllowProactive = *s.proactive
			decider, err = app.NewDecider(app.Options{Logger: logger, Scopes: store, Recorder: store, Semantic: classifier, Engine: engine})
			if err != nil {
				return err
			}
			replay = app.NewReplayService(decider, nil, store)
		}
		row := map[string]any{
			"id": s.RunID, "runId": runID, "startedAt": startedAt, "variant": *variant, "source": s.source, "split": s.split,
			"datasetSHA256": dataHash, "revision": revision, "dirty": dirty, "mode": *mode,
			"provider": *provider, "model": *model, "destinationSHA256": destinationHash,
			"policy": "intent_based/balanced/proactive;synthetic-v1", "prompt": "LocalClient/default",
			"maxRequests": *limit, "maxOutputTokens": cfg.MaxOutputTokens, "status": "budget_skipped",
			"target": "unavailable", "focusRelation": "unavailable", "action": "unavailable",
			"requests": 0, "inputTokens": nil, "outputTokens": nil,
		}
		if *noThink {
			row["reasoningEffort"] = "no_think"
		}
		if *provider == "jev" {
			row["prompt"] = "JevClient/default"
			delete(row, "maxOutputTokens")
		}
		if *variant == "E2" {
			classifier.input = &s.semantic
			row["prompt"] = domain.SemanticV3Schema
			row["promptHash"] = infra.SemanticV3PromptHash()
			if *provider == "jev" {
				row["promptHash"] = infra.SemanticV3JevPromptHash(s.semantic)
			}
		}
		if *variant == "E3" {
			s.Input.GroupParticipation = true
			s.Input.Policy.StoreMessages = true
			row["policy"] = domain.GroupParticipationVersion
			row["allowProactive"] = engine.AllowProactive
			row["prompt"] = "GroupParticipation"
			row["review"] = "unavailable"
			row["decisionTimeoutMs"] = 8000
			if *settingsRevision > 0 {
				row["settingsRevision"] = *settingsRevision
			}
			row["promptHash"] = fmt.Sprintf("%x", sha256.Sum256([]byte(app.GroupParticipationPrompt)))
		}
		if ctx.Err() != nil {
			row["status"] = "cancelled"
		} else if s.source == "real" && (*variant == "E0" || *variant == "E3") {
			row["status"] = "skipped"
			row["skipReason"] = "missing_historical_decision_snapshot"
			if *variant == "E0" {
				row["policy"], row["prompt"] = "unknown", "unknown"
			}
		} else if s.semantic.Reevaluation && *variant == "E0" {
			row["status"] = "reevaluation_unsupported"
		} else if transport.calls < transport.limit {
			store.snapshot = s.DecisionSnapshot
			classifier.answer = domain.Classification{}
			before := transport.calls
			transport.payloadHash = ""
			transport.shape = "not_dispatched"
			transport.diagnostics = nil
			transport.status = 0
			start := time.Now()
			var answer domain.Classification
			var decision, reason string
			var complete bool
			var callErr error
			var window app.RelationShadowInput
			if *variant == "E3" {
				answer, window, callErr = classifySyntheticParticipation(ctx, classifier.client, s)
				if callErr == nil && answer.Available {
					snapshot := s.DecisionSnapshot
					snapshot.Classification = answer
					snapshot.Input.Engine = engine
					var action domain.Decision
					action, reason, callErr = app.ShadowGroupDecision(s.Input.Task.BotID, s.Input.Task.TargetID, snapshot, domain.MetadataSignals{})
					decision, complete = string(action), callErr == nil
				}
			} else {
				result, err := replay.ReplayModel(ctx, 1)
				answer, callErr = classifier.answer, err
				decision, reason = result.Summary.Decision, result.Summary.ReasonCode
				complete = result.Replay != nil && result.Replay.Status == "completed"
			}
			row["latencyMs"], row["requests"], row["payloadSHA256"], row["httpStatus"] = time.Since(start).Milliseconds(), transport.calls-before, transport.payloadHash, transport.status
			row["inputTokens"], row["outputTokens"] = answer.Usage.InputValue(), answer.Usage.OutputValue()
			if answer.ModelEvidence.FocusRelation != "" {
				row["focusRelation"] = answer.ModelEvidence.FocusRelation
			}
			if answer.ModelEvidence.Target.Valid() && answer.ModelEvidence.Target != "other_agent" {
				row["target"] = answer.ModelEvidence.Target
			}
			if *variant == "E2" {
				row["semanticStatus"] = classifier.v3.Status
				row["semantic"] = classifier.v3.Prediction
				row["issues"] = classifier.v3.Issues
			}
			if *variant == "E3" {
				writeParticipationObservation(row, s, window, answer)
				if answer.FailureCode != "" {
					row["classificationFailure"] = answer.FailureCode
				}
			}
			if *imageDir != "" {
				row["imageSHA256"] = fmt.Sprintf("%x", sha256.Sum256(s.semantic.CurrentImages[0].Data))
				row["imageCount"] = 1
				row["requestShape"] = transport.shape
				if transport.diagnostics != nil {
					row["responseShape"] = transport.diagnostics
				}
			}
			switch {
			case *variant == "E2" && classifier.v3.Status == "skipped":
				row["status"] = "input_skipped"
			case callErr == nil && answer.Available && complete:
				action := decision
				if action == string(domain.DecisionDefer) {
					action = "wait"
				}
				row["action"], row["status"], row["scene"], row["reason"] = action, "complete", answer.PrimaryScene, reason
			case ctx.Err() != nil:
				row["status"] = "cancelled"
			case *variant == "E2" && classifier.v3.Status == "complete" && !answer.Available:
				row["status"] = "policy_unavailable"
			case answer.ModelEvidence.Partial:
				row["status"] = "partial"
			case answer.ModelEvidence.CallFailed:
				row["status"] = "request_failed"
			default:
				row["status"] = "invalid_answer"
				if transport.diagnostics["finishReason"] == "length" && transport.diagnostics["contentBytes"] == 0 {
					if n, ok := transport.diagnostics["reasoningBytes"].(int); ok && n > 0 {
						row["failureReason"] = "reasoning_only_at_output_limit"
					}
				}
			}
		}
		if row["status"] != "complete" {
			incomplete++
		}
		if err := enc.Encode(row); err != nil {
			return err
		}
	}
	if incomplete > 0 {
		return fmt.Errorf("experiment: %d/%d incomplete, %d requests dispatched", incomplete, len(batch), transport.calls)
	}
	return nil
}
