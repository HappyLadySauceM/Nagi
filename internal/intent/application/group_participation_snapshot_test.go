package application

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

func TestGroupParticipationFreezeRestoresPrivateBindings(t *testing.T) {
	window := participationTestWindow()
	for i := range window.Messages {
		window.Messages[i].rowID = int64(i + 1)
		window.Messages[i].senderID = 42
	}
	window.Messages[1].senderID = 43
	candidate := &window.Interactions[0]
	candidate.interactionID, candidate.version = "stored-interaction", 9
	candidate.Turns[0].Current = true
	candidate.Turns[0].sourceRowID, candidate.Turns[0].replyRowID = window.Messages[0].rowID, window.Messages[1].rowID
	freeze := FreezeParticipationWindow(window)
	raw, err := json.Marshal(freeze)
	if err != nil {
		t.Fatal(err)
	}
	var loaded domain.GroupParticipationFreeze
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatal(err)
	}
	got, ok := RestoreParticipationWindow(&loaded)
	if !ok ||
		got.Messages[1].PlatformMessageID != window.Messages[1].PlatformMessageID ||
		got.Interactions[0].interactionID != candidate.interactionID || got.Interactions[0].version != candidate.version ||
		!reflect.DeepEqual(got.Interactions[0].Turns[0], candidate.Turns[0]) {
		t.Fatalf("restored window = %+v, valid=%v", got, ok)
	}
	loaded.Turns[0].ReplyRowID++
	if _, ok := RestoreParticipationWindow(&loaded); ok {
		t.Fatal("accepted a broken reply binding")
	}
}

func TestGroupParticipationSnapshotKeepsImageReferenceOnly(t *testing.T) {
	const embedded = "base64://cGljdHVyZQ=="
	segments := []ob.Segment{{Type: ob.SegText, Data: map[string]string{"text": "看这张图"}},
		{Type: ob.SegImage, Data: map[string]string{"file": embedded, "url": "https://images.example/image"}}}
	in := domain.Input{GroupParticipation: true, Task: domain.Task{Segments: segments, Message: domain.Message{Segments: segments}}}
	task := snapshotTask(in)
	ref := ParticipationImageRefs([]domain.SemanticV3Image{{MIME: "image/png", Data: []byte("picture"), Segment: 1}})
	raw, err := json.Marshal(domain.SnapshotInput{Task: task, GroupParticipationFreeze: &domain.GroupParticipationFreeze{Images: ref}})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(embedded)) || bytes.Contains(raw, []byte("images.example")) ||
		len(ref) != 1 || ref[0].Segment != 1 || len(ref[0].SHA256) != 64 || in.Task.Segments[1].Data["file"] != embedded {
		t.Fatalf("unexpected image projection: %s", raw)
	}
}

func TestRetiredGroupParticipationFreezeCannotReplay(t *testing.T) {
	snapshot := domain.DecisionSnapshot{Input: domain.SnapshotInput{
		Task: domain.Task{Kind: "group"}, GroupParticipation: true,
	}}
	for _, version := range []int{1, 2, 3} {
		snapshot.Input.GroupParticipationFreeze = &domain.GroupParticipationFreeze{Version: version}
		for _, model := range []bool{false, true} {
			// A retired freeze must stop before resolving the live model or its budget.
			if got := (&ReplayService{}).groupReplayReason(context.Background(), snapshot, model); got != domain.RetiredIntentPolicy {
				t.Errorf("version=%d model=%t reason=%q", version, model, got)
			}
		}
	}
}

type retiredSnapshotSource struct {
	snapshot domain.DecisionSnapshot
}

func (s retiredSnapshotSource) Snapshot(context.Context, int64) (domain.DecisionSnapshot, error) {
	return s.snapshot, nil
}

func (retiredSnapshotSource) Get(context.Context, int64) (contracts.DecisionRecord, error) {
	return contracts.DecisionRecord{ID: 1, Decision: string(domain.DecisionDefer), ReasonCode: "observe_human_answer"}, nil
}

func (retiredSnapshotSource) List(context.Context, contracts.DecisionQuery) ([]contracts.DecisionRecord, error) {
	return nil, nil
}

func TestRetiredIntentReplayPreservesHistoricalDecision(t *testing.T) {
	h := newEngineHarness(t)
	repo := retiredSnapshotSource{snapshot: domain.DecisionSnapshot{
		Version: domain.SnapshotVersion, MissingFields: []string{domain.RetiredIntentPolicy},
	}}
	replay := NewReplayService(h.decider, repo, repo)
	before, after, changed, err := replay.Recalculate(t.Context(), 1)
	if err != nil || changed || before.Summary.Decision != string(domain.DecisionDefer) || before.Summary.ReasonCode != "observe_human_answer" ||
		after.Summary.ReasonCode != domain.RetiredIntentPolicy || !notComparable(after) {
		t.Fatalf("historical=%+v replay=%+v changed=%t err=%v", before.Summary, after.Summary, changed, err)
	}
	model, err := replay.ReplayModel(t.Context(), 1)
	if err != nil || h.classifier.calls != 0 || !notComparable(model) || model.Summary.ReasonCode != domain.RetiredIntentPolicy {
		t.Fatalf("model=%+v calls=%d err=%v", model.Summary, h.classifier.calls, err)
	}
	estimate, err := replay.EstimateModelReplay(t.Context(), 1)
	if err != nil || estimate.Status != "not_comparable" || estimate.ReasonCode != domain.RetiredIntentPolicy {
		t.Fatalf("estimate=%+v err=%v", estimate, err)
	}
}

type replayEvaluationStub struct {
	ReplayEvaluationRepository
	evaluations map[int64]contracts.ReplayEvaluation
}

func (r replayEvaluationStub) Get(_ context.Context, id int64) (contracts.ReplayEvaluation, error) {
	return r.evaluations[id], nil
}

func TestRetiredReplayComparisonKeepsTheSavedAction(t *testing.T) {
	repo := retiredSnapshotSource{}
	evaluations := replayEvaluationStub{evaluations: map[int64]contracts.ReplayEvaluation{
		1: {DecisionID: 1, Changed: true, After: contracts.Run{
			Summary: contracts.RunSummary{Decision: "reply", ReasonCode: "scene_directed"},
			Replay:  &contracts.ReplayInfo{Status: "not_comparable", ReasonCode: domain.RetiredIntentPolicy},
		}},
		2: {DecisionID: 1, After: contracts.Run{Summary: contracts.RunSummary{Decision: "silent"}}},
	}}
	replay := NewReplayService(nil, repo, nil, evaluations)
	for _, against := range []int64{0, 2} {
		comparison, err := replay.CompareEvaluation(t.Context(), 1, against)
		if err != nil || comparison.Changed || len(comparison.Differences) != 0 ||
			comparison.Replay.Summary.Decision != "reply" || !notComparable(comparison.Replay) {
			t.Fatalf("comparison against %d = %+v err=%v", against, comparison, err)
		}
	}
}
