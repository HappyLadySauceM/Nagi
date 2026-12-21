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

// V1 固定设计 §9.3 中的失败路径。修复时把对应的当前值换成目标断言。
func TestParticipationBaselineV1Address(t *testing.T) {
	long := strings.Repeat("背景。", 100)
	for _, tc := range []struct {
		id, text, action string
		current, target  domain.Decision
	}{
		{"A01", long + "nagi，你怎么看？", "new_to_bot", domain.DecisionSilent, domain.DecisionReply},
		{"A02", "nagi，帮我看一下。" + long + "不用回答了，我改问王小明怎么配置？", "to_other", domain.DecisionReply, domain.DecisionSilent},
		{"A04", "nagi 昨天说了什么？", "", domain.DecisionReply, domain.DecisionSilent},
	} {
		t.Run(tc.id, func(t *testing.T) {
			now := time.Unix(1700000000, 0)
			in := domain.Input{GroupParticipation: true, ConversationTokens: 28000, Now: now,
				CallIdentity: &domain.CallIdentity{BotID: 22, CallName: "nagi"},
				Task: domain.Task{BotID: 22, TargetID: 91, Kind: "group", ConversationID: "group",
					Message:  domain.Message{RowID: 4, MessageID: 104, SenderID: 44, CreatedAt: now, Text: tc.text},
					Segments: []ob.Segment{ob.Text(tc.text)}},
				Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased},
			}
			w, err := BuildRelationShadowInput(in, nil)
			if err != nil {
				t.Fatal(err)
			}
			cls := domain.Unavailable("participation_timeout", 1, 0)
			if tc.action != "" {
				raw := v4Answer(w.TriggerID, tc.action, nil)
				cls, _, err = RunDialogueParticipation(w, func() ([]byte, error) { return raw, nil }, func(ParticipationReview) ([]byte, error) { return raw, nil })
				if err != nil {
					t.Fatal(err)
				}
			}
			rule := domain.EvaluateParticipationRules(in, cls, ParticipationMetadata(in))
			if rule.Action != tc.current {
				t.Fatalf("got %s, baseline %s, target %s", rule.Action, tc.current, tc.target)
			}
		})
	}
}

func TestParticipationBaselineV1Task(t *testing.T) {
	for _, tc := range []struct{ id, text, action, status, current, target string }{
		{"T01", "停止这个任务", "ack", "not_needed", "keep", "cancel"},
		{"T02", "继续上个问题", "follow_up@t2", "timeout", "cancel", "keep"},
		{"T03", "我以前说过什么？", "new_to_bot", "applied", "cancel", "keep"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			w := participationTestWindow()
			w.Messages[3].QQ.Mentions = []string{"agent"}
			w.Messages[3].Text = tc.text
			f := map[string]any{
				"task_effect_evidence": "m4",
				"previous_task_effect": domain.PreviousTaskEffect{Effect: "cancel", CandidateID: "t2"},
				"mention_roles":        map[string]string{"agent": "addressee"},
				"memory_category":      "general", "memory_subjects": []string{}}
			if tc.id == "T01" {
				f["control"] = "stop_task"
			}
			first := v4Answer("m4", tc.action, f)
			if tc.id == "T03" {
				first = v4Answer("m4", tc.action, map[string]any{"memory_action": "recall", "mention_roles": f["mention_roles"], "memory_category": "general", "memory_subjects": []string{}})
			}
			cls, a, err := RunDialogueParticipation(w, func() ([]byte, error) { return first, nil }, func(ParticipationReview) ([]byte, error) {
				if tc.id == "T03" {
					return v4Answer("m4", tc.action, f), nil
				}
				return nil, context.DeadlineExceeded
			})
			if err != nil {
				t.Fatal(err)
			}
			p := cls.GroupParticipation
			if p == nil || a.ReviewStatus != tc.status || p.PreviousTaskEffect.Effect != tc.current || (p.Closure != nil) != (tc.current == "cancel") {
				t.Fatalf("review=%s participation=%+v baseline=%s target=%s", a.ReviewStatus, p, tc.current, tc.target)
			}
		})
	}
}
