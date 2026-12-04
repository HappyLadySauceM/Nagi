package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"slices"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/application"
)

const jointBaselineSHA = "7e091096d7105559e0aba6a2af0dfd0a49667d31b809e802e3d57ca8aaf55912"

type jointRowSeal struct {
	ID           string `json:"id"`
	InputSHA     string `json:"input_sha256"`
	TurnsSHA     string `json:"synthetic_turns_sha256"`
	GoldSHA      string `json:"gold_sha256"`
	ProjectedSHA string `json:"projected_sha256"`
	RequestSHA   string `json:"request_sha256"`
	BaselineSHA  string `json:"baseline_row_sha256,omitempty"`
}

type jointRow struct {
	Event string `json:"event"`
	jointRowSeal
	ModelResult   application.RelationShadowModelResult `json:"model_result"`
	ShadowAction  *string                               `json:"shadow_action"`
	Delivery      *bool                                 `json:"delivery"`
	HTTP          int                                   `json:"http,omitempty"`
	Attempts      int                                   `json:"attempts"`
	DurationMS    int64                                 `json:"duration_ms"`
	ResponseSHA   string                                `json:"response_sha256,omitempty"`
	ReturnedModel string                                `json:"returned_model,omitempty"`
	Finish        string                                `json:"finish,omitempty"`
	Usage         jointUsage                            `json:"usage"`
}

type baselineRow struct {
	Event           string `json:"event"`
	ID              string `json:"id"`
	Target          string `json:"target"`
	Status          string `json:"status"`
	DurationMS      int64  `json:"durationMs"`
	Input           *int   `json:"inputTokens"`
	Output          *int   `json:"outputTokens"`
	TargetCorrect   bool   `json:"targetCorrect"`
	RelationCorrect bool   `json:"focusRelationCorrect"`
	AllThreeCorrect bool   `json:"allThreeCorrect"`
}

type jointPrepared struct {
	seal     jointRowSeal
	in       application.RelationShadowInput
	label    jointGold
	baseline baselineRow
}

func jointLines(data []byte) [][]byte {
	return bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
}

func prepareJoint(baseline []byte) ([]jointPrepared, map[string]any, error) {
	if jointSHA(baseline) != jointBaselineSHA {
		return nil, nil, errors.New("SystemOne baseline SHA mismatch")
	}
	cases, _ := jointFixtures.ReadFile(jointFixture + "inputs.jsonl")
	gold, _ := jointFixtures.ReadFile(jointFixture + "gold.jsonl")
	facts, _ := jointFixtures.ReadFile(jointFixture + "synthetic-turns.jsonl")
	ca, goRows, fa, prev := jointLines(cases), jointLines(gold), jointLines(facts), jointLines(baseline)
	if len(ca) != 10 || len(goRows) != len(ca) || len(fa) != len(ca) || len(prev) != 10 {
		return nil, nil, errors.New("joint cohort is incomplete")
	}
	var provenance struct {
		Rows []struct {
			ID               string
			FrozenLineSHA256 string
		}
	}
	if json.Unmarshal(prev[0], &provenance) != nil || len(provenance.Rows) != 8 {
		return nil, nil, errors.New("invalid SystemOne provenance")
	}
	rows := make([]jointPrepared, 0, len(ca))
	seals := make([]jointRowSeal, 0, len(ca))
	promptSHA, schemaSHA := "", ""
	for i, raw := range ca {
		var input jointCase
		var label jointGold
		var turns jointTurns
		if jointDecode(raw, &input) != nil || jointDecode(goRows[i], &label) != nil || jointDecode(fa[i], &turns) != nil {
			return nil, nil, errors.New("invalid synthetic fixture JSON")
		}
		id := fmt.Sprintf("syn-%02d", i+1)
		if i == 8 {
			id = "syn-cross-agent"
		}
		if i == 9 {
			id = "syn-cross-human"
		}
		if input.ID != id || label.ID != id || label.Pair == "" || label.Anchor == "" || label.Relation == "" || label.Topic == "" || i%2 == 0 && (label.Arm != "agent" || label.Recipient != "agent" || label.Action != "reply") || i%2 == 1 && (label.Arm != "human" || label.Pair != rows[i-1].label.Pair || label.Recipient == "agent" || label.Action != "silent") {
			return nil, nil, errors.New("invalid frozen joint gold")
		}
		p := jointPrepared{label: label, seal: jointRowSeal{ID: id, InputSHA: jointSHA(raw), TurnsSHA: jointSHA(fa[i]), GoldSHA: jointSHA(goRows[i])}}
		if i < 8 {
			if provenance.Rows[i].ID != id || provenance.Rows[i].FrozenLineSHA256 != p.seal.InputSHA || json.Unmarshal(prev[i+1], &p.baseline) != nil || p.baseline.Event != "row" || p.baseline.ID != id {
				return nil, nil, errors.New("SystemOne row does not match frozen input")
			}
			p.seal.BaselineSHA = jointSHA(prev[i+1])
		}
		var err error
		p.in, err = jointProject(input, turns)
		if err != nil {
			return nil, nil, err
		}
		if p.in.HistoryGap || len(p.in.Messages) != len(input.State.Messages) || p.in.TriggerID != input.State.Trigger {
			return nil, nil, errors.New("projected window is incomplete")
		}
		trigger := p.in.Messages[len(p.in.Messages)-1]
		if i%2 == 1 && trigger.Text != rows[i-1].in.Messages[len(rows[i-1].in.Messages)-1].Text {
			return nil, nil, errors.New("pair trigger texts differ")
		}
		if !slices.ContainsFunc(p.in.Messages, func(m application.RelationShadowMessage) bool {
			return m.ID == label.Anchor && m.Sender == label.Recipient && m.ID != p.in.TriggerID
		}) {
			return nil, nil, errors.New("gold anchor absent from window")
		}
		application.RunRelationShadowModel(context.Background(), p.in, func(_ context.Context, req application.RelationShadowModelRequest) ([]byte, error) {
			promptSHA = jointSHA([]byte(req.SystemPrompt))
			schemaSHA = jointSHA(req.ResponseSchema)
			p.seal.ProjectedSHA = jointSHA([]byte(req.UserPrompt))
			p.seal.RequestSHA = jointSHA(jointPayload(req))
			return nil, nil
		})
		if p.seal.RequestSHA == "" {
			return nil, nil, errors.New("could not project joint prompt")
		}
		rows = append(rows, p)
		seals = append(seals, p.seal)
	}
	return rows, map[string]any{
		"event": "preflight", "protocol": "openai-chat-completions-schema-in-prompt-v1", "model": jointModel, "destination_sha256": jointDestinationSHA, "max_tokens": jointMaxTokens, "reasoning_effort": "no_think", "temperature": 0, "timeout_ms": jointTimeout.Milliseconds(), "max_attempts": 10, "retries": 0, "qq": false,
		"source_commit": "b4bff2654e185099879aae73542adfcb49b29fa0", "inputs_sha256": jointSHA(cases), "gold_sha256": jointSHA(gold), "synthetic_turns_sha256": jointSHA(facts), "baseline_sha256": jointBaselineSHA, "prompt_sha256": promptSHA, "schema_sha256": schemaSHA, "rows": seals,
	}, nil
}

func runJoint(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("joint-synthetic", flag.ContinueOnError)
	baselineFile := flags.String("baseline", "", "previous SystemOne ledger")
	dispatch := flags.String("dispatch-seal", "", "preflight JSON file for opt-in one-shot dispatch")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *baselineFile == "" || flags.NArg() != 0 {
		return errors.New("a sealed -baseline ledger is required")
	}
	baseline, err := jointRead(*baselineFile)
	if err != nil {
		return err
	}
	rows, sealed, err := prepareJoint(baseline)
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	bin, err := os.ReadFile(executable)
	if err != nil {
		return err
	}
	sealed["binary_sha256"] = jointSHA(bin)
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" || s.Key == "vcs.modified" {
				sealed[s.Key] = s.Value
			}
		}
	}
	seal, _ := json.Marshal(sealed)
	seal = append(seal, '\n')
	if *dispatch == "" {
		_, err := out.Write(seal)
		return err
	}
	frozen, err := jointRead(*dispatch)
	if err != nil || !bytes.Equal(frozen, seal) {
		return errors.New("joint dispatch seal mismatch")
	}
	ctx, cancel := context.WithTimeout(context.Background(), jointTimeout)
	h, err := loadJointHTTP(ctx, os.Getenv("NAGI_SHADOW_HY4_CONFIG"))
	cancel()
	if err != nil {
		return err
	}
	marker, err := os.OpenFile(*dispatch+".started", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot claim joint dispatch seal")
	}
	if _, err = marker.WriteString(jointSHA(seal) + "\n"); err != nil {
		_ = marker.Close()
		return err
	}
	if err = marker.Sync(); err != nil {
		_ = marker.Close()
		return err
	}
	if err = marker.Close(); err != nil {
		return err
	}
	if _, err = out.Write(seal); err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	results := make([]jointRow, 0, len(rows))
	for _, p := range rows {
		row := jointRow{Event: "row", jointRowSeal: p.seal}
		if err = enc.Encode(struct {
			Event string `json:"event"`
			jointRowSeal
		}{"attempt", p.seal}); err != nil {
			return err
		}
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), jointTimeout)
		row.ModelResult = application.RunRelationShadowModel(ctx, p.in, func(ctx context.Context, req application.RelationShadowModelRequest) ([]byte, error) {
			payload := jointPayload(req)
			if jointSHA(payload) != p.seal.RequestSHA || row.Attempts != 0 {
				return nil, errors.New("joint payload differs from seal")
			}
			return h.call(ctx, payload, &row)
		})
		cancel()
		row.DurationMS = time.Since(start).Milliseconds()
		row.ShadowAction = jointAction(row.ModelResult)
		if err = enc.Encode(row); err != nil {
			return err
		}
		results = append(results, row)
	}
	return enc.Encode(summarizeJoint(rows, results))
}

func jointRead(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 64<<10+1))
	if err != nil || len(b) > 64<<10 {
		return nil, errors.New("cannot read joint seal or baseline")
	}
	return b, nil
}
