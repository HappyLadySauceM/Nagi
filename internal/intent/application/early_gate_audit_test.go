package application

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	audit "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	auditdomain "github.com/HappyLadySauceM/Nagi/internal/audit/domain"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

// gateJournal enforces that skip evidence is published only for the claimed run.
// gateJournal 约束跳过证据只能发布到已认领的决策运行。
type gateJournal struct {
	recordingRecorder
	owned  bool
	fail   bool
	starts int
}

func (j *gateJournal) StartDecisionRun(context.Context, domain.Task) (string, bool, error) {
	j.starts++
	return "decision-run", j.owned, nil
}
func (*gateJournal) AppendDecisionStep(context.Context, domain.Task, string, int, string, intentcontracts.LiveDecisionFacts) error {
	return nil
}
func (*gateJournal) FailDecisionRun(context.Context, domain.Task, string, string, string) error {
	return nil
}
func (j *gateJournal) RecordDecisionRun(ctx context.Context, job int64, d domain.FinalDecision, claim string) error {
	if !j.owned || d.RunID != "decision-run" || claim != "claim" || j.fail {
		return errors.New("decision write rejected")
	}
	return j.Record(ctx, job, d, claim)
}

func (j *gateJournal) CommittedDecision(_ context.Context, _ int64, runID string) (domain.Decision, string, error) {
	if len(j.decisions) != 1 || j.decisions[0].RunID != runID {
		return "", "", errors.New("unmatched decision")
	}
	d := j.decisions[0]
	return d.Decision, d.ReasonCode, nil
}

type gateAudit struct {
	audit.AIRecorder
	starts     []auditdomain.AIEvent
	status     string
	output     []byte
	failStart  bool
	failFinish bool
}

func (a *gateAudit) RecordEvent(_ context.Context, e auditdomain.AIEvent) (auditdomain.AIEvent, error) {
	a.starts = append(a.starts, e)
	e.ID = "decision-event"
	if a.failStart {
		return e, errors.New("audit start rejected")
	}
	return e, nil
}
func (a *gateAudit) FinishEvent(_ context.Context, id, status, code string, b []byte) error {
	if id != "decision-event" || a.failFinish {
		return errors.New("audit finish rejected")
	}
	a.status, a.output = status, b
	return nil
}

func TestLiveEarlyGateAudit(t *testing.T) {
	for _, tc := range []struct {
		name, reason                                    string
		pipeline, selected, owned, audited              bool
		mode                                            scopedomain.ReplyMode
		enabled, bot, failRecord, failStart, failFinish bool
	}{
		{name: "observe", reason: domain.ReasonObserveOnly, pipeline: true, selected: true, owned: true, audited: true, mode: scopedomain.ModeObserveOnly, enabled: true},
		{name: "policy", reason: domain.ReasonPolicyDisabled, pipeline: true, selected: true, owned: true, audited: true},
		{name: "bot", reason: domain.ReasonBotSender, pipeline: true, selected: true, owned: true, audited: true, enabled: true, bot: true},
		{name: "pipeline disabled", reason: "pipeline_disabled", selected: true, owned: true, audited: true},
		{name: "not opted in", owned: true, audited: true},
		{name: "no worker audit", selected: true, owned: true},
		{name: "claim rejected", selected: true, audited: true},
		{name: "decision write rejected", reason: "pipeline_disabled", selected: true, owned: true, audited: true, failRecord: true},
		{name: "audit start rejected", reason: "pipeline_disabled", selected: true, owned: true, audited: true, failStart: true},
		{name: "audit finish rejected", reason: "pipeline_disabled", selected: true, owned: true, audited: true, failFinish: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			journal := &gateJournal{owned: tc.owned, fail: tc.failRecord}
			a := &gateAudit{failStart: tc.failStart, failFinish: tc.failFinish}
			h.decider.recorder = journal
			h.decider.scopes = focusPolicy{scopedomain.Policy{Enabled: tc.enabled, ReplyMode: tc.mode}}
			ctx := context.Background()
			if tc.audited {
				ctx = audit.WithRun(ctx, a, "worker-run")
			}
			cfg := h.decider.runtimeFor(ctx)
			cfg.Enabled, cfg.SemanticV3 = tc.pipeline, tc.selected
			cfg.Provider, cfg.Model = "fixture-provider", "configured-model"
			task := groupTask(71)
			task.Message.Text = "synthetic-sensitive-body"
			if tc.bot {
				task.Message.SenderID = task.BotID
			}
			err := h.decider.ProcessTask(WithRuntimeConfig(ctx, cfg), task)
			if (err != nil) != (tc.failRecord || tc.failStart || tc.failFinish) || h.classifier.calls != 0 {
				t.Fatalf("calls=%d err=%v", h.classifier.calls, err)
			}
			if tc.reason == "" {
				if len(a.starts) != 0 || len(journal.decisions) != 0 {
					t.Fatal("skip evidence without ownership, opt-in or worker audit")
				}
				return
			}
			if len(a.starts) != 1 || a.starts[0].Stage != "intent.decision" || a.starts[0].RunID != "worker-run" {
				t.Fatalf("events=%+v", a.starts)
			}
			if tc.failStart || tc.failRecord {
				if len(journal.decisions) != 0 || a.status == "succeeded" {
					t.Fatal("success without committed decision")
				}
				return
			}
			if len(journal.decisions) != 1 {
				t.Fatal("missing committed decision")
			}
			d := journal.decisions[0]
			snap := d.Snapshot
			if d.Decision != domain.DecisionSilent || d.Provider != cfg.Provider || d.Model != cfg.Model || d.ReasonCode != tc.reason || snap == nil || snap.RunID != d.RunID || snap.Input.WorkerAuditRunID != "worker-run" || snap.Input.GenerationEligible || snap.Input.IntentAsked || !snap.Input.SemanticV3 || snap.Classification.ExternalRequests != 0 || snap.Classification.SemanticV3.Status != "skipped" || len(snap.Classification.SemanticV3.Issues) != 1 || snap.Classification.SemanticV3.Issues[0] != tc.reason {
				t.Fatalf("unexpected skip snapshot %+v", snap)
			}
			if _, reason := frozenInput(*snap); reason != "snapshot_partial" {
				t.Fatalf("gate snapshot replay status=%q", reason)
			}
			blob, _ := json.Marshal(snap)
			if strings.Contains(string(blob)+string(a.starts[0].Input)+string(a.output), task.Message.Text) {
				t.Fatal("content in skip evidence")
			}
			if tc.failFinish {
				return
			}
			var output struct {
				Decision struct {
					Decision, ReasonCode, RunID string
					IntentAsked                 *bool
				}
			}
			if a.status != "succeeded" || json.Unmarshal(a.output, &output) != nil || output.Decision.Decision != "silent" || output.Decision.ReasonCode != tc.reason || output.Decision.RunID != d.RunID || output.Decision.IntentAsked == nil || *output.Decision.IntentAsked {
				t.Fatalf("terminal output %s", a.output)
			}
		})
	}
}
