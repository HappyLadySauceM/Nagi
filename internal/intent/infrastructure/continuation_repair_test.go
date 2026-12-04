package infrastructure

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

const positiveRepair = `{"candidate":"f1","recipient":"self_agent","relation":"invited_question","source":"m1","reply":"m2","current":"m3","response_need":"required","resolution":"unresolved"}`

func repairFixture(t *testing.T) (domain.Input, domain.Classification) {
	t.Helper()
	now := time.Unix(1000, 0)
	const question = "换个话题，盐晶为什么会长成方块？"
	in := domain.Input{
		SemanticV3: true, Now: now,
		Task:   domain.Task{Kind: "group", BotID: 50, TargetID: 100, Message: domain.Message{MessageID: 13, SenderID: 1, Text: question, CreatedAt: now}},
		Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased, ToolPermissions: map[string]bool{"qq.reply.current": true}},
		GroupContext: &domain.GroupContext{Current: domain.GroupEvidence{MessageID: 13, SenderID: 1, Text: question}, Messages: []domain.GroupEvidence{
			{MessageID: 11, SenderID: 1, MillisecondsAgo: 4000, Text: "纸偶支架已经折好了。"},
			{MessageID: 12, SenderID: 50, Bot: true, MillisecondsAgo: 2000, Text: "真不错。要是还想聊别的，接着问我。"},
		}},
		FocusCandidates: []domain.FocusTurn{{OutboundID: "confirmed", OwnerSenderID: 1, SourceMessageID: 11, MessageID: 12, SentAt: now.Add(-2 * time.Second), InteractionKind: "general"}},
	}
	confidence := 0.9
	cls, err := classifyV3(context.Background(), in, nil, func(_ context.Context, _ domain.SemanticV3Input) (domain.SemanticV3Result, error) {
		return domain.SemanticV3Result{Status: "complete", SystemOneWire: &domain.SystemOneWire{QuestionHash: "fixture"}, TriggerEvidenceBound: true,
			Prediction: domain.SemanticV3Prediction{Target: domain.TargetHuman, PrimaryScene: "B02", MessageState: domain.MessageStateComplete, Control: domain.ControlNone,
				Confidence: &confidence, SpeechAct: "question", FocusCandidateID: "f1", FocusRelation: domain.FocusRelationNone, ResponseNeed: "required",
				TopicRelation: "new_topic_same_addressee", Resolution: "partial", IncrementalValue: "useful", EvidenceMessageIDs: []string{"m3"}}}, nil
	})
	if err != nil || !cls.Available {
		t.Fatalf("classify fixture: %+v, %v", cls, err)
	}
	return in, cls
}

func TestContinuationRepairGeneralCandidate(t *testing.T) {
	for _, resolution := range []string{"partial", "resolved"} {
		t.Run(resolution, func(t *testing.T) {
			in, cls := repairFixture(t)
			cls.SemanticV3.Prediction.Resolution = resolution
			if resolution == "resolved" {
				cls.AlreadyResolved = 1
			}
			if got := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{}); got.Action != domain.DecisionSilent || got.ReasonCode != domain.ReasonTargetOther {
				t.Fatalf("first decision = %+v", got)
			}
			repair := PrepareContinuationRepair(in, cls)
			if repair == nil {
				t.Fatal("same-owner general delivery should be eligible")
			}
			_, prompt := repair.Prompt()
			if !strings.Contains(prompt, "f1=m1→m2") || !strings.Contains(prompt, "接着问我") || !strings.Contains(prompt, in.Task.Message.Text) {
				t.Fatalf("missing compact evidence: %s", prompt)
			}
			if !repair.Apply(&cls, positiveRepair) || cls.AlreadyResolved != 0 || cls.SemanticV3.Prediction.Target != domain.TargetHuman || cls.SemanticV3.FocusEvidenceBound {
				t.Fatalf("repair or original evidence = %+v", cls)
			}
			in.BindV3Focus(cls)
			if got := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{}); got.Action != domain.DecisionReply || got.ReasonCode != domain.ReasonFocusQuestion {
				t.Fatalf("repaired decision = %+v", got)
			}
			if got := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{Silenced: true}); got.Action != domain.DecisionSilent {
				t.Fatalf("silenced decision = %+v", got)
			}
			if repair.Apply(&cls, positiveRepair) || PrepareContinuationRepair(in, cls) != nil {
				t.Fatal("second attempt should be ignored")
			}
		})
	}
}

func TestContinuationRepairFollowupAfterCapabilityAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, recipient, raw, reason string
		action                       domain.Decision
	}{
		{"same interlocutor", "你", strings.Replace(positiveRepair, `"invited_question"`, `"followup"`, 1), domain.ReasonFocusFollowup, domain.DecisionReply},
		{"human interlocutor", "小岑", `{"candidate":"none","recipient":"human","relation":"other","source":"","reply":"","current":"m3","response_need":"required","resolution":"unresolved"}`, domain.ReasonTargetOther, domain.DecisionSilent},
		{"unconfirmed interlocutor", "有人", `{"candidate":"none","recipient":"unknown","relation":"none","source":"","reply":"","current":"m3","response_need":"unknown","resolution":"unknown"}`, domain.ReasonTargetOther, domain.DecisionSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, cls := repairFixture(t)
			in.GroupContext.Messages[0].Text = "你能帮我看懂一张车票上的标记吗？"
			in.GroupContext.Messages[1].Text = "能认出常见的车次和座位标记。"
			question := "那换个话题，" + tc.recipient + "也能解释一下老式钟表上的刻度吗？"
			in.Task.Message.Text, in.GroupContext.Current.Text = question, question
			repair := PrepareContinuationRepair(in, cls)
			if repair == nil {
				t.Fatal("same-owner general candidate should reach semantic repair")
			}
			system, prompt := repair.Prompt()
			if !strings.Contains(system, "同一人发言、时间接近") || !strings.Contains(prompt, question) || !strings.Contains(prompt, in.GroupContext.Messages[1].Text) {
				t.Fatalf("missing follow-up criteria or evidence in compact prompt")
			}
			if applied := repair.Apply(&cls, tc.raw); applied != (tc.action == domain.DecisionReply) {
				t.Fatalf("applied=%v, want action %s", applied, tc.action)
			}
			in.BindV3Focus(cls)
			if got := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{}); got.Action != tc.action || got.ReasonCode != tc.reason {
				t.Fatalf("decision=%+v, want %s/%s", got, tc.action, tc.reason)
			}
		})
	}
}

func TestContinuationRepairEligibility(t *testing.T) {
	for name, mutate := range map[string]func(*domain.Input, *domain.Classification){
		"foreign mention": func(in *domain.Input, _ *domain.Classification) {
			in.Task.Segments = []ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": "52"}}}
		},
		"direct robot mention": func(in *domain.Input, _ *domain.Classification) {
			in.Task.Segments = []ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": "50"}}}
		},
		"foreign quote": func(in *domain.Input, _ *domain.Classification) {
			in.Task.Segments = []ob.Segment{{Type: ob.SegReply, Data: map[string]string{"id": "11"}}}
		},
		"foreign owner":       func(in *domain.Input, _ *domain.Classification) { in.FocusCandidates[0].OwnerSenderID = 52 },
		"unconfirmed receipt": func(in *domain.Input, _ *domain.Classification) { in.FocusCandidates[0].OutboundID = "" },
		"expired focus":       func(in *domain.Input, _ *domain.Classification) { in.FocusCandidates[0].ExpiresAt = in.Now },
		"missing original": func(in *domain.Input, _ *domain.Classification) {
			in.GroupContext.Messages = in.GroupContext.Messages[1:]
		},
		"missing reply": func(in *domain.Input, _ *domain.Classification) {
			in.GroupContext.Messages = in.GroupContext.Messages[:1]
		},
		"truncated":                func(in *domain.Input, _ *domain.Classification) { in.GroupContext.Truncated = true },
		"history denied":           func(in *domain.Input, _ *domain.Classification) { in.Policy.AllowHistoryRead = false },
		"reply denied":             func(in *domain.Input, _ *domain.Classification) { in.Policy.ToolPermissions = nil },
		"replay":                   func(in *domain.Input, _ *domain.Classification) { in.FixedBackground = true },
		"non v3":                   func(in *domain.Input, _ *domain.Classification) { in.SemanticV3 = false },
		"different provider":       func(_ *domain.Input, c *domain.Classification) { c.SemanticV3.SystemOneWire = nil },
		"missing current citation": func(_ *domain.Input, c *domain.Classification) { c.SemanticV3.Prediction.EvidenceMessageIDs = nil },
		"resolved with history cited": func(_ *domain.Input, c *domain.Classification) {
			c.SemanticV3.Prediction.Resolution = "resolved"
			c.SemanticV3.Prediction.EvidenceMessageIDs = []string{"m2", "m3"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			in, cls := repairFixture(t)
			mutate(&in, &cls)
			if PrepareContinuationRepair(in, cls) != nil {
				t.Fatal("ineligible first result reached repair")
			}
		})
	}
}

func TestContinuationRepairRejectsUnprovenAnswers(t *testing.T) {
	for name, raw := range map[string]string{
		"no candidate":         strings.Replace(positiveRepair, `"f1"`, `"none"`, 1),
		"human recipient":      strings.Replace(positiveRepair, `"self_agent"`, `"human"`, 1),
		"wrong source":         strings.Replace(positiveRepair, `"m1"`, `"m3"`, 1),
		"wrong reply":          strings.Replace(positiveRepair, `"m2"`, `"m1"`, 1),
		"wrong trigger":        strings.Replace(positiveRepair, `"m3"`, `"m2"`, 1),
		"resolved":             strings.Replace(positiveRepair, `"unresolved"`, `"resolved"`, 1),
		"no required response": strings.Replace(positiveRepair, `"required"`, `"none"`, 1),
		"invalid relation":     strings.Replace(positiveRepair, `"invited_question"`, `"other"`, 1),
		"wrong speech act":     strings.Replace(positiveRepair, `"invited_question"`, `"choice_answer"`, 1),
		"duplicate":            strings.TrimSuffix(positiveRepair, "}") + `,"reply":"m2"}`,
		"null":                 strings.Replace(positiveRepair, `"m1"`, `null`, 1),
		"unknown field":        strings.Replace(positiveRepair, `"source"`, `"extra"`, 1),
		"trailing data":        positiveRepair + `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			in, cls := repairFixture(t)
			cls.AlreadyResolved = 1
			cls.SemanticV3.Prediction.Resolution = "resolved"
			repair := PrepareContinuationRepair(in, cls)
			if repair == nil || repair.Apply(&cls, raw) || cls.Target != domain.TargetHuman || cls.AlreadyResolved != 1 || cls.ContinuationRepair.Outcome != "rejected" {
				t.Fatalf("unproven repair changed routing: %+v", cls)
			}
		})
	}
}
