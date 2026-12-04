package domain

import (
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"testing"
	"time"
)

func TestV3Participation(t *testing.T) {
	conf := 0.9
	for _, tc := range []struct {
		name             string
		edit             func(*Input, *SemanticV3Prediction)
		partial, unbound bool
		action           Decision
		reason           string
	}{
		{name: "bound group followup", action: DecisionReply, reason: ReasonFocusFollowup},
		{name: "unbound group followup", unbound: true, action: DecisionSilent, reason: ReasonNoResponseNeeded},
		{name: "wrong owner", edit: func(in *Input, _ *SemanticV3Prediction) { in.Focus.OwnerSenderID++ }, action: DecisionSilent, reason: ReasonNoResponseNeeded},
		{name: "unrelated topic", edit: func(_ *Input, p *SemanticV3Prediction) { p.TopicRelation = "unrelated" }, action: DecisionSilent, reason: ReasonNoResponseNeeded},
		{name: "statement after invitation", edit: func(_ *Input, p *SemanticV3Prediction) { p.SpeechAct = "statement" }, action: DecisionSilent, reason: ReasonNoResponseNeeded},
		{name: "bound fragment", edit: func(_ *Input, p *SemanticV3Prediction) { p.MessageState = MessageStateIncomplete }, action: DecisionDefer, reason: ReasonWaitMerge},
		{name: "standalone B01 request", edit: func(in *Input, p *SemanticV3Prediction) {
			in.Focus = nil
			p.FocusRelation = FocusRelationNone
			p.FocusCandidateID = ""
			p.Target = TargetSelfAgent
			p.SpeechAct = "request"
			p.EvidenceMessageIDs = []string{"m3"}
		}, action: DecisionReply, reason: ReasonSceneDirected},
		{name: "A04 to human", edit: func(_ *Input, p *SemanticV3Prediction) { p.PrimaryScene = "A04"; p.Target = TargetHuman }, action: DecisionSilent},
		{name: "thanks without demand", edit: func(_ *Input, p *SemanticV3Prediction) { p.ResponseNeed = "none" }, action: DecisionSilent, reason: ReasonNoResponseNeeded},
		{name: "thanks with new question", edit: func(_ *Input, p *SemanticV3Prediction) {
			p.FocusRelation = FocusRelationClosure
			p.Target = TargetSelfAgent
		}, action: DecisionReply, reason: ReasonSceneDirected},
		{name: "semantic summon", edit: func(_ *Input, p *SemanticV3Prediction) {
			p.FocusRelation = FocusRelationNone
			p.Target = TargetSelfAgent
			p.PrimaryScene = "A02"
		}, action: DecisionReply, reason: ReasonSceneDirected},
		{name: "partial structured request", partial: true, edit: func(in *Input, p *SemanticV3Prediction) {
			p.FocusRelation = ""
			p.ResponseNeed = ""
			in.Task.Segments = []ob.Segment{ob.At(100)}
		}, action: DecisionReply, reason: ReasonExplicitMention},
		{name: "partial group need", partial: true, edit: func(_ *Input, p *SemanticV3Prediction) { p.PrimaryScene = "C02"; p.FocusRelation = "" }, action: DecisionSilent, reason: ReasonNoResponseNeeded},
		{name: "control mute", edit: func(in *Input, p *SemanticV3Prediction) {
			in.Task.Segments = []ob.Segment{ob.At(100)}
			p.Control = ControlMuteRequest
		}, action: DecisionSilent, reason: ReasonMuteRequested},
		{name: "optional open need", edit: func(_ *Input, p *SemanticV3Prediction) {
			p.PrimaryScene = "C02"
			p.FocusRelation = FocusRelationNone
			p.ResponseNeed = "optional"
		}, action: DecisionReply, reason: ReasonScoreReply},
		{name: "proactive disabled", edit: func(in *Input, p *SemanticV3Prediction) {
			in.Engine.AllowProactive = false
			p.PrimaryScene = "C02"
			p.FocusRelation = FocusRelationNone
		}, action: DecisionSilent, reason: ReasonProactiveDisabled},
		{name: "unresolved useful rate limited", edit: func(in *Input, p *SemanticV3Prediction) {
			in.Engine.Thresholds = ThresholdsForMode(ModeActive)
			in.Policy.MaxRepliesPerHour = 1
			in.Activity.RepliesLastHour = 1
			p.PrimaryScene = "C02"
			p.FocusRelation = FocusRelationNone
		}, action: DecisionSilent, reason: ReasonRateLimited},
		{name: "resolved open need", edit: func(_ *Input, p *SemanticV3Prediction) {
			p.PrimaryScene = "C02"
			p.FocusRelation = FocusRelationNone
			p.Resolution = "resolved"
		}, action: DecisionSilent, reason: ReasonNoResponseNeeded},
		{name: "open need with unknown resolution", edit: func(_ *Input, p *SemanticV3Prediction) {
			p.PrimaryScene = "C02"
			p.FocusRelation = FocusRelationNone
			p.Resolution = "unknown"
		}, action: DecisionSilent, reason: ReasonNoResponseNeeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := withEngine(testInput("group", testPolicy()), testEngine())
			in.SemanticV3 = true
			in.Policy.StoreMessages = true
			in.Policy.AllowHistoryRead = true
			in.Task.BotID = 100
			in.Task.TargetID = 700
			in.Task.Message.SenderID = 9
			in.Task.Message.CreatedAt = in.Now
			in.Focus = &FocusTurn{MessageID: 70, OutboundID: "receipt", OwnerSenderID: 9, SentAt: in.Now.Add(-time.Second)}
			p := SemanticV3Prediction{PrimaryScene: "B01", Target: TargetGroup, SpeechAct: "question", FocusRelation: FocusRelationFollowup, FocusCandidateID: "f1", MessageState: MessageStateComplete, ResponseNeed: "required", TopicRelation: "same_topic", Resolution: "unresolved", IncrementalValue: "useful", Control: ControlNone, EvidenceMessageIDs: []string{"m2", "m3"}, Confidence: &conf}
			if tc.edit != nil {
				tc.edit(&in, &p)
			}
			c := classified(p.PrimaryScene, nil)
			c.Target = p.Target
			c.Control = p.Control
			c.SemanticV3 = &SemanticV3Result{Status: "complete", Prediction: p, TriggerEvidenceBound: true, FocusEvidenceBound: !tc.unbound}
			if tc.partial {
				c.SemanticV3.Status = "partial"
			}
			meta := MetadataSignals{Explicit: in.MentionsBot()}
			hard := EvaluateHardRules(in, c, meta)
			got, reason := hard.Action, hard.ReasonCode
			if reason == "" {
				b, act, why := ScoreDecision(in, c, meta)
				got, reason = act, why
				if b.PolicyVersion != "participation-v3.2" || b.Intent > 25 || b.Value > 20 {
					t.Fatalf("breakdown %+v", b)
				}
			}
			if got != tc.action || tc.reason != "" && tc.reason != reason || p.Target != c.SemanticV3.Prediction.Target {
				t.Fatalf("got %s/%s target=%s", got, reason, c.SemanticV3.Prediction.Target)
			}
		})
	}
}

func TestV3UnavailableDirectRequiresStructuredRecipient(t *testing.T) {
	in := testInput("group", testPolicy())
	in.SemanticV3 = true
	in.Task.BotID = 100
	in.Task.Message.Text = "@bot please help"
	in.CallIdentity = &CallIdentity{BotID: 100, CallName: "bot"}
	for _, tc := range []struct {
		name     string
		segments []ob.Segment
		want     Decision
	}{
		{"text", nil, DecisionSilent}, {"self", []ob.Segment{ob.At(100)}, DecisionReply}, {"other", []ob.Segment{ob.At(101)}, DecisionSilent}, {"mixed", []ob.Segment{ob.At(100), ob.At(101)}, DecisionSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in.Task.Segments = tc.segments
			got := EvaluateHardRules(in, Classification{}, MetadataSignals{NameCalled: true, Explicit: true})
			if got.Action != tc.want || got.ReasonCode == "" {
				t.Fatalf("%+v", got)
			}
		})
	}
}
