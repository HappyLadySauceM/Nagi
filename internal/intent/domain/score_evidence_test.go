package domain

import (
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"slices"
	"testing"
)

func TestCompoundScoreEvidence(t *testing.T) {
	in := withEngine(testInput("group", testPolicy()), testEngine())
	in.Policy.AllowHistoryRead = true
	in.Task.BotID = 100
	in.Recent = []Message{{MessageID: 93, SenderID: in.Task.BotID}}
	in.Task.Segments = []ob.Segment{{Type: ob.SegReply, Data: map[string]string{"id": "93"}}}
	in.Task.Message.Text = "为什么？"
	cls := classified("C03", func(c *Classification) { c.Target = TargetGroup })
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
