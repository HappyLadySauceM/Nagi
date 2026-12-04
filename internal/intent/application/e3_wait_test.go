package application

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

// TestE3ObservationWindow compares two wait timers over the same time-stamped answer.
// TestE3ObservationWindow 用同一条有时间戳的答复对照两种观察时长。
func TestE3ObservationWindow(t *testing.T) {
	for _, tc := range []struct {
		name           string
		delay          time.Duration
		state, reason  string
		calls, replies int
	}{
		{"eight_seconds", 8 * time.Second, domain.RequestStateDone, "wait_unanswered", 1, 1},
		{"fifteen_seconds", 15 * time.Second, domain.RequestStateCancelled, domain.RequestReasonResolved, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				start := time.Now()
				task := groupTask(10)
				task.Message.Text = "开放问题"
				task.Message.CreatedAt = start
				answer := groupTask(11).Message
				answer.SenderID = 42
				answer.Text = "群友已回答"
				answer.CreatedAt = start.Add(12 * time.Second)
				h := newEngineHarness(t)
				h.requests.threads[10], h.requests.threads[11] = "topic:1", "topic:1"
				h.requests.messages[task.ConversationID] = []domain.Message{answer}
				cfg := h.decider.runtimeFor(ctx)
				cfg.SemanticV3 = true
				cfg.Enabled = true
				cfg.AIEnabled = true
				cfg.Engine.Thresholds.Reply = 80
				cfg.Engine.Wait.OpenQuestionMS = int(tc.delay.Milliseconds())
				h.decider.dynamic = func() RuntimeConfig { return cfg }
				h.decider.scopes = &fakeAuthorizer{allowHistoryRead: true, allowReply: true}
				capture := &focusReplyCapture{}
				h.decider.executor = capture
				cls := sceneAnswer("C01", func(c *domain.Classification) { c.Target = domain.TargetGroup })
				cls.SemanticV3 = &domain.SemanticV3Result{Status: "complete", Prediction: domain.SemanticV3Prediction{SchemaVersion: domain.SemanticV3Schema, PrimaryScene: "C01", Target: domain.TargetGroup, Control: domain.ControlNone, FocusRelation: domain.FocusRelationNone, SpeechAct: "question", MessageState: domain.MessageStateComplete, ResponseNeed: "required", Resolution: "unresolved", IncrementalValue: "useful", Confidence: &cls.Confidence, EvidenceMessageIDs: []string{"m1"}}}
				resolved := sceneAnswer("C01", func(c *domain.Classification) { c.Target = domain.TargetGroup; c.AlreadyResolved = 1 })
				h.classifier.answer = []domain.Classification{cls, resolved}
				h.requests.quiet = cls
				var wait *conversation.WaitRescheduleError
				if err := h.decider.ProcessTask(ctx, task); !errors.As(err, &wait) || !wait.Until.Equal(start.Add(tc.delay)) {
					t.Fatalf("initial wait=%v err=%v", wait, err)
				}
				open := h.requests.created[0]
				if !open.Open() || open.ReasonCode != string(domain.WaitObserveHumanAnswer) || !open.WaitExpiresAt.Equal(wait.Until) || h.classifier.calls != 1 || len(capture.turns) != 0 {
					t.Fatalf("initial request=%+v calls=%d sends=%d", open, h.classifier.calls, len(capture.turns))
				}
				open.WaitStartedAt = start
				h.requests.open[open.ID] = open
				time.Sleep(time.Until(wait.Until))
				if err := h.decider.ProcessTask(ctx, task); err != nil {
					t.Fatal(err)
				}
				final := h.recorder.decisions[len(h.recorder.decisions)-1]
				if final.ReasonCode != tc.reason || h.classifier.calls != tc.calls || len(capture.turns) != tc.replies || h.requests.open[open.ID].State != tc.state {
					t.Fatalf("terminal=%s calls=%d replies=%d", final.ReasonCode, h.classifier.calls, len(capture.turns))
				}
				if tc.calls == 2 {
					delta := h.classifier.inputs[1].Request.Delta
					if len(delta) != 1 || delta[0].RowID != answer.RowID {
						t.Fatalf("reevaluation evidence=%+v", delta)
					}
				}
			})
		})
	}
}

func TestCurrentParticipationFinishesLegacyObservation(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		t.Run(map[bool]string{true: "retains deadline", false: "cancelled on revocation"}[allowed], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				h := newEngineHarness(t)
				cfg := h.decider.runtimeFor(ctx)
				cfg.GroupParticipation, cfg.Enabled, cfg.AIEnabled = true, true, true
				h.decider.dynamic = func() RuntimeConfig { return cfg }
				h.decider.scopes = &fakeAuthorizer{allowHistoryRead: true, allowReply: allowed}
				task := groupTask(10)
				deadline := time.Now().Add(4 * time.Second)
				h.requests.open["legacy"] = domain.RequestRecord{
					ID: "legacy", State: domain.RequestStateOpen, ReasonCode: string(domain.WaitObserveHumanAnswer),
					BotID: task.BotID, ConversationID: task.ConversationID, Kind: task.Kind, ScopeID: task.TargetID,
					OriginJobID: task.JobID, OriginSenderID: task.Message.SenderID, WaitExpiresAt: deadline,
				}
				err := h.decider.ProcessTask(ctx, task)
				reason := "wait_reply_not_granted"
				if allowed {
					var wait *conversation.WaitRescheduleError
					if !errors.As(err, &wait) || !wait.Until.Equal(deadline) || h.classifier.calls != 0 {
						t.Fatalf("legacy observation before deadline: wait=%v err=%v", wait, err)
					}
					time.Sleep(time.Until(deadline))
					err = h.decider.ProcessTask(ctx, task)
					reason = "wait_policy_changed"
				}
				if err != nil || len(h.recorder.decisions) != 1 || h.classifier.calls != 0 {
					t.Fatalf("terminal legacy observation: decisions=%d calls=%d err=%v", len(h.recorder.decisions), h.classifier.calls, err)
				}
				got := h.recorder.decisions[0]
				if got.Decision != domain.DecisionSilent || got.ReasonCode != reason || got.WaitFinish == nil || got.WaitFinish.State != domain.RequestStateCancelled {
					t.Fatalf("legacy observation decision=%+v", got)
				}
			})
		})
	}
}
