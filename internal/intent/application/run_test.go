// Tests for prompt resolution fallback and run projection.
// Prompt 解析兜底与运行投影的测试。
package application

import (
	"context"
	"encoding/json"
	"errors"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

type fakePromptRepo struct {
	active    domain.PromptRecord
	found     bool
	activeErr error
}

func (f *fakePromptRepo) Active(context.Context, string, string) (domain.PromptRecord, bool, error) {
	return f.active, f.found, f.activeErr
}
func (*fakePromptRepo) List(context.Context) ([]domain.PromptRecord, error) { return nil, nil }
func (*fakePromptRepo) Versions(context.Context, string) ([]domain.PromptRecord, error) {
	return nil, nil
}
func (*fakePromptRepo) Get(context.Context, int64) (domain.PromptRecord, error) {
	return domain.PromptRecord{}, nil
}
func (*fakePromptRepo) GetIncludingDeleted(context.Context, int64) (domain.PromptRecord, error) {
	return domain.PromptRecord{}, nil
}
func (*fakePromptRepo) DeleteVersion(context.Context, int64, int64) error { return nil }
func (*fakePromptRepo) CreateDraft(context.Context, string, string, string, domain.Prompt, string, string, string) (domain.PromptRecord, error) {
	return domain.PromptRecord{}, nil
}
func (*fakePromptRepo) UpdateDraft(context.Context, int64, string, domain.Prompt) (domain.PromptRecord, error) {
	return domain.PromptRecord{}, nil
}
func (*fakePromptRepo) Publish(context.Context, int64) error        { return nil }
func (*fakePromptRepo) Rollback(context.Context, string, int) error { return nil }

func TestPromptServiceFallsBackToBuiltinWithoutLocalVersion(t *testing.T) {
	service := NewPromptService(&fakePromptRepo{}, testLogger(), intentinfra.PromptCodec{})
	got := service.Resolve(context.Background(), domain.PromptProviderSystemOne)
	if got.Source != domain.PromptSourceBuiltin || got.Version != 1 || got.SystemOne == nil {
		t.Fatalf("fallback prompt = %+v", got)
	}
	if got.FallbackReason != "no_local_published_prompt" {
		t.Fatalf("fallback reason = %q", got.FallbackReason)
	}
}

func TestPromptServiceUsesPublishedLocalVersion(t *testing.T) {
	builtin := domain.BuiltinPrompt(domain.PromptProviderSystemOne)
	service := NewPromptService(&fakePromptRepo{
		found: true,
		active: domain.PromptRecord{
			PromptID: builtin.ID, Name: "local prompt", Provider: domain.PromptProviderSystemOne,
			Version: 3, Status: domain.PromptStatusPublished, Source: domain.PromptSourceLocal,
			Hash: builtin.Hash, Content: domain.PromptContentJSON(builtin),
		},
	}, testLogger(), intentinfra.PromptCodec{})
	got := service.Resolve(context.Background(), domain.PromptProviderSystemOne)
	if got.Source != domain.PromptSourceLocal || got.Version != 3 || got.Name != "local prompt" {
		t.Fatalf("local prompt = %+v", got)
	}
}

func TestPromptServiceFallsBackOnInvalidLocalContent(t *testing.T) {
	service := NewPromptService(&fakePromptRepo{
		found: true,
		active: domain.PromptRecord{
			PromptID: domain.BuiltinPromptID, Name: "bad", Provider: domain.PromptProviderSystemOne,
			Version: 2, Status: domain.PromptStatusPublished, Source: domain.PromptSourceLocal,
			Content: json.RawMessage(`{"Provider":"systemone"}`),
		},
	}, testLogger(), intentinfra.PromptCodec{})
	got := service.Resolve(context.Background(), domain.PromptProviderSystemOne)
	if got.Source != domain.PromptSourceBuiltin || got.FallbackReason != "invalid_local_prompt" {
		t.Fatalf("invalid fallback = %+v", got)
	}
}

func TestPromptServiceFallsBackOnRepositoryError(t *testing.T) {
	service := NewPromptService(&fakePromptRepo{activeErr: errors.New("db down")}, testLogger(), intentinfra.PromptCodec{})
	got := service.Resolve(context.Background(), domain.PromptProviderSystemOne)
	if got.Source != domain.PromptSourceBuiltin || got.FallbackReason != "prompt_store_error" {
		t.Fatalf("error fallback = %+v", got)
	}
}

func TestBuildRunFromDecisionHasFixedNodesAndEdges(t *testing.T) {
	base := []domain.Step{
		{Index: 0, NodeID: domain.NodePreprocess, Status: domain.NodeStatusExecuted},
		{Index: 1, NodeID: domain.NodeContext, Status: domain.NodeStatusExecuted},
		{Index: 2, NodeID: domain.NodeClassify, Status: domain.NodeStatusExecuted},
		{Index: 3, NodeID: domain.NodeRules, Status: domain.NodeStatusExecuted},
	}
	final := domain.FinalDecision{
		Decision: domain.DecisionSilent, ReasonCode: "not_addressed", RunID: "run-1", FlowVersion: domain.FlowVersion,
		Steps: append(append([]domain.Step{}, base...), domain.Step{Index: 4, NodeID: domain.NodeDecision, Status: domain.NodeStatusExecuted}),
	}
	run := BuildRunFromDecision(final, contracts.Delivery{})
	if run.FlowVersion != domain.FlowVersion || len(run.Nodes) != 5 || len(run.Edges) != 7 {
		t.Fatalf("run nodes=%d edges=%d", len(run.Nodes), len(run.Edges))
	}
	// The mandatory-rule hit ends at the rules node: the score edge is not taken.
	// 强制规则命中在规则节点结束：评分边未走过。
	for _, edge := range run.Edges {
		if edge.EdgeID == "e_rules_score" && edge.Status != domain.EdgeStatusNotTaken {
			t.Fatalf("rules_score edge = %+v", edge)
		}
		if edge.EdgeID == "e_rules_decision" && edge.Status != domain.EdgeStatusTaken {
			t.Fatalf("rules_decision edge = %+v", edge)
		}
	}
	// The scoring fall-through walks rules → score → decision instead.
	// 兜底评分路径改为 rules → score → decision。
	final.ReasonCode = "score_reply"
	final.Steps = append(append([]domain.Step{}, base...),
		domain.Step{Index: 4, NodeID: domain.NodeScore, Status: domain.NodeStatusExecuted},
		domain.Step{Index: 5, NodeID: domain.NodeDecision, Status: domain.NodeStatusExecuted})
	run = BuildRunFromDecision(final, contracts.Delivery{})
	for _, edge := range run.Edges {
		if edge.EdgeID == "e_rules_score" && edge.Status != domain.EdgeStatusTaken {
			t.Fatalf("fallthrough rules_score edge = %+v", edge)
		}
		if edge.EdgeID == "e_rules_decision" && edge.Status != domain.EdgeStatusNotTaken {
			t.Fatalf("fallthrough rules_decision edge = %+v", edge)
		}
		if edge.EdgeID == "e_score_decision" && edge.Status != domain.EdgeStatusTaken {
			t.Fatalf("fallthrough score_decision edge = %+v", edge)
		}
	}
}

// TestFixedFlowOrderMatchesEngineSteps ensures the advertised node order is
// the order the pipeline actually records.
// TestFixedFlowOrderMatchesEngineSteps 验证对外节点顺序与流水线实际记录顺序一致。
func TestFixedFlowOrderMatchesEngineSteps(t *testing.T) {
	in := domain.Input{Policy: scopedomain.Policy{Enabled: true, ReplyMode: scopedomain.ModeIntentBased}, Activity: domain.BotActivity{Known: true}}
	meta := domain.MetadataSignals{}
	cls := domain.Classification{Available: true, PrimaryScene: "A01", Target: domain.TargetSelfAgent,
		MessageState: domain.MessageStateComplete, Control: domain.ControlNone}
	hard := domain.EvaluateHardRules(in, cls, meta)
	decision := domain.FinalDecision{Decision: hard.Action, ReasonCode: hard.ReasonCode, ScoreBreakdown: domain.ScoreBreakdown{Total: 85}}
	steps := engineSteps(in, cls, meta, hard, decision, 0, true)
	flow := domain.FixedFlow()
	if len(steps) != len(flow.Nodes) {
		t.Fatalf("steps=%d flow nodes=%d", len(steps), len(flow.Nodes))
	}
	for i, node := range flow.Nodes {
		if steps[i].NodeID != node.NodeID || steps[i].Index != i {
			t.Fatalf("step %d = %+v, flow node = %+v", i, steps[i], node)
		}
	}
}

func TestGroupClassificationFlowProjectsSnapshotFields(t *testing.T) {
	in := domain.Input{GroupParticipation: true}
	cls := domain.Classification{Available: true, PrimaryScene: domain.UnknownSceneID, Target: domain.TargetUnknown,
		GroupParticipation: &domain.GroupParticipationResult{
			Status: "complete", Relation: domain.GroupRelationNoResponse, Addressee: "bot", ResponseNeed: "none",
			SemanticRelation: "new", MessageState: domain.MessageStateComplete, MatchedName: "小折",
		},
	}
	steps := engineSteps(in, cls, domain.MetadataSignals{}, domain.HardRule{}, domain.FinalDecision{}, 10, true)
	step := steps[2]
	stored := step.Detail
	if stored["GroupParticipation"] != true || stored["Scene"] != nil || stored["Confidence"] != nil || stored["Addressee"] != nil {
		t.Fatalf("stored step = %+v", stored)
	}
	detail := GroupClassificationDetail(cls, stored)
	if step.NodeID != domain.NodeClassify || detail["Addressee"] != "bot" || detail["ResponseNeed"] != "none" ||
		detail["MatchedName"] != nil || step.Summary != "群聊收话人：本机器人 · 无需回应" {
		t.Fatalf("summary = %q, projected detail = %+v", step.Summary, detail)
	}
}
