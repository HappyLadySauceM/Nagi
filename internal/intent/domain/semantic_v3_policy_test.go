package domain

import (
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	"testing"
	"time"
)

func TestGroupParticipationSameTextInDifferentContexts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		relation  string
		bound     bool
		reference int64
		want      Decision
		reason    string
	}{
		{"文明6 #23 同人接续已送达回答", GroupRelationContinuation, true, 0, DecisionReply, ReasonFocusFollowup},
		{"文明6 #23 上轮是群友回答", GroupRelationContinuation, false, 0, DecisionSilent, ReasonNoResponseNeeded},
		{"文明6 #23 明确引用其他群友", GroupRelationContinuation, true, 81, DecisionSilent, ReasonFocusOther},
		{"文明6 #23 明确转向其他群友", GroupRelationOther, true, 0, DecisionSilent, ReasonFocusOther},
		{"群内开放需求有补充价值", GroupRelationOpen, false, 0, DecisionReply, ReasonOpenGroupReply},
		{"明确对 Nagi 发问", GroupRelationDirected, false, 0, DecisionReply, ReasonSceneDirected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := withEngine(testInput("group", testPolicy()), testEngine())
			in.GroupParticipation, in.Policy.StoreMessages, in.Policy.AllowHistoryRead, in.Policy.AllowProactive = true, true, true, true
			in.Activity.Known = true
			in.Policy.ToolPermissions = map[string]bool{"qq.reply.current": true}
			in.Task.BotID = 100
			in.Task.Message = Message{SenderID: 9, Text: "你知道文明6嘛？"}
			if tc.reference != 0 {
				in.Task.Segments = []ob.Segment{ob.Reply(ob.MessageID(tc.reference))}
				in.Recent = []Message{{MessageID: tc.reference, SenderID: 11}}
			}
			cls := Classification{Available: true, PrimaryScene: "B02", Target: TargetHuman,
				GroupParticipation: &GroupParticipationResult{
					Status: "complete", Relation: tc.relation, CandidateBound: tc.bound, CandidateID: "i1",
					MessageState: MessageStateComplete, Resolution: "unresolved", IncrementalValue: "useful",
				},
			}
			got := EvaluateHardRules(in, cls, MetadataSignals{})
			if got.Action != tc.want || got.ReasonCode != tc.reason {
				t.Fatalf("got %s/%s, want %s/%s", got.Action, got.ReasonCode, tc.want, tc.reason)
			}
		})
	}
}

func TestGroupParticipationGates(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(*Input, *Classification, *MetadataSignals)
		want   Decision
		reason string
	}{
		{"其他人已充分解答", func(_ *Input, c *Classification, _ *MetadataSignals) { c.GroupParticipation.Resolution = "resolved" }, DecisionSilent, ReasonNoResponseNeeded},
		{"已经收尾", func(_ *Input, c *Classification, _ *MetadataSignals) {
			c.GroupParticipation.Relation = GroupRelationNoResponse
		}, DecisionSilent, ReasonNoResponseNeeded},
		{"分条暂未说完", func(_ *Input, c *Classification, _ *MetadataSignals) {
			c.GroupParticipation.MessageState = MessageStateIncomplete
			c.GroupParticipation.IncrementalValue = "none"
		}, DecisionSilent, ReasonNoResponseNeeded},
		{"没有有效补充", func(_ *Input, c *Classification, _ *MetadataSignals) { c.GroupParticipation.IncrementalValue = "none" }, DecisionSilent, ReasonNoResponseNeeded},
		{"禁止主动参与", func(in *Input, _ *Classification, _ *MetadataSignals) { in.Engine.AllowProactive = false }, DecisionSilent, ReasonProactiveDisabled},
		{"主动参与触发频控", func(in *Input, _ *Classification, _ *MetadataSignals) {
			in.Policy.MaxRepliesPerHour, in.Activity.RepliesLastHour = 1, 1
		}, DecisionSilent, ReasonRateLimited},
		{"只观察", func(in *Input, _ *Classification, _ *MetadataSignals) { in.Policy.ReplyMode = scope.ModeObserveOnly }, DecisionSilent, ReasonObserveOnly},
		{"仅回应明确召唤", func(in *Input, _ *Classification, _ *MetadataSignals) { in.Policy.ReplyMode = scope.ModeMentionOnly }, DecisionSilent, ReasonNotAddressed},
		{"明确召唤保守降级", func(in *Input, c *Classification, _ *MetadataSignals) {
			in.Task.Segments = []ob.Segment{ob.At(100)}
			c.Available = false
		}, DecisionReply, ReasonExplicitMention},
		{"不可用时开放发言沉默", func(_ *Input, c *Classification, _ *MetadataSignals) { c.Available = false }, DecisionSilent, ReasonClassifierDown},
		{"模型返回但归属未确定", func(_ *Input, c *Classification, _ *MetadataSignals) {
			c.Available, c.FailureCode = false, ReasonParticipationUncertain
		}, DecisionSilent, ReasonParticipationUncertain},
		{"重复事件", func(_ *Input, _ *Classification, m *MetadataSignals) { m.Duplicate = true }, DecisionSilent, ReasonInvalidEvent},
		{"个人静默", func(_ *Input, _ *Classification, m *MetadataSignals) { m.Silenced = true }, DecisionSilent, ReasonSilenced},
		{"历史未获授权", func(in *Input, c *Classification, _ *MetadataSignals) {
			in.Policy.AllowHistoryRead = false
			c.GroupParticipation.Relation = GroupRelationContinuation
			c.GroupParticipation.CandidateBound = true
			c.GroupParticipation.CandidateID = "i1"
		}, DecisionSilent, ReasonNoResponseNeeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := withEngine(testInput("group", testPolicy()), testEngine())
			in.GroupParticipation, in.Policy.StoreMessages, in.Policy.AllowHistoryRead, in.Policy.AllowProactive = true, true, true, true
			in.Activity.Known = true
			in.Task.BotID = 100
			cls := Classification{Available: true, GroupParticipation: &GroupParticipationResult{
				Status: "complete", Relation: GroupRelationOpen, MessageState: MessageStateComplete,
				Resolution: "unresolved", IncrementalValue: "useful",
			}}
			meta := MetadataSignals{}
			tc.edit(&in, &cls, &meta)
			got := EvaluateHardRules(in, cls, meta)
			if got.Action != tc.want || got.ReasonCode != tc.reason {
				t.Fatalf("got %s/%s, want %s/%s", got.Action, got.ReasonCode, tc.want, tc.reason)
			}
		})
	}
}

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
		{name: "bound fragment", edit: func(_ *Input, p *SemanticV3Prediction) { p.MessageState = MessageStateIncomplete }, action: DecisionReply, reason: ReasonFocusFollowup},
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
		}, action: DecisionReply, reason: ReasonOpenGroupReply},
		{name: "proactive disabled", edit: func(in *Input, p *SemanticV3Prediction) {
			in.Engine.AllowProactive = false
			p.PrimaryScene = "C02"
			p.FocusRelation = FocusRelationNone
		}, action: DecisionSilent, reason: ReasonProactiveDisabled},
		{name: "unresolved useful rate limited", edit: func(in *Input, p *SemanticV3Prediction) {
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

func TestAmbiguousPreferenceRequiresDirectQuestionForClarification(t *testing.T) {
	for _, tc := range []struct {
		name, kind, addressee, relation, participation string
		want                                           Decision
	}{
		{"open group question", "group", "group", GroupRelationOpen, ParticipationOptional, DecisionSilent},
		{"direct group question", "group", "bot", GroupRelationDirected, ParticipationRequired, DecisionReply},
		{"private question", "private", "unknown", GroupRelationDirected, ParticipationRequired, DecisionReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := withEngine(testInput(tc.kind, testPolicy()), testEngine())
			in.GroupParticipation, in.Policy.StoreMessages, in.Policy.AllowHistoryRead, in.Policy.AllowProactive = true, true, true, true
			in.Task.BotID, in.Task.TargetID = 100, 9
			in.Task.Message = Message{SenderID: 9, MessageID: 10, Text: "小青喜欢玩什么？"}
			classification := Classification{Available: true, GroupParticipation: &GroupParticipationResult{
				Status: "complete", DialogueVersion: DialogueVersion, SubjectResolution: SubjectAmbiguous,
				Addressee: tc.addressee, Relation: tc.relation, Participation: tc.participation,
				MessageState: MessageStateComplete, IncrementalValue: "useful", Resolution: "unresolved",
			}}
			rule := EvaluateHardRules(in, classification, MetadataSignals{PrivateQuestion: tc.kind == "private"})
			if rule.Action != tc.want {
				t.Fatalf("ambiguous subject got %s/%s, want %s", rule.Action, rule.ReasonCode, tc.want)
			}
			if rule.Action == DecisionReply && PlanReply(rule.Action, classification.GroupParticipation).ReplyStyle != ReplyStyleClarify {
				t.Fatal("ambiguous subject must ask for clarification")
			}
		})
	}
}

func TestUnavailableWithForeignMention(t *testing.T) {
	var in Input
	in.Policy.ReplyMode = scope.ModeIntentBased
	in.Task.BotID = 42
	mention := func(id string) ob.Segment { return ob.Segment{Type: ob.SegAt, Data: map[string]string{"qq": id}} }
	in.Task.Segments = []ob.Segment{mention("7")}
	cls := Classification{FailureCode: "timeout"}
	if groupParticipation(in, cls, MetadataSignals{}).Action != DecisionSilent {
		t.Fatal("foreign only")
	}
	if groupParticipation(in, cls, MetadataSignals{NameCalled: true}).ReasonCode != ReasonClassifierDown {
		t.Fatal("name fallback")
	}
	in.Task.Segments = append(in.Task.Segments, mention("42"))
	if groupParticipation(in, cls, MetadataSignals{}).Action != DecisionReply {
		t.Fatal("mixed mention")
	}
	if groupParticipation(in, cls, MetadataSignals{Silenced: true}).Action != DecisionSilent {
		t.Fatal("silenced")
	}
}
