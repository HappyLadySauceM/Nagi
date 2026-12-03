package application

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

type focusReaderFunc func(context.Context, domain.Task) (*domain.FocusTurn, error)

func (f focusReaderFunc) ConfirmedFocus(ctx context.Context, task domain.Task) (*domain.FocusTurn, error) {
	return f(ctx, task)
}

type focusPolicy struct{ scope.Policy }

func (f focusPolicy) Resolve(context.Context, int64, scope.ScopeType, int64) (scope.Policy, error) {
	return f.Policy, nil
}

type focusReplyCapture struct{ turns [][]domain.Message }

func (f *focusReplyCapture) ExecuteReply(_ context.Context, _ domain.Task, m []domain.Message) error {
	f.turns = append(f.turns, m)
	return nil
}

func TestConfirmedFocusThroughProcessAndFrozenReplay(t *testing.T) {
	at := time.Now().Add(-time.Second)
	prompt := &domain.FocusTurn{Text: "你问的是桥梁还是隧道？", SentAt: at.Add(-3 * time.Minute), MessageID: 73}
	for _, tc := range []struct {
		name                                           string
		history, store, readError, wantRead, wantReply bool
	}{
		{"confirmed", true, true, false, true, true}, {"history denied", false, true, false, false, false}, {"storage denied", true, false, false, false, false}, {"reader unavailable", true, true, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newEngineHarness(t)
			h.decider.scopes = focusPolicy{scope.Policy{Enabled: true, StoreMessages: tc.store, AllowHistoryRead: tc.history, ReplyMode: scope.ModeIntentBased}}
			task := groupTask(91)
			task.Message.Text = "隧道里面的"
			task.Segments = []ob.Segment{ob.Text(task.Message.Text)}
			task.Message.CreatedAt = at
			reads := 0
			h.decider.focus = focusReaderFunc(func(_ context.Context, got domain.Task) (*domain.FocusTurn, error) {
				reads++
				if got.JobID != task.JobID || got.ConversationID != task.ConversationID || got.Message.SenderID != task.Message.SenderID {
					t.Fatal("lost inbound ownership")
				}
				if tc.readError {
					return nil, errors.New("receipt lookup unavailable")
				}
				return prompt, nil
			})
			capture := &focusReplyCapture{}
			h.decider.executor = capture
			h.classifier.answer = []domain.Classification{sceneAnswer("E01")}
			if err := h.decider.ProcessTask(context.Background(), task); err != nil {
				t.Fatal(err)
			}
			if (reads == 1) != tc.wantRead || (len(capture.turns) == 1) != tc.wantReply {
				t.Fatalf("reads=%d reply count=%d", reads, len(capture.turns))
			}
			decision := h.recorder.decisions[0]
			if tc.wantReply {
				if decision.ReasonCode != "focus_choice_answer" || len(capture.turns[0]) != 1 || capture.turns[0][0].Text != prompt.Text || !capture.turns[0][0].IsBot {
					t.Fatalf("reason=%s generated history=%v", decision.ReasonCode, capture.turns)
				}
				replay := ReplayService{decider: h.decider}
				in, reason := replay.frozenInput(context.Background(), *decision.Snapshot)
				if reason != "" || replay.frozenDecision(in, decision.Snapshot.Classification).ReasonCode != decision.ReasonCode || reads != 1 {
					t.Fatal("focus replay lost frozen evidence")
				}
			} else if decision.Snapshot.Input.Focus != nil {
				t.Fatal("unavailable focus retained")
			}
		})
	}
}
