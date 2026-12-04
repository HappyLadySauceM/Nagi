package domain

import (
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"slices"
	"testing"
	"time"
)

func TestCompoundScoreEvidence(t *testing.T) {
	in := withEngine(testInput("group", testPolicy()), testEngine())
	in.Policy.AllowHistoryRead = true
	in.Task.BotID = 100
	in.Recent = []Message{{MessageID: 93, SenderID: in.Task.BotID}}
	in.Task.Segments = []ob.Segment{{Type: ob.SegReply, Data: map[string]string{"id": "93"}}}
	in.Task.Message.Text = "为什么？"
	cls := classified("C03", nil)
	cls.AlreadyResolved = 0.6
	b, d, _ := ScoreDecision(in, cls, MetadataSignals{Explicit: true})
	if b.Addressing != 40 || b.Intent != 20 || b.Context != 15 || b.Value != 10 || b.Total != 85 || d != DecisionReply {
		t.Fatalf("compound = %+v/%s", b, d)
	}
	for _, why := range []string{"explicit_address", "quoted_bot_turn", "question_evidence", "partially_resolved"} {
		if !slices.Contains(b.Reasons, why) {
			t.Errorf("missing %s: %+v", why, b)
		}
	}
	in.Policy.AllowHistoryRead = false
	b, _, _ = ScoreDecision(in, cls, MetadataSignals{})
	if b.Context != 5 || b.Addressing != 20 {
		t.Fatalf("no authorized thread = %+v", b)
	}
	cls.Target = TargetHuman
	b, _, _ = ScoreDecision(in, cls, MetadataSignals{})
	if b.Intent != 15 || b.Context != 5 {
		t.Fatalf("human target gained evidence: %+v", b)
	}
}

func TestUncertainProactiveReplyWaits(t *testing.T) {
	in := withEngine(testInput("group", testPolicy()), testEngine())
	for _, conf := range []float64{0, 0.49, 0.5, 1} {
		cls := classified("C02", nil)
		cls.Confidence = conf
		_, d, r := ScoreDecision(in, cls, MetadataSignals{})
		if conf < 0.5 && (d != DecisionDefer || r != ReasonWaitLowConfidence) || conf >= 0.5 && d != DecisionReply {
			t.Errorf("confidence %.2f: %s %s", conf, d, r)
		}
		_, d, _ = ScoreDecision(in, cls, MetadataSignals{Explicit: true})
		if d != DecisionReply {
			t.Errorf("explicit %.2f: %s", conf, d)
		}
	}
}

func TestBusyOpenQuestionWaitKeepsBudget(t *testing.T) {
	in := withEngine(testInput("group", testPolicy()), testEngine())
	in.Now = time.Unix(100, 0)
	in.Task.Message.CreatedAt = in.Now
	in.Policy.AllowHistoryRead = true
	in.Recent = []Message{{SenderID: 7, CreatedAt: in.Now.Add(-3 * time.Second)}, {SenderID: 8, CreatedAt: in.Now.Add(-time.Second)}}
	cls := classified("C01", nil)
	wait := func(want time.Duration) {
		t.Helper()
		got, _ := WaitDelayFor(in, cls, WaitState{}, in.Now)
		if got != want {
			t.Fatalf("wait %s want %s", got, want)
		}
	}
	wait(15 * time.Second)
	in.Engine.Wait.MaxWaitMS = 12000
	wait(12 * time.Second)
	in.Policy.AllowHistoryRead = false
	wait(10 * time.Second)
	in.Policy.AllowHistoryRead = true
	in.Recent[0].SenderID = 8
	wait(10 * time.Second)
	in.Recent[0].SenderID = 7
	in.Recent[0].CreatedAt = in.Now.Add(-20 * time.Second)
	wait(10 * time.Second)
	cls.MessageState = MessageStateIncomplete
	wait(2500 * time.Millisecond)
}
