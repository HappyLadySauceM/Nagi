package domain

import (
	"testing"
	"time"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func focusInput(age time.Duration) Input {
	p := testPolicy()
	p.AllowHistoryRead = true
	p.StoreMessages = true
	in := testInput("group", p)
	in.Task.Message.CreatedAt = in.Now
	in.Task.BotID = 100
	in.Focus = &FocusTurn{Text: "已确认的上轮回复", SentAt: in.Now.Add(-age), MessageID: 21}
	return in
}

func TestFocusContinuation(t *testing.T) {
	for _, tc := range []struct {
		relation FocusRelation
		age      time.Duration
		want     string
	}{
		{FocusRelationInvitedQuestion, 300 * time.Second, ReasonFocusQuestion}, {FocusRelationChoiceAnswer, time.Minute, ReasonFocusChoice}, {FocusRelationMaterial, time.Minute, ReasonFocusMaterial}, {FocusRelationConfirmation, time.Minute, ReasonFocusConfirmation}, {FocusRelationFollowup, 90 * time.Second, ReasonFocusFollowup}, {FocusRelationFollowup, 91 * time.Second, ""}, {FocusRelationInvitedQuestion, 301 * time.Second, ""}, {FocusRelationNone, time.Second, ""}, {"", time.Second, ""}, {"invalid", time.Second, ""},
	} {
		t.Run(string(tc.relation)+tc.age.String(), func(t *testing.T) {
			in := focusInput(tc.age)
			cls := classified("B02", func(c *Classification) { c.Target = TargetSelfAgent; c.FocusRelation = tc.relation })
			hard := EvaluateHardRules(in, cls, MetadataSignals{})
			if got := FocusContinuation(in, cls); got != tc.want {
				t.Fatalf("evidence %q want %q", got, tc.want)
			}
			if tc.want != "" && (hard.Action != DecisionReply || hard.ReasonCode != tc.want || hard.RuleID != "R09") || tc.want == "" && hard.Action != DecisionSilent {
				t.Fatalf("rule %+v", hard)
			}
		})
	}
}

func TestFocusHardRulePriority(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Input, *Classification, *MetadataSignals)
		want   string
	}{
		{"structured foreign mention", func(in *Input, _ *Classification, _ *MetadataSignals) { in.Task.Segments = []ob.Segment{ob.At(200)} }, ReasonFocusOther},
		{"mixed mention", func(in *Input, _ *Classification, m *MetadataSignals) {
			in.Task.Segments = []ob.Segment{ob.At(100), ob.At(200)}
			m.Explicit = true
		}, ReasonFocusOther},
		{"foreign quote without focus", func(in *Input, _ *Classification, _ *MetadataSignals) {
			in.Focus = nil
			in.Recent = []Message{{MessageID: 222}}
			in.Task.Segments = []ob.Segment{{Type: ob.SegReply, Data: map[string]string{"id": "222"}}}
		}, ReasonFocusOther},
		{"semantic closure", func(_ *Input, c *Classification, _ *MetadataSignals) { c.FocusRelation = FocusRelationClosure }, ReasonFocusClosed},
		{"semantic other", func(_ *Input, c *Classification, _ *MetadataSignals) { c.FocusRelation = FocusRelationOther }, ReasonFocusOther},
		{"contradictory recipient", func(_ *Input, c *Classification, _ *MetadataSignals) { c.Target = TargetHuman }, ReasonTargetOther},
		{"silence", func(_ *Input, _ *Classification, m *MetadataSignals) { m.Silenced = true }, ReasonSilenced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := focusInput(time.Second)
			cls := classified("B02", func(c *Classification) { c.Target = TargetSelfAgent; c.FocusRelation = FocusRelationInvitedQuestion })
			meta := MetadataSignals{}
			tc.change(&in, &cls, &meta)
			hard := EvaluateHardRules(in, cls, meta)
			if hard.Action != DecisionSilent || hard.ReasonCode != tc.want {
				t.Fatal(hard)
			}
		})
	}
}

func TestActiveFocus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Input)
	}{
		{"disabled", func(in *Input) { in.Policy.Enabled = false }}, {"not stored", func(in *Input) { in.Policy.StoreMessages = false }}, {"history denied", func(in *Input) { in.Policy.AllowHistoryRead = false }}, {"observe only", func(in *Input) { in.Policy.ReplyMode = scope.ModeObserveOnly }}, {"mention only", func(in *Input) { in.Policy.ReplyMode = scope.ModeMentionOnly }}, {"private", func(in *Input) { in.Task.Kind = "private" }}, {"outbound after inbound", func(in *Input) { in.Task.Message.CreatedAt = in.Focus.SentAt.Add(-time.Second) }}, {"inbound in future", func(in *Input) { in.Task.Message.CreatedAt = in.Now.Add(time.Second) }}, {"expired during wait", func(in *Input) { in.Now = in.Now.Add(5 * time.Minute) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := focusInput(time.Second)
			tc.change(&in)
			if in.ActiveFocus() {
				t.Fatal("ineligible turn disclosed")
			}
		})
	}
}

func TestFocusRelationContract(t *testing.T) {
	q := FocusRelationQuestion()
	if q.Type != "choice" || len(q.Criteria) != 8 {
		t.Fatal(q)
	}
	for k := range q.Criteria {
		if !FocusRelation(k).Valid() {
			t.Fatalf("invalid criterion %q", k)
		}
	}
	if FocusRelation("").Valid() || FocusRelation("invalid").Valid() {
		t.Fatal("invalid relation accepted")
	}
	in := focusInput(time.Minute)
	if got := FocusContinuation(in, Classification{FocusRelation: FocusRelationInvitedQuestion, Target: TargetSelfAgent}); got != "" {
		t.Fatalf("unavailable promoted: %s", got)
	}
}

func TestGroupTargetFocusRelation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		target   SceneTarget
		relation FocusRelation
		segs     []ob.Segment
		want     Decision
		reason   string
	}{
		{"observed B02 group", TargetGroup, FocusRelationInvitedQuestion, nil, DecisionReply, ReasonFocusQuestion},
		{"choice", TargetGroup, FocusRelationChoiceAnswer, nil, DecisionReply, ReasonFocusChoice},
		{"confirmation", TargetGroup, FocusRelationConfirmation, nil, DecisionReply, ReasonFocusConfirmation},
		{"material", TargetGroup, FocusRelationMaterial, nil, DecisionReply, ReasonFocusMaterial},
		{"general followup", TargetGroup, FocusRelationFollowup, nil, DecisionSilent, ReasonNoResponseNeeded},
		{"unrelated", TargetGroup, FocusRelationNone, nil, DecisionSilent, ReasonNoResponseNeeded},
		{"addresses crowd", TargetGroup, FocusRelationOther, nil, DecisionSilent, ReasonFocusOther},
		{"mentions everyone", TargetGroup, FocusRelationInvitedQuestion, []ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": "all"}}}, DecisionSilent, ReasonFocusOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := focusInput(time.Minute)
			in.Task.Segments = tc.segs
			cls := classified("B02", func(c *Classification) { c.Target = tc.target; c.FocusRelation = tc.relation })
			hard := EvaluateHardRules(in, cls, MetadataSignals{})
			if hard.Action != tc.want || hard.ReasonCode != tc.reason || hard.RuleID != "R09" {
				t.Fatal(hard)
			}
		})
	}
}

func TestControlRequiresVerifiedAccountTarget(t *testing.T) {
	for _, tc := range []struct {
		name     string
		segments []ob.Segment
		recent   []Message
		want     bool
	}{
		{"untrusted text", []ob.Segment{ob.Text("@Bot stop")}, nil, false},
		{"own negative receipt", []ob.Segment{ob.Reply(-91)}, []Message{{SenderID: 100, MessageID: -91, IsBot: true}}, true},
		{"other bot", []ob.Segment{ob.Reply(-91)}, []Message{{SenderID: 200, MessageID: -91, IsBot: true}}, false},
		{"mixed reference", []ob.Segment{ob.At(100), ob.Reply(-91)}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := focusInput(time.Second)
			in.Task.Segments = tc.segments
			in.Task.TargetID, in.Task.Message.SenderID = 700, 9
			in.Recent = tc.recent
			if got := controlAddressed(in); got != tc.want {
				t.Fatalf("addressed=%v want=%v", got, tc.want)
			}
		})
	}
}
