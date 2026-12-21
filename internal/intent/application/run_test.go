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
		Decision: domain.DecisionSilent, ReasonCode: "not_addressed", RunID: "run-1", FlowVersion: domain.SceneFlowVersion,
		Steps: append(append([]domain.Step{}, base...), domain.Step{Index: 4, NodeID: domain.NodeDecision, Status: domain.NodeStatusExecuted}),
	}
	run := BuildRunFromDecision(final, contracts.Delivery{})
	if run.FlowVersion != domain.SceneFlowVersion || len(run.Nodes) != 5 || len(run.Edges) != 7 {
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

// TestHistoricalSceneFlowProjectsStoredNodeOrder checks the v2 node order from a stored scoring run.
// TestHistoricalSceneFlowProjectsStoredNodeOrder 核对历史 v2 评分运行的存档节点顺序。
func TestHistoricalSceneFlowProjectsStoredNodeOrder(t *testing.T) {
	record := contracts.DecisionRecord{
		FlowVersion: domain.SceneFlowVersion,
		Steps: []contracts.DecisionStep{
			{Index: 0, NodeID: domain.NodePreprocess, Status: domain.NodeStatusExecuted},
			{Index: 1, NodeID: domain.NodeContext, Status: domain.NodeStatusExecuted},
			{Index: 2, NodeID: domain.NodeClassify, Status: domain.NodeStatusExecuted},
			{Index: 3, NodeID: domain.NodeRules, Status: domain.NodeStatusExecuted},
			{Index: 4, NodeID: domain.NodeScore, Status: domain.NodeStatusExecuted},
			{Index: 5, NodeID: domain.NodeDecision, Status: domain.NodeStatusExecuted},
		},
	}
	run := BuildRunFromRecord(record, contracts.Delivery{})
	flow := domain.SceneFlow()
	if len(run.Nodes) != len(flow.Nodes) {
		t.Fatalf("run nodes=%d flow nodes=%d", len(run.Nodes), len(flow.Nodes))
	}
	for i, node := range flow.Nodes {
		if run.Nodes[i].NodeID != node.NodeID {
			t.Fatalf("run node %d = %+v, flow node = %+v", i, run.Nodes[i], node)
		}
	}
}

func TestGroupClassificationFlowProjectsSnapshotFields(t *testing.T) {
	const summary = "群聊收话人：本机器人 · 无需回应"
	cls := domain.Classification{Available: true, PrimaryScene: domain.UnknownSceneID, Target: domain.TargetUnknown,
		GroupParticipation: &domain.GroupParticipationResult{
			Status: "complete", Relation: domain.GroupRelationNoResponse, Addressee: "bot", ResponseNeed: "none",
			SemanticRelation: "new", MessageState: domain.MessageStateComplete, MatchedName: "小折",
		},
	}
	if got := cls.SceneSummary(); got != summary {
		t.Fatalf("classification summary = %q, want %q", got, summary)
	}
	record := contracts.DecisionRecord{
		FlowVersion: domain.SceneFlowVersion,
		Steps: []contracts.DecisionStep{{
			Index: 2, NodeID: domain.NodeClassify, Status: domain.NodeStatusExecuted,
			Summary: summary, Detail: map[string]any{"GroupParticipation": true},
		}},
	}
	run := BuildRunFromRecord(record, contracts.Delivery{})
	if len(run.Nodes) != 1 {
		t.Fatalf("run nodes = %+v", run.Nodes)
	}
	node := run.Nodes[0]
	stored := node.Detail
	detail := GroupClassificationDetail(cls, stored)
	if stored["GroupParticipation"] != true || stored["Scene"] != nil || stored["Confidence"] != nil || stored["Addressee"] != nil {
		t.Fatalf("stored node = %+v", stored)
	}
	if node.NodeID != domain.NodeClassify || detail["Addressee"] != "bot" || detail["ResponseNeed"] != "none" ||
		detail["MatchedName"] != nil || node.Summary != summary {
		t.Fatalf("summary = %q, projected detail = %+v", node.Summary, detail)
	}
}

func TestDialogueRunProjectsActualReviewBranch(t *testing.T) {
	for _, tc := range []struct {
		reviewStatus, nodeStatus, finalStage string
		requests                             int
	}{
		{"not_needed", domain.NodeStatusSkipped, "first", 1},
		{"applied", domain.NodeStatusExecuted, "review", 2},
		{"timeout", domain.NodeStatusFailed, "first", 2},
	} {
		t.Run(tc.reviewStatus, func(t *testing.T) {
			first := &domain.ParticipationDecision{Addressee: "bot", Relation: "new"}
			audit := &domain.DialogueAudit{
				First: first, Final: first, ReviewStatus: tc.reviewStatus, FinalStage: tc.finalStage,
				ConversationState: "active", TurnKind: "invitation", Interrupted: true,
				SemanticRequests: tc.requests, SemanticLimit: 2, FirstLatencyMS: 15,
			}
			if tc.finalStage == "review" {
				audit.Reviewed = &domain.ParticipationDecision{Addressee: "bot", Relation: "continuation"}
				audit.Final = audit.Reviewed
			}
			cls := domain.Classification{Available: true, ParticipationFreeze: &domain.GroupParticipationFreeze{Dialogue: audit}}
			decision := domain.FinalDecision{Decision: domain.DecisionReply, FlowVersion: domain.FlowVersion}
			decision.Steps = dialogueSteps(domain.Input{}, cls, domain.MetadataSignals{}, domain.HardRule{}, decision, true)
			run := BuildRunFromDecision(decision, contracts.Delivery{})
			for i, node := range domain.FixedFlow().Nodes {
				if run.Nodes[i].NodeID != node.NodeID || run.Nodes[i].Version != node.Version {
					t.Fatalf("node %d = %+v", i, run.Nodes[i])
				}
			}
			if run.Nodes[1].Detail["ConversationState"] != "active" || run.Nodes[2].DurationMS != 15 ||
				run.Nodes[3].Status != tc.nodeStatus || run.Nodes[5].Detail["FinalStage"] != tc.finalStage ||
				run.Nodes[5].Detail["SemanticRequests"] != tc.requests {
				t.Fatalf("run = %+v", run)
			}
			edges := map[string]string{}
			for _, edge := range run.Edges {
				edges[edge.EdgeID] = edge.Status
			}
			reviewed := tc.nodeStatus != domain.NodeStatusSkipped
			if (edges["e_classify_review"] == domain.EdgeStatusTaken) != reviewed ||
				(edges["e_review_rules"] == domain.EdgeStatusTaken) != reviewed ||
				(edges["e_classify_rules"] == domain.EdgeStatusTaken) == reviewed {
				t.Fatalf("edges = %+v", edges)
			}
		})
	}
}

func TestDialogueStepsRecordObligationAndKeepModelAnswersSeparate(t *testing.T) {
	window := RelationShadowInput{
		HistoryAllowed: true,
		TriggerID:      "m3",
		Messages: []RelationShadowMessage{
			{ID: "m1", rowID: 1, senderID: 10},
			{ID: "m2", rowID: 2, senderID: 20},
			{ID: "m3", rowID: 3, senderID: 10},
		},
	}
	freeze := FreezeParticipationWindow(window)
	first := &domain.ParticipationDecision{Addressee: "other", ResponseNeed: "none"}
	reviewed := &domain.ParticipationDecision{Addressee: "bot", ResponseNeed: "none", Refs: []string{"m1"}}
	final := &domain.ParticipationDecision{Addressee: "bot", ResponseNeed: "needed", Refs: []string{"m3"}}
	freeze.Dialogue = &domain.DialogueAudit{
		First: first, Reviewed: reviewed, Final: final, ReviewStatus: "rejected", FinalStage: "evidence",
		ConflictReasons: []string{"response_obligation"}, ResponseObligation: "direct_name", ObligationRefs: []string{"m3"},
		DecisionSource: "evidence", ReviewVeto: "unverified_no_response",
	}
	participation := &domain.GroupParticipationResult{
		Action: "new_to_bot", Participation: "required", InformationNeeds: []string{"history"},
		TaskEffectTarget:  &domain.GroupTurnBinding{InteractionID: "internal-binding", SourceRowID: 1, ReplyRowID: 2},
		SubjectResolution: domain.SubjectResolved,
		MemorySubjects: []domain.MemorySubject{{
			UserID: 999999, Alias: "member_2", EvidenceRowID: 111, EvidenceMessageID: 222,
			EvidenceKind: domain.SubjectContinuation, OriginalEvidenceKind: domain.SubjectMention, Category: "game",
		}},
	}
	participation.PreviousTaskEffect.Effect = "pause"
	cls := domain.Classification{Available: true, ParticipationFreeze: freeze, GroupParticipation: participation}
	decision := domain.FinalDecision{Decision: domain.DecisionReply, FlowVersion: domain.FlowVersion}
	decision.Steps = dialogueSteps(domain.Input{}, cls, domain.MetadataSignals{}, domain.HardRule{}, decision, true)
	run := BuildRunFromDecision(decision, contracts.Delivery{})
	if run.Nodes[1].Detail["DialogueHistoryCount"] != 2 || run.Nodes[1].Detail["HistoryCount"] != nil {
		t.Fatalf("context = %+v", run.Nodes[1])
	}
	for i, want := range map[int]*domain.ParticipationDecision{2: first, 3: reviewed, 5: final} {
		got, ok := run.Nodes[i].Detail["Judgment"].(*domain.ParticipationDecision)
		if !ok || got.Addressee != want.Addressee || got.ResponseNeed != want.ResponseNeed || len(got.Refs) != 0 {
			t.Fatalf("judgment at node %d = %+v", i, got)
		}
	}
	review, result := run.Nodes[3], run.Nodes[5]
	sources, ok := result.Detail["SubjectSources"].(map[string]map[string]string)
	if !ok || len(sources) != 1 || len(sources["member_2"]) != 3 || sources["member_2"]["kind"] != "continuation" ||
		sources["member_2"]["original_kind"] != "mention" || sources["member_2"]["category"] != "game" ||
		run.Nodes[2].Detail["SubjectSources"] != nil || review.Detail["SubjectSources"] != nil {
		t.Fatalf("public subject evidence = %+v", sources)
	}
	action, ok := result.Detail["DialogueAction"].(*contracts.DialogueAction)
	if !ok || action.Action != "new_to_bot" || action.Participation != "required" ||
		action.PreviousTaskEffect != "pause" || !action.TaskEffectTargetBound ||
		len(action.InformationNeeds) != 1 || action.InformationNeeds[0] != "history" {
		t.Fatalf("public dialogue action = %+v", action)
	}
	if review.Status != domain.NodeStatusExecuted || review.Detail["ReviewVeto"] != "unverified_no_response" ||
		result.Detail["DecisionSource"] != "evidence" || result.Detail["ResponseObligation"] != "direct_name" ||
		result.Detail["ObligationRefs"] != nil {
		t.Fatalf("review = %+v, final = %+v", review, result)
	}
	refs, ok := decision.Steps[5].Detail["ObligationRefs"].([]string)
	if !ok || len(refs) != 1 || refs[0] != "m3" {
		t.Fatalf("original obligation refs = %+v", refs)
	}
}

func TestHistoricalBlockedReview(t *testing.T) {
	record := contracts.DecisionRecord{FlowVersion: domain.FlowVersion, ReasonCode: "background_impression_changed", Steps: []contracts.DecisionStep{{NodeID: domain.NodeReview, Branch: "not_supported", Status: domain.NodeStatusSkipped, DurationMS: 58}}}
	node := BuildRunFromRecord(record, contracts.Delivery{}).Nodes[0]
	if node.Status != domain.NodeStatusFailed || node.Branch != "blocked" || node.Summary != "复核中断，交流印象依据已变化，首判未采用" {
		t.Fatalf("review=%+v", node)
	}
	record.Steps[0].DurationMS = 0
	if BuildRunFromRecord(record, contracts.Delivery{}).Nodes[0].Branch != "not_supported" {
		t.Fatal("rewrote unsupported review")
	}
}
