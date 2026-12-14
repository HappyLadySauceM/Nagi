package application

import (
	"context"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func TestNameReferenceDoesNotForceReply(t *testing.T) {
	for _, tc := range []struct {
		text  string
		reply bool
	}{{"Nagi，谢谢啦！", false}, {"Nagi 说过：请稍等", false}, {"Nagi 说停一下", false}, {"Nagi 的回答很详细", false}, {"Nagi，谢谢，再帮我看看？", true}, {"Nagi 在吗？", true}} {
		t.Run(tc.text, func(t *testing.T) {
			h := newEngineHarness(t)
			h.decider.callName = func(context.Context, int64) (string, string) { return "Nagi", "test" }
			task := groupTask(404)
			task.Message.Text, task.Message.CreatedAt = tc.text, time.Now()
			replyTo := "bot"
			if tc.text == "Nagi，谢谢啦！" {
				replyTo = "ack"
			}
			h.decider.semantic = nameCallAnswer(t, replyTo)
			if err := h.decider.ProcessTask(context.Background(), task); err != nil {
				t.Fatal(err)
			}
			d := h.recorder.decisions[len(h.recorder.decisions)-1]
			if (d.Decision == domain.DecisionReply) != tc.reply {
				t.Fatalf("%+v", d)
			}
		})
	}
}
