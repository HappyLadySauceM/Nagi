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
			h.classifier.answer = []domain.Classification{sceneAnswer("E01", func(c *domain.Classification) {
				c.Target = domain.TargetSelfAgent
				c.FocusRelation = domain.FocusRelationChoiceAnswer
			})}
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

func TestFrozenSearchInvitationDecision(t *testing.T) {
	const prompt = "能呀，我有联网搜索功能，可以帮你查一些公开信息。你有想查的东西直接说就行～"
	arrived := time.Date(2026, 12, 3, 8, 34, 5, 523181000, time.UTC)
	h := newEngineHarness(t)
	task := groupTask(41)
	task.Message.CreatedAt, task.Message.Text = arrived, "你知道文明6嘛？"
	task.Segments = []ob.Segment{ob.Text(task.Message.Text)}
	snap := domain.DecisionSnapshot{Version: domain.SnapshotVersion, Input: domain.SnapshotInput{Task: task, Now: arrived.Add(406793879 * time.Nanosecond), Engine: h.decider.engine, Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}, IntentAsked: true, Focus: &domain.FocusTurn{MessageID: -101, Text: prompt, SentAt: arrived.Add(-1370619 * time.Microsecond)}}}
	replay := ReplayService{decider: h.decider}
	in, why := replay.frozenInput(context.Background(), snap)
	if why != "" {
		t.Fatal(why)
	}
	for _, tc := range []struct {
		name     string
		relation domain.FocusRelation
		target   domain.SceneTarget
		want     bool
	}{
		{"original classification", "", domain.TargetGroup, false},
		{"invitation accepted", domain.FocusRelationInvitedQuestion, domain.TargetSelfAgent, true},
		{"directed to human", domain.FocusRelationInvitedQuestion, domain.TargetHuman, false},
		{"relation absent", domain.FocusRelationNone, domain.TargetGroup, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cls := sceneAnswer("C01", func(c *domain.Classification) {
				c.Target = tc.target
				c.FocusRelation = tc.relation
				c.Confidence = .64
				c.AlreadyResolved = .27
			})
			got := replay.frozenDecision(in, cls)
			if (got.Decision == domain.DecisionReply) != tc.want || (got.ReasonCode == domain.ReasonFocusQuestion) != tc.want {
				t.Fatalf("got %s/%s", got.Decision, got.ReasonCode)
			}
		})
	}
}

func TestConfirmedFocusRequiresCurrentDisclosureGrant(t *testing.T) {
	task := groupTask(1)
	policy := scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}
	in := domain.Input{Policy: policy, Task: task, Focus: &domain.FocusTurn{Text: "prior reply"}}
	for _, tc := range []struct {
		name             string
		history, storage bool
		want             string
	}{{"granted", true, true, ""}, {"history revoked", false, true, "background_history_denied"}, {"storage revoked", true, false, "background_history_denied"}} {
		t.Run(tc.name, func(t *testing.T) {
			live := policy
			live.AllowHistoryRead, live.StoreMessages = tc.history, tc.storage
			b := IntentBackground{Scopes: focusPolicy{live}}
			if got := b.CheckScope(context.Background(), in); got != tc.want {
				t.Fatalf("reason %q, want %q", got, tc.want)
			}
		})
	}
}
