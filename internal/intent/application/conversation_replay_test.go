package application

import (
	"bufio"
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
	Want        domain.Decision
	Unavailable bool
	Image       bool
	Mention     int64
	Resolved    float64
}

func historicalSceneInput(task domain.Task, history []domain.Message, allowReply bool) domain.Input {
	return domain.Input{
		Task: task, Recent: history, Now: task.Message.CreatedAt,
		Engine: domain.EngineConfig{AllowProactive: true},
		Policy: scopedomain.Policy{
			Enabled: true, ReplyMode: scopedomain.ModeIntentBased, StoreMessages: true, AllowHistoryRead: true,
			ToolPermissions: map[string]bool{"qq.reply.current": allowReply},
		},
		CallIdentity: &domain.CallIdentity{BotID: task.BotID, CallName: "小助手", QQNickname: "群机器人"},
	}
}

func runConversationCase(c conversationCase) domain.FinalDecision {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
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
		task.Segments = append(task.Segments, ob.Text(c.Current.Text))
	}

	var focus *domain.FocusTurn
	var history []domain.Message
	for i, turn := range c.History {
		if turn.Sent != nil && !*turn.Sent {
			continue
		}
		id := int64(i + 1)
		sentAt := now.Add(-time.Duration(turn.Age) * time.Second)
		isBot := turn.Sender == task.BotID
		history = append(history, domain.Message{RowID: id, MessageID: id, SenderID: turn.Sender, IsBot: isBot, Text: turn.Text, CreatedAt: sentAt})
		if isBot && turn.To == task.Message.SenderID && turn.Sent != nil {
			focus = &domain.FocusTurn{Text: turn.Text, SentAt: sentAt, MessageID: id}
		}
	}
	in := historicalSceneInput(task, history, false)
	in.Focus = focus
	classification := sceneAnswer(c.Classifier.Scene, func(s *domain.Classification) {
		s.Target = c.Classifier.Target
		s.FocusRelation = c.Classifier.Relation
		s.AlreadyResolved = c.Resolved
	})
	if c.Unavailable {
		classification = domain.Classification{}
	}
	return evaluateHistoricalScene(in, classification)
}

// TestConversationReplay checks historical scene rules against offline conversation fixtures.
// TestConversationReplay 使用离线对话样例核对历史场景规则。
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
			actual := runConversationCase(c)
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

// evaluateHistoricalScene applies the domain rules and their scoring fall-through to offline fixtures.
// evaluateHistoricalScene 对离线样例应用领域规则，并在规则未给出结论时评分。
func evaluateHistoricalScene(in domain.Input, cls domain.Classification) domain.FinalDecision {
	meta := ParticipationMetadata(in)
	rule := domain.EvaluateHardRules(in, cls, meta)
	decision := domain.FinalDecision{Decision: rule.Action, ReasonCode: rule.ReasonCode, ControlTask: rule.TaskAction}
	if rule.ReasonCode == "" && cls.Available {
		_, decision.Decision, decision.ReasonCode = domain.ScoreDecision(in, cls, meta)
	}
	return decision
}
