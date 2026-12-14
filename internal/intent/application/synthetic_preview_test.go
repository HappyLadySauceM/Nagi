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
		return []byte(`{"addressee":"other","relation":"new","response_need":"none","reply_path":"ordinary","control":"none","refs":["` + r.TriggerID + `"]}`), domain.SemanticUsage{}, nil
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
				return []byte(`{"addressee":"bot","relation":"new","response_need":"needed","reply_path":"` + tc.replyPath + `","control":"none","refs":["` + r.TriggerID + `"]}`), domain.SemanticUsage{}, nil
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
