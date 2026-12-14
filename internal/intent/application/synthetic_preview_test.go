package application

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

type syntheticModelStub func(context.Context, contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error)

func (f syntheticModelStub) GroupParticipation(ctx context.Context, request contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
	return f(ctx, request)
}

func TestSyntheticRegressionUsesFictionalCasesWithoutLabels(t *testing.T) {
	requests, withMemory := 0, 0
	model := syntheticModelStub(func(ctx context.Context, r contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
		requests++
		state, err := r.ModelState()
		if err != nil {
			return nil, domain.SemanticUsage{}, err
		}
		if bytes.Contains(state, []byte("acceptableActions")) || bytes.Contains(state, []byte("general-93")) {
			t.Fatalf("unexpected evaluation metadata in model state %s", state)
		}
		if bytes.Contains(state, []byte("栗子南瓜汤")) {
			withMemory++
		}
		return v4Answer(r.TriggerID, "to_other", nil), domain.SemanticUsage{}, nil
	})
	preview := NewSyntheticPreview(model, nil, domain.CallIdentity{}, domain.EngineConfig{})
	result, err := preview.Regression(context.Background(), contracts.SyntheticRegressionRequest{Dataset: "dialogue-consistency"})
	if err != nil {
		t.Fatal(err)
	}
	if requests < 32 || requests > 64 || withMemory == 0 || len(result.Results) != 32 || result.Score == nil || result.Score.Total != 32 {
		t.Fatalf("unexpected regression result: requests=%d memory=%d rows=%d score=%+v", requests, withMemory, len(result.Results), result.Score)
	}
	if result.Results[0].FirstCall.InputTokens != nil || result.Results[0].FirstCall.OutputTokens != nil {
		t.Fatal("missing provider usage was reported as known")
	}
}

func TestSyntheticPreviewDisablesGenerationForSilentAndToolPaths(t *testing.T) {
	for _, tc := range []struct {
		name, mode, replyPath, want string
		mention                     bool
	}{
		{"silent", "mention_only", "ordinary", "silent", false},
		{"tool", "intent_based", "tool_or_media", "tool_limited", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := syntheticModelStub(func(_ context.Context, r contracts.GroupParticipationRequest) ([]byte, domain.SemanticUsage, error) {
				fields := map[string]any{}
				if tc.replyPath == string(domain.ReplyPathToolMedia) {
					fields["capability_needs"] = []string{"tool"}
				}
				return v4Answer(r.TriggerID, "new_to_bot", fields), domain.SemanticUsage{}, nil
			})
			preview := NewSyntheticPreview(model, func(context.Context, contracts.SyntheticReplyInput) (contracts.SyntheticGenerated, error) {
				t.Error("unexpected generation")
				return contracts.SyntheticGenerated{}, nil
			}, domain.CallIdentity{}, domain.EngineConfig{})
			msg := contracts.SyntheticMessage{ID: "synthetic-trigger", Sender: "speaker", Text: "帮我看看？", AtMS: 1}
			if tc.mention {
				msg.Mentions = []string{"bot"}
			}
			sample := contracts.SyntheticCase{ID: tc.name, State: contracts.SyntheticDialogueState{Messages: []contracts.SyntheticMessage{msg}, TriggerID: msg.ID, SelfSender: "bot", DecisionAtMS: 1, ReplyMode: tc.mode}}
			reply, err := preview.ReplyPreview(context.Background(), sample)
			if err != nil || reply.Status != tc.want || reply.Generation != nil || strings.TrimSpace(reply.Text) != "" || reply.ToolLimit != syntheticToolLimit {
				t.Fatalf("reply %+v, err %v", reply, err)
			}
		})
	}
}

func TestSyntheticParticipationProjectsPausedTaskAndSeparateInvitation(t *testing.T) {
	const minute = int64(60_000)
	var sample contracts.SyntheticCase
	sample.ID = "task-and-invitation"
	sample.State = contracts.SyntheticDialogueState{SelfSender: "bot", TriggerID: "trigger", DecisionAtMS: 22 * minute,
		Messages: []contracts.SyntheticMessage{
			{ID: "task", Sender: "a", AtMS: minute, Text: "帮我排查"},
			{ID: "request", Sender: "bot", AtMS: 2 * minute, Text: "把最近一段日志发过来"},
			{ID: "social", Sender: "a", AtMS: 19 * minute, Text: "我快要考试了"},
			{ID: "invite", Sender: "bot", AtMS: 20 * minute, Text: "考完告诉我考得怎么样"},
			{ID: "trigger", Sender: "a", AtMS: 22 * minute, Text: "这是刚才说的日志"},
		},
		Candidates: []contracts.SyntheticTurn{
			{ID: "pending-task", SourceID: "task", ReplyID: "request", InteractionKind: "material", ExpectedSlots: []string{"日志"}},
			{ID: "social-invite", SourceID: "social", ReplyID: "invite", InteractionKind: "invitation"},
		},
	}
	prepared, err := PrepareSyntheticParticipation(sample, domain.CallIdentity{}, domain.EngineConfig{})
	if err != nil {
		t.Fatal(err)
	}
	window, err := prepared.Window()
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Activity.RepliesLastHour != 2 || prepared.Activity.LastReplyAt.UnixMilli() != 20*minute {
		t.Fatalf("unstable fictional frequency input: %+v", prepared.Activity)
	}
	frozen, ok := RestoreParticipationWindow(FreezeParticipationWindow(window))
	if !ok || len(frozen.Interactions) != 2 || frozen.Interactions[0].Paused ||
		frozen.Interactions[0].Turns[0].Kind != "invitation" || !frozen.Interactions[1].Paused ||
		frozen.Interactions[1].TaskState != contracts.InteractionAwaitingInput ||
		frozen.Interactions[1].Turns[0].Kind != "material" {
		t.Fatalf("lost task or invitation state during replay: %+v (restored=%t)", frozen.Interactions, ok)
	}
}
