package application

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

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

// TestFrozenSearchInvitationDecision checks the historical invitation rule with an offline snapshot.
// TestFrozenSearchInvitationDecision 使用离线快照验证历史邀请规则。
func TestFrozenSearchInvitationDecision(t *testing.T) {
	const prompt = "可以查公开资料。你想查哪个主题？"
	arrived := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	task := groupTask(41)
	task.Message.CreatedAt, task.Message.Text = arrived, "景德镇的陶瓷博物馆周一开放吗？"
	task.Segments = []ob.Segment{ob.Text(task.Message.Text)}
	snap := domain.DecisionSnapshot{Version: domain.SnapshotVersion, Input: domain.SnapshotInput{Task: task, Now: arrived.Add(406793879 * time.Nanosecond), Engine: domain.EngineConfig{AllowProactive: true}, Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}, IntentAsked: true, Focus: &domain.FocusTurn{MessageID: -101, Text: prompt, SentAt: arrived.Add(-1370619 * time.Microsecond)}}}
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
			got := evaluateHistoricalScene(in, cls)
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

func TestReplyDispatchUsesCommittedParticipation(t *testing.T) {
	for _, selected := range []bool{true, false} {
		capture := &focusReplyCapture{}
		policy := scope.Policy{Enabled: true, StoreMessages: true, ReplyMode: scope.ModeIntentBased}
		d := &Decider{executor: capture, scopes: focusPolicy{policy}}
		task := groupTask(7)
		decision := domain.FinalDecision{Decision: domain.DecisionReply, Snapshot: &domain.DecisionSnapshot{
			Input: domain.SnapshotInput{GroupParticipation: selected, Policy: policy},
		}}
		if err := d.executeDecidedReply(t.Context(), task, decision, RuntimeConfig{AIEnabled: true}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if len(capture.tasks) != 1 || capture.tasks[0].ReplyParticipation != selected || capture.tasks[0].ReplyMode != policy.ReplyMode {
			t.Fatalf("committed participation=%v dispatched %+v", selected, capture.tasks)
		}
	}
}

func TestGroupTaskContextDoesNotLoadConversation(t *testing.T) {
	task := groupTask(104)
	task.Segments = []ob.Segment{ob.Text("看看这个呢"), {Type: ob.SegImage}}
	policy := scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}
	in := domain.Input{Task: task, Policy: policy}
	classification := participationAnswer(domain.GroupRelationDirected, "")
	p := classification.GroupParticipation
	p.Action, p.CandidateBound, p.InformationNeeds = "follow_up@t1", true, []string{"task_context"}
	for id := int64(1); id <= 103; id++ {
		m := domain.Message{RowID: id, MessageID: 1000 + id, SenderID: task.Message.SenderID, Text: "背景"}
		if id == 103 {
			m.SenderID, m.IsBot = task.BotID, true
		}
		in.Recent = append(in.Recent, m)
		p.EvidenceMessageIDs = append(p.EvidenceMessageIDs, m.MessageID)
		if id >= 102 {
			p.TaskMaterials = append(p.TaskMaterials, domain.ReplyMaterial{RowID: id, MessageID: m.MessageID, SenderID: m.SenderID, Role: "task_context"})
		}
	}
	capture := &focusReplyCapture{}
	d := &Decider{executor: capture, scopes: focusPolicy{policy}, recorder: &recordingRecorder{}, topicHistory: func(context.Context, domain.Task, []int64) ([]domain.Message, error) {
		t.Fatal("group reply loaded full history")
		return nil, nil
	}}
	decision := domain.FinalDecision{Decision: domain.DecisionReply, Snapshot: &domain.DecisionSnapshot{Input: domain.SnapshotInput{GroupParticipation: true, Policy: policy}, Classification: classification}}
	dispatch := func() []domain.Message {
		t.Helper()
		history := replyHistory(in, decision)
		if err := d.executeDecidedReply(t.Context(), task, decision, RuntimeConfig{AIEnabled: true}, nil, history); err != nil {
			t.Fatal(err)
		}
		return capture.turns[len(capture.turns)-1]
	}
	if got := dispatch(); len(got) != 2 || got[0].RowID != 102 || got[1].RowID != 103 || len(capture.tasks[0].ReplyPlan.HistoryMaterials) != 0 || !capture.tasks[0].ReplyPlan.MayRequestResources() {
		t.Fatalf("task context: %+v", got)
	}
	p.InformationNeeds = []string{"history"}
	in.Recent[100].Text = strings.Repeat("长", 1600)
	if got := dispatch(); len(got) != 8 || got[0].RowID != 95 || got[5].RowID != 100 || !got[5].TopicBackground || got[6].TopicBackground || len(capture.tasks[1].ReplyPlan.TopicEvidence) != 6 {
		t.Fatalf("history: %+v", got)
	}
	p.InformationNeeds = []string{"personal_memory"}
	if got := dispatch(); len(got) != 2 {
		t.Fatalf("memory: %+v", got)
	}
}
