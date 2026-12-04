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

type focusReplyCapture struct {
	turns [][]domain.Message
	tasks []domain.Task
}

func (f *focusReplyCapture) ExecuteReply(_ context.Context, task domain.Task, m []domain.Message) error {
	f.tasks = append(f.tasks, task)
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
				in, reason := frozenInput(*decision.Snapshot)
				if reason != "" || replay.frozenDecision(context.Background(), in, decision.Snapshot.Classification).ReasonCode != decision.ReasonCode || reads != 1 {
					t.Fatal("focus replay lost frozen evidence")
				}
			} else if decision.Snapshot.Input.Focus != nil {
				t.Fatal("unavailable focus retained")
			}
		})
	}
}

func TestFrozenSearchInvitationDecision(t *testing.T) {
	const prompt = "可以查公开资料。你想查哪个主题？"
	arrived := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	h := newEngineHarness(t)
	task := groupTask(41)
	task.Message.CreatedAt, task.Message.Text = arrived, "景德镇的陶瓷博物馆周一开放吗？"
	task.Segments = []ob.Segment{ob.Text(task.Message.Text)}
	snap := domain.DecisionSnapshot{Version: domain.SnapshotVersion, Input: domain.SnapshotInput{Task: task, Now: arrived.Add(406793879 * time.Nanosecond), Engine: h.decider.engine, Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}, IntentAsked: true, Focus: &domain.FocusTurn{MessageID: -101, Text: prompt, SentAt: arrived.Add(-1370619 * time.Microsecond)}}}
	replay := ReplayService{decider: h.decider}
	in, why := frozenInput(snap)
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
			got := replay.frozenDecision(context.Background(), in, cls)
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

func TestV3WaitDisclosureRechecksHistoryWithoutFocus(t *testing.T) {
	policy := scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}
	in := domain.Input{Task: groupTask(1), SemanticV3: true, Policy: policy, Request: &domain.RequestContext{Accumulated: []domain.Message{{Text: "authorized on initial read"}}}}
	policy.AllowHistoryRead = false
	b := IntentBackground{Scopes: focusPolicy{policy}}
	if reason := b.CheckScope(context.Background(), in); reason != "background_history_denied" {
		t.Fatalf("reason=%q", reason)
	}
}

func TestProcessTaskExplicitSemanticV3(t *testing.T) {
	for _, tc := range []struct {
		kind          string
		enabled, want bool
	}{{"group", false, false}, {"group", true, true}, {"private", true, false}} {
		h := newEngineHarness(t)
		task := groupTask(29)
		task.Kind = tc.kind
		task.Message.CreatedAt = time.Now()
		h.classifier.answer = []domain.Classification{sceneAnswer("E01")}
		ctx := context.Background()
		cfg := h.decider.runtimeFor(ctx)
		cfg.SemanticV3 = tc.enabled
		if err := h.decider.ProcessTask(WithRuntimeConfig(ctx, cfg), task); err != nil {
			t.Fatal(err)
		}
		if len(h.classifier.inputs) != 1 || h.classifier.inputs[0].SemanticV3 != tc.want {
			t.Errorf("kind=%s enabled=%t classifier inputs=%d", tc.kind, tc.enabled, len(h.classifier.inputs))
		}
	}
}

type focusListReader struct {
	focusReaderFunc
	turns []domain.FocusTurn
	reads int
}

func (r *focusListReader) ConfirmedFocusCandidates(context.Context, domain.Task) ([]domain.FocusTurn, error) {
	r.reads++
	return r.turns, nil
}

func TestProcessV3BindsSelectedReceiptBeforeRecording(t *testing.T) {
	h := newEngineHarness(t)
	task := groupTask(43)
	task.Message.CreatedAt = time.Now().Add(-time.Second)
	task.Message.Text = "选第二个"
	reader := &focusListReader{focusReaderFunc: func(context.Context, domain.Task) (*domain.FocusTurn, error) {
		t.Fatal("legacy reader used")
		return nil, nil
	}}
	for i, id := range []string{"first", "second"} {
		reader.turns = append(reader.turns, domain.FocusTurn{OwnerSenderID: task.Message.SenderID, OutboundID: id, Text: id, MessageID: int64(i + 11), SourceMessageID: int64(i + 1), SentAt: task.Message.CreatedAt.Add(-time.Minute)})
	}
	h.decider.focus = reader
	capture := &focusReplyCapture{}
	h.decider.executor = capture
	cls := sceneAnswer("B01")
	cls.SemanticV3 = &domain.SemanticV3Result{Status: "complete", FocusEvidenceBound: true, Prediction: domain.SemanticV3Prediction{FocusCandidateID: "f2", Target: domain.TargetSelfAgent, SpeechAct: "answer", FocusRelation: domain.FocusRelationChoiceAnswer, ResponseNeed: "required", TopicRelation: "same_topic", MessageState: "complete"}}
	h.classifier.answer = []domain.Classification{cls}
	ctx := context.Background()
	cfg := h.decider.runtimeFor(ctx)
	cfg.SemanticV3 = true
	if err := h.decider.ProcessTask(WithRuntimeConfig(ctx, cfg), task); err != nil {
		t.Fatal(err)
	}
	snap := h.recorder.decisions[0].Snapshot
	if reader.reads != 1 || h.classifier.calls != 1 || h.classifier.inputs[0].Focus != nil || snap.Input.Focus == nil || snap.Input.Focus.OutboundID != "second" || len(capture.turns) != 1 || len(capture.turns[0]) != 1 || capture.turns[0][0].Text != "second" {
		t.Fatalf("read=%d calls=%d focus=%+v history=%+v", reader.reads, h.classifier.calls, snap.Input.Focus, capture.turns)
	}
	in, reason := frozenInput(*snap)
	if reason != "" || !in.SemanticV3 || len(in.FocusCandidates) != 2 || in.Focus == nil || in.Focus.OutboundID != "second" {
		t.Fatal("snapshot lost selection")
	}
	cls.SemanticV3.Prediction.FocusCandidateID = "f1"
	in.BindV3Focus(cls)
	if in.Focus == nil || in.Focus.OutboundID != "first" {
		t.Fatal("replay kept prior selection")
	}
	in.Focus = nil
	in.Recent = nil
	in.GroupContext = nil
	policy := in.Policy
	policy.AllowHistoryRead = false
	if (IntentBackground{Scopes: focusPolicy{policy}}).CheckScope(ctx, in) != "background_history_denied" {
		t.Fatal("revoked candidate disclosure permitted")
	}
}

func TestReplyDispatchUsesFrozenSemanticVersion(t *testing.T) {
	for _, selected := range []bool{true, false} {
		capture := &focusReplyCapture{}
		d := &Decider{executor: capture}
		task := groupTask(7)
		decision := domain.FinalDecision{Decision: domain.DecisionReply, Snapshot: &domain.DecisionSnapshot{Input: domain.SnapshotInput{SemanticV3: selected}}}
		if err := d.executeDecidedReply(context.Background(), task, decision, RuntimeConfig{SemanticV3: !selected, AIEnabled: true}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if len(capture.tasks) != 1 || capture.tasks[0].ReplySemanticV3 != selected {
			t.Fatalf("snapshot V3=%v dispatched %+v", selected, capture.tasks)
		}
	}
}
