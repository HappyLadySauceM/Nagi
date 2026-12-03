package application

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

type replayTurn struct {
	Sender, To int64
	Text       string
	Age        int
	Sent       *bool
}
type conversationCase struct {
	ID, Category, Source string
	History              []replayTurn
	Current              replayTurn
	Classifier           struct {
		Scene    string
		Target   domain.SceneTarget
		Relation domain.FocusRelation `json:"focus_relation"`
	}
	Want         domain.Decision
	Unavailable  bool
	Image        bool
	Mention      int64
	WhileWaiting string `json:"while_waiting"`
	Resolved     float64
}
type replayPolicy struct{ fakeAuthorizer }

func (r replayPolicy) Resolve(ctx context.Context, botID int64, scopeType scopedomain.ScopeType, scopeID int64) (scopedomain.Policy, error) {
	policy, err := r.fakeAuthorizer.Resolve(ctx, botID, scopeType, scopeID)
	policy.StoreMessages, policy.AllowHistoryRead = true, true
	return policy, err
}

type replayReceipts struct {
	turns []replayTurn
	now   time.Time
}

func (r replayReceipts) ConfirmedFocus(_ context.Context, task domain.Task) (*domain.FocusTurn, error) {
	for i := len(r.turns) - 1; i >= 0; i-- {
		turn := r.turns[i]
		if turn.Sender == task.BotID && turn.To == task.Message.SenderID && turn.Sent != nil && *turn.Sent {
			return &domain.FocusTurn{Text: turn.Text, SentAt: r.now.Add(-time.Duration(turn.Age) * time.Second), MessageID: int64(i + 1)}, nil
		}
	}
	return nil, nil
}

type replayMessages []domain.Message

func (r replayMessages) RecentIntentMessages(context.Context, string, int) ([]domain.Message, error) {
	return r, nil
}
func (r replayMessages) RecentGroupIntentMessages(context.Context, domain.Task, time.Duration, int) ([]domain.Message, error) {
	return r, nil
}

func runConversationCase(t *testing.T, c conversationCase) domain.FinalDecision {
	t.Helper()
	h := newEngineHarness(t)
	now := time.Now().UTC()
	h.decider.scopes = replayPolicy{}
	h.decider.focus = replayReceipts{turns: c.History, now: now}
	history := replayMessages{}
	for i, v := range c.History {
		if v.Sent != nil && !*v.Sent {
			continue
		}
		history = append(history, domain.Message{RowID: int64(i + 1), MessageID: int64(i + 1), SenderID: v.Sender, IsBot: v.Sender == 100, Text: v.Text, CreatedAt: now.Add(-time.Duration(v.Age) * time.Second)})
	}
	h.decider.history = history
	task := groupTask(100)
	task.Message.CreatedAt = now
	task.Message.SenderID = c.Current.Sender
	task.Message.Text = c.Current.Text
	if c.Mention != 0 {
		task.Segments = atSegment(c.Mention)
	}
	if c.Image {
		task.Segments = append(task.Segments, ob.Segment{Type: ob.SegImage})
	}
	if c.Current.Text != "" {
		task.Segments = append(task.Segments, ob.Segment{Type: ob.SegText, Data: map[string]string{"text": c.Current.Text}})
	}
	classification := sceneAnswer(c.Classifier.Scene, func(s *domain.Classification) {
		s.Target = c.Classifier.Target
		s.FocusRelation = c.Classifier.Relation
	})
	h.classifier.answer = []domain.Classification{classification}
	if c.Unavailable {
		h.classifier.answer = nil
	}
	if c.WhileWaiting != "" {
		if err := h.decider.ProcessTask(context.Background(), task); !isWait(err) {
			t.Fatalf("initial decision should wait: %v", err)
		}
		h.decider.history = append(history, domain.Message{RowID: 101, SenderID: 10, MessageID: 1101, Text: c.WhileWaiting, CreatedAt: now.Add(time.Second)})
		classification.AlreadyResolved = c.Resolved
		h.classifier.answer = append(h.classifier.answer, classification)
	}
	if err := h.decider.ProcessTask(context.Background(), task); err != nil && !isWait(err) {
		t.Fatal(err)
	}
	if len(h.recorder.decisions) == 0 {
		t.Fatal("missing decision")
	}
	return h.recorder.decisions[len(h.recorder.decisions)-1]
}

func TestConversationReplay(t *testing.T) {
	f, err := os.Open("testdata/conversation-replay/cases.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	seen := map[string]bool{}
	categories := map[string]bool{}
	totals := map[string]int{}
	hits := map[string]int{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		var c conversationCase
		if err := json.Unmarshal(scanner.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		if seen[c.ID] || c.ID == "" || c.Category == "" || c.Current.Sender <= 0 || (c.Source != "synthetic" && c.Source != "reported_excerpt") || (c.Want != domain.DecisionReply && c.Want != domain.DecisionSilent) {
			t.Fatalf("invalid case %+v", c)
		}
		if _, ok := domain.SceneByID(c.Classifier.Scene); !ok {
			t.Fatalf("invalid scene in %s", c.ID)
		}
		seen[c.ID] = true
		categories[c.Category] = true
		t.Run(c.ID, func(t *testing.T) {
			actual := runConversationCase(t, c)
			totals[c.Source]++
			if c.Want == actual.Decision {
				hits[c.Source]++
			}
			t.Logf("source=%s want=%s got=%s reason=%s", c.Source, c.Want, actual.Decision, actual.ReasonCode)
			if c.Want != actual.Decision {
				t.Errorf("want %s, got %s", c.Want, actual.Decision)
			}
		})
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(categories) != 12 || totals["reported_excerpt"] != 2 {
		t.Fatalf("coverage categories=%d reported=%d", len(categories), totals["reported_excerpt"])
	}
	for _, k := range []string{"reported_excerpt", "synthetic"} {
		t.Logf("fixture agreement %s %d/%d", k, hits[k], totals[k])
	}
}
