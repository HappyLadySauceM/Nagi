//go:build integration

// Integration test for the replay evaluation repository, gated by NAGI_TEST_DSN.
// 回放评估仓储的集成测试，以 NAGI_TEST_DSN 为门控。
package infrastructure

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestReplayEvaluationsRepoRoundTrip(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	jobID, botID, _ := seedJob(t, pool)
	decisions, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatalf("new decisions repo: %v", err)
	}
	if err := decisions.Record(ctx, jobID, domain.FinalDecision{
		Decision: domain.DecisionSilent, ReasonCode: "systemone_unavailable", Provider: "systemone", Model: "fixture-systemone",
		Snapshot: &domain.DecisionSnapshot{
			Version: domain.SnapshotVersion, FlowVersion: domain.FlowVersion, RunID: "run-replay-1",
			Input:    domain.SnapshotInput{Task: domain.Task{JobID: jobID, BotID: botID}, Now: time.Now().UTC()},
			Prompt:   domain.BuiltinPrompt(domain.PromptProviderSystemOne),
			HardRule: domain.HardRule{RuleID: "R08", Action: domain.DecisionReply},
		},
	}, dbtest.Claim(t, pool, jobID)); err != nil {
		t.Fatalf("record decision: %v", err)
	}
	list, err := decisions.List(ctx, contracts.DecisionQuery{BotID: botID, Limit: 1})
	if err != nil || len(list) != 1 {
		t.Fatalf("list decisions = %+v err=%v", list, err)
	}
	decisionID := list[0].ID
	if list[0].Prompt.Version != 1 || list[0].Prompt.ID != domain.BuiltinPromptID {
		t.Fatalf("decision prompt info = %+v", list[0].Prompt)
	}
	repo, err := NewReplayEvaluationsRepo(pool)
	if err != nil {
		t.Fatalf("new replay repo: %v", err)
	}
	evaluation := contracts.ReplayEvaluation{
		DecisionID: decisionID, BotID: botID, Mode: contracts.ReplayModeModel, Name: "saved", Note: "note",
		Changed:      true,
		Before:       contracts.Run{Summary: contracts.RunSummary{Decision: "silent", ReasonCode: "systemone_unavailable"}, Prompt: contracts.PromptInfo{ID: domain.BuiltinPromptID, Version: 1}},
		After:        contracts.Run{Summary: contracts.RunSummary{Decision: "reply", ReasonCode: "systemone_reply"}, Prompt: contracts.PromptInfo{ID: domain.BuiltinPromptID, Version: 2}},
		Parameters:   contracts.ReplayParameters{Provider: "systemone", Model: "fixture-systemone", PromptID: domain.BuiltinPromptID, PromptVersion: 1, SampleCount: 1, EstimatedExternalRequests: 1},
		Cost:         contracts.ReplayCost{MayIncur: true, Known: false, Text: "费用未知：未配置模型价格信息"},
		Reproduction: contracts.ReplayReproduction{FullyReproduced: false, Reasons: []string{"semantic_current"}},
	}
	saved, err := repo.Create(ctx, evaluation)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if saved.ID == 0 || saved.CreatedAt.IsZero() {
		t.Fatalf("saved = %+v", saved)
	}
	got, err := repo.Get(ctx, saved.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.DecisionID != decisionID || got.BotID != botID || !got.Changed || got.Mode != contracts.ReplayModeModel {
		t.Fatalf("got = %+v", got)
	}
	if got.After.Summary.Decision != "reply" || got.Before.Summary.Decision != "silent" {
		t.Fatalf("runs = before=%+v after=%+v", got.Before.Summary, got.After.Summary)
	}
	if got.Parameters.EstimatedExternalRequests != 1 || got.Cost.Known {
		t.Fatalf("parameters/cost = %+v / %+v", got.Parameters, got.Cost)
	}
	if len(got.Reproduction.Reasons) != 1 || got.Reproduction.Reasons[0] != "semantic_current" {
		t.Fatalf("reproduction = %+v", got.Reproduction)
	}
	items, err := repo.List(ctx, contracts.ReplayEvaluationQuery{BotID: botID, DecisionID: decisionID, Limit: 10})
	if err != nil || len(items) != 1 {
		t.Fatalf("list evaluations = %+v err=%v", items, err)
	}
	if items[0].ID != saved.ID || items[0].Summary.Decision != "reply" || len(items[0].Reproduction.Reasons) != 1 {
		t.Fatalf("summary = %+v", items[0])
	}
	// Simulate the migration's replay marker while retaining the original result.
	if _, err := pool.Exec(ctx, `UPDATE intent_replay_evaluations SET after_run=jsonb_set(after_run,'{Replay}',
	  '{"Status":"not_comparable","ReasonCode":"retired_intent_policy"}',true) WHERE id=$1`, saved.ID); err != nil {
		t.Fatal(err)
	}
	items, err = repo.List(ctx, contracts.ReplayEvaluationQuery{BotID: botID, DecisionID: decisionID, Limit: 10})
	if err != nil || len(items) != 1 || items[0].Changed || items[0].Summary.Decision != "not_comparable" ||
		items[0].Summary.ReasonCode != domain.RetiredIntentPolicy {
		t.Fatalf("retired list = %+v err=%v", items, err)
	}
	got, err = repo.Get(ctx, saved.ID)
	if err != nil || got.After.Replay == nil || got.After.Replay.Status != "not_comparable" || got.After.Summary.Decision != "reply" {
		t.Fatalf("retired stored result = %+v err=%v", got.After, err)
	}
	if _, err := repo.Get(ctx, saved.ID+1000); !errors.Is(err, ErrReplayEvaluationNotFound) {
		t.Fatalf("missing get err = %v", err)
	}
}
