package application

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

func TestGroupParticipationEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, relation, choice, preference string
		refs                               []string
		foreign, call                      bool
		wantRelation, wantPreference       string
	}{
		{"ordinary change of subject", "same_speaker_continuation", "i1", "same_speaker_confirmed_reply", []string{"m4", "m1", "m2"}, false, false, "same_speaker_continuation", ""},
		{"mild uncertainty with one confirmed turn", "unknown", "i1", "same_speaker_confirmed_reply", []string{"m4", "m2"}, false, false, "same_speaker_continuation", "same_speaker_confirmed_reply"},
		{"foreign mention has precedence", "same_speaker_continuation", "i1", "same_speaker_confirmed_reply", []string{"m4", "m1", "m2"}, true, false, "", ""},
		{"same text after the human reply", "directed_to_nagi", "none", "none", []string{"m4", "m3"}, false, false, "no_response", ""},
		{"explicit name in the human thread", "directed_to_nagi", "none", "none", []string{"m4", "m3"}, false, true, "directed_to_nagi", ""},
		{"unconfirmed turn has no binding", "same_speaker_continuation", "none", "none", []string{"m4", "m3"}, false, false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := participationTestWindow()
			if tc.foreign {
				in.Messages[3].QQ.Mentions = []string{"member_2"}
			}
			if tc.call {
				in.Messages[3].Text = "Nagi，" + in.Messages[3].Text
			}
			raw := participationTestResponse(t, tc.relation, tc.choice, tc.preference, tc.refs)
			got := ParseGroupParticipation(in, raw)
			if p := got.GroupParticipation; got.Available != (tc.wantRelation != "") || p.Relation != tc.wantRelation || p.AmbiguityPreference != tc.wantPreference {
				t.Fatalf("got %+v available=%t", p, got.Available)
			}
			if tc.wantRelation == "same_speaker_continuation" &&
				(got.GroupParticipation.BoundSourceMessageID != 101 || got.GroupParticipation.BoundReplyMessageID != 102 || !slices.Equal(got.GroupParticipation.EvidenceMessageIDs, []int64{104, 101, 102})) {
				t.Fatalf("turn evidence not bound: %+v", got.GroupParticipation)
			}
		})
	}
}

func TestGroupParticipationChecksNeedAndRecipientSeparately(t *testing.T) {
	for _, tc := range []struct {
		name, relation, need, evidence, quote, want string
		refs                                        []string
	}{
		{"another member's bot reply", domain.GroupRelationDirected, "needed", "turn", "", domain.GroupRelationNoResponse, []string{"m4", "m2"}},
		{"trigger alone without an addressee", domain.GroupRelationDirected, "needed", "none", "", domain.GroupRelationNoResponse, []string{"m4"}},
		{"unsolicited offline invitation", domain.GroupRelationOpen, "social_invitation", "group_request", "", domain.GroupRelationNoResponse, []string{"m4"}},
		{"semantic address without a name", domain.GroupRelationDirected, "needed", "self_address", "", domain.GroupRelationDirected, []string{"m4"}},
		{"claimed semantic address quoting itself", domain.GroupRelationDirected, "needed", "self_address", "m1", domain.GroupRelationNoResponse, []string{"m4", "m1"}},
		{"bot quote doesn't make thanks a request", domain.GroupRelationDirected, "none", "protocol", "m2", domain.GroupRelationNoResponse, []string{"m4", "m2"}},
		{"new request explicitly quoting the bot", domain.GroupRelationDirected, "needed", "protocol", "m2", domain.GroupRelationDirected, []string{"m4", "m2"}},
		{"public help request", domain.GroupRelationOpen, "open_help", "group_request", "", domain.GroupRelationOpen, []string{"m4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := participationTestWindow()
			if tc.name == "another member's bot reply" {
				in.Messages[0].Sender = "member_2"
			}
			if tc.need == "none" {
				in.Messages[3].Text = "谢谢"
			}
			if tc.quote != "" {
				in.Messages[3].QQ.Replies = []string{tc.quote}
			}
			raw, err := json.Marshal(GroupParticipationWire{Relation: tc.relation, CandidateID: "none", Refs: tc.refs,
				ResponseNeed: tc.need, RecipientEvidence: tc.evidence, AmbiguityPreference: "none", MessageState: "complete",
				Resolution: "unresolved", IncrementalValue: "useful", Control: "none"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := RunGroupParticipation(in, func(review bool) ([]byte, error) {
				if review {
					t.Fatal("independent review for a conclusive need or evidence decision")
				}
				return raw, nil
			})
			if err != nil || !got.Available || got.GroupParticipation.Relation != tc.want {
				t.Fatalf("got %v, err %v; want %s", got.GroupParticipation, err, tc.want)
			}
		})
	}
}

func TestGroupParticipationNativeMentionAndContinuation(t *testing.T) {
	for _, tc := range []struct {
		name, addressee, need, evidence, control string
		mention, incomplete, quoteOther          bool
		candidate                                string
		wantRelation                             string
		wantAction                               domain.Decision
		wantClosure                              bool
		wantReview                               bool
	}{
		{name: "native mention with no task value still replies", addressee: "nagi", need: "none", mention: true, wantRelation: domain.GroupRelationDirected, wantAction: domain.DecisionReply},
		{name: "native mention addressed by the configured name still replies", addressee: "Nagi", need: "none", mention: true, wantRelation: domain.GroupRelationDirected, wantAction: domain.DecisionReply},
		{name: "native mention asked to stop stays silent", addressee: "nagi", need: "none", mention: true, control: string(domain.ControlMuteRequest), wantRelation: domain.GroupRelationNoResponse, wantAction: domain.DecisionSilent},
		{name: "incomplete native mention waits", addressee: "nagi", need: "none", mention: true, incomplete: true, wantRelation: domain.GroupRelationDirected, wantAction: domain.DecisionDefer},
		{name: "mention of someone else stays silent", addressee: "other", need: "none", mention: true, wantRelation: domain.GroupRelationOther, wantAction: domain.DecisionSilent, wantReview: true},
		{name: "quote redirected to another member stays silent", addressee: "other", need: "none", quoteOther: true, wantRelation: domain.GroupRelationOther, wantAction: domain.DecisionSilent},
		{name: "semantic summon without a native mention still replies", addressee: "nagi", need: "needed", evidence: "self_address", wantRelation: domain.GroupRelationDirected, wantAction: domain.DecisionReply},
		{name: "verified follow-up replies even when the model calls it resolved", addressee: "nagi", need: "needed", evidence: "turn", candidate: "i1", wantRelation: domain.GroupRelationContinuation, wantAction: domain.DecisionReply},
		{name: "backchannel keeps the interaction without a reply", addressee: "nagi", need: "none", evidence: "turn", candidate: "i1", wantRelation: domain.GroupRelationNoResponse, wantAction: domain.DecisionSilent, wantReview: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := participationTestWindow()
			window.Interactions[0].Turns[0].Current = true
			if tc.mention {
				window.Messages[3].QQ.Mentions = []string{window.SelfSender}
			}
			if tc.incomplete {
				window.Messages[3].QQ.Incomplete = true
			}
			if tc.quoteOther {
				window.Messages[3].QQ.Replies = []string{"m3"}
			}
			if tc.evidence == "" {
				tc.evidence = "none"
			}
			wire := GroupParticipationWire{Addressee: tc.addressee, TaskScope: "same_request", ResponseNeed: tc.need, RecipientEvidence: tc.evidence,
				CandidateID: "none", Refs: []string{"m4"}, MessageState: "complete", Resolution: "resolved", IncrementalValue: "redundant",
				AmbiguityPreference: "none", Control: "none"}
			if tc.control != "" {
				wire.Control = tc.control
			}
			if tc.candidate != "" {
				window.Messages[2].Sender = window.Messages[3].Sender
				wire.CandidateID = tc.candidate
				wire.Refs = []string{"m4", "m1", "m2"}
			}
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			answer, err := RunGroupParticipation(window, func(bool) ([]byte, error) {
				calls++
				return raw, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			input := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "group", BotID: 9, Message: domain.Message{SenderID: 1}},
				Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}}
			rule := domain.EvaluateHardRules(input, answer, domain.MetadataSignals{})
			p := answer.GroupParticipation
			if p.Relation != tc.wantRelation || rule.Action != tc.wantAction || (p.Closure != nil) != tc.wantClosure || (calls != 1) != tc.wantReview {
				t.Fatalf("relation %s action %s closure %v calls %d; want %s %s closure %t review %t (%+v)",
					p.Relation, rule.Action, p.Closure != nil, calls, tc.wantRelation, tc.wantAction, tc.wantClosure, tc.wantReview, p)
			}
		})
	}
}

func TestStoredNativeMentionObligationReplies(t *testing.T) {
	cls := domain.Classification{Available: true, Control: domain.ControlNone, MessageState: domain.MessageStateComplete,
		GroupParticipation: &domain.GroupParticipationResult{Status: "complete", Relation: domain.GroupRelationNoResponse,
			Addressee: "nagi", ResponseNeed: "none", MessageState: domain.MessageStateComplete, Resolution: "resolved", IncrementalValue: "none"}}
	in := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "group", BotID: 1341939164, Segments: []ob.Segment{ob.At(1341939164), ob.Text(" hi")}},
		Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}}
	rule := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{})
	if rule.Action != domain.DecisionReply || rule.ReasonCode != domain.ReasonExplicitMention {
		t.Fatalf("stored @ hi stayed silent: %+v", rule)
	}
	cls.GroupParticipation.Addressee = "小雪"
	in.BotName = "小雪"
	if named := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{}); named.Action != domain.DecisionReply || named.ReasonCode != domain.ReasonExplicitMention {
		t.Fatalf("stored @ addressed by the robot name stayed silent: %+v", named)
	}
	cls.GroupParticipation.Addressee = "other"
	if again := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{}); again.Action != domain.DecisionSilent {
		t.Fatalf("an @ whose addressee is someone else replied: %+v", again)
	}
}

func TestGroupParticipationNaturalClosureEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*RelationShadowInput, *GroupParticipationWire)
		want   bool
	}{
		{name: "明确结束当前回合", want: true},
		{name: "已有更新回合", change: func(in *RelationShadowInput, _ *GroupParticipationWire) { in.Interactions[0].Turns[0].Current = false }},
		{name: "回复来源不是同一发言者", change: func(in *RelationShadowInput, _ *GroupParticipationWire) { in.Messages[0].Sender = "member_2" }},
		{name: "没有引用来源", change: func(_ *RelationShadowInput, wire *GroupParticipationWire) { wire.Refs = []string{"m4", "m2"} }},
		{name: "引用另一个群友", change: func(in *RelationShadowInput, _ *GroupParticipationWire) { in.Messages[3].QQ.Replies = []string{"m3"} }},
		{name: "没有选择特定回合", change: func(_ *RelationShadowInput, wire *GroupParticipationWire) { wire.CandidateID = "none" }},
		{name: "歧义偏好", change: func(_ *RelationShadowInput, wire *GroupParticipationWire) {
			wire.AmbiguityPreference = "same_speaker_confirmed_reply"
		}},
		{name: "其他群友已经解答", change: func(_ *RelationShadowInput, wire *GroupParticipationWire) { wire.Refs = append(wire.Refs, "m3") }},
		{name: "感谢后继续追问", change: func(_ *RelationShadowInput, wire *GroupParticipationWire) {
			wire.Relation, wire.Resolution, wire.IncrementalValue = domain.GroupRelationContinuation, "unresolved", "useful"
			wire.ResponseNeed, wire.RecipientEvidence = "needed", "turn"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := participationTestWindow()
			candidate := &in.Interactions[0]
			candidate.interactionID, candidate.version = "known_interaction", 2
			turn := &candidate.Turns[0]
			turn.Current, turn.sourceRowID, turn.replyRowID = true, 1, 2
			wire := GroupParticipationWire{TurnClosure: "m2", ResponseNeed: "none", RecipientEvidence: "none", Relation: domain.GroupRelationNoResponse, CandidateID: "i1",
				MessageState: domain.MessageStateComplete, Resolution: "resolved", IncrementalValue: "none",
				Control: "none", AmbiguityPreference: "none", Refs: []string{"m4", "m1", "m2"}}
			if tc.change != nil {
				tc.change(&in, &wire)
			}
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			got := ParseGroupParticipation(in, raw).GroupParticipation
			if (got.Closure != nil) != tc.want {
				t.Fatalf("closure = %+v, want bound=%t", got, tc.want)
			}
			if tc.want && (*got.Closure != (domain.GroupTurnClosure{InteractionID: "known_interaction", Version: 2, SourceRowID: 1, ReplyRowID: 2}) ||
				got.BoundSourceMessageID != 101 || got.BoundReplyMessageID != 102) {
				t.Fatalf("wrong closure binding: %+v", got)
			}
		})
	}
}

func TestGroupParticipationDistinguishesMentionedPersonFromAddressee(t *testing.T) {
	for _, tc := range []struct {
		name, text, role, relation string
		refs                       bool
		quote                      int64
		mode                       scope.ReplyMode
		reason                     string
	}{
		{"谈论群友", " 最喜欢玩三角洲，你知道嘛", "referent", domain.GroupRelationContinuation, true, 0, scope.ModeIntentBased, domain.ReasonFocusFollowup},
		{"粗粒度关系误把提及当转向", " 最喜欢玩三角洲，你知道嘛", "referent", domain.GroupRelationOther, true, 0, scope.ModeIntentBased, domain.ReasonFocusFollowup},
		{"直接问被提及者", " 你最喜欢玩什么？", "addressee", domain.GroupRelationOther, false, 0, scope.ModeIntentBased, domain.ReasonFocusOther},
		{"转向另一位有名群友", " 最喜欢玩三角洲，老王你知道嘛？", "other_listener", domain.GroupRelationOther, true, 0, scope.ModeIntentBased, domain.ReasonFocusOther},
		{"歧义没有二次语义调用", " 最喜欢玩三角洲，你知道嘛", "unknown", "unknown", false, 0, scope.ModeIntentBased, domain.ReasonFocusOther},
		{"缺少证据", " 最喜欢玩三角洲，你知道嘛", "referent", domain.GroupRelationContinuation, false, 0, scope.ModeIntentBased, domain.ReasonFocusOther},
		{"引用群友", " 最喜欢玩三角洲，你知道嘛", "referent", domain.GroupRelationContinuation, true, 103, scope.ModeIntentBased, domain.ReasonFocusOther},
		{"仅明确提及", " 最喜欢玩三角洲，你知道嘛", "referent", domain.GroupRelationContinuation, true, 0, scope.ModeMentionOnly, domain.ReasonNotAddressed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, active := shadowInputFixture()
			in.GroupParticipation, in.Policy.ReplyMode = true, tc.mode
			in.Task.Segments = []ob.Segment{ob.At(20), ob.Text(tc.text)}
			if tc.quote > 0 {
				in.Task.Segments = append([]ob.Segment{ob.Reply(ob.MessageID(tc.quote))}, in.Task.Segments...)
			}
			window, err := BuildRelationShadowInput(in, active)
			if err != nil {
				t.Fatal(err)
			}
			trigger := window.Messages[len(window.Messages)-1]
			if len(trigger.QQ.Mentions) != 1 || trigger.QQ.Mentions[0] == "20" ||
				!strings.HasPrefix(trigger.Text, trigger.QQ.Mentions[0]+tc.text) {
				t.Fatalf("unexpected mention projection: %+v", trigger)
			}
			refs, candidate := []string{window.TriggerID}, "none"
			if tc.relation == domain.GroupRelationContinuation || tc.refs {
				candidate = window.Interactions[0].ID
				if tc.refs {
					turn := window.Interactions[0].Turns[0]
					refs = append(refs, turn.SourceID, turn.ReplyID)
				}
			}
			var wire map[string]any
			if err := json.Unmarshal(participationTestResponse(t, tc.relation, candidate, "none", refs), &wire); err != nil {
				t.Fatal(err)
			}
			wire[participationMentionRole] = tc.role
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			cls, err := RunGroupParticipation(window, func(review bool) ([]byte, error) {
				calls++
				return raw, nil
			})
			if err != nil || calls != 1 || len(window.Messages[len(window.Messages)-1].QQ.Mentions) != 1 {
				t.Fatalf("classification changed call count or input QQ evidence: calls=%d err=%v", calls, err)
			}
			got := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{})
			if got.ReasonCode != tc.reason {
				t.Fatalf("decision %+v, want %s, classification %+v", got, tc.reason, cls.GroupParticipation)
			}
			if tc.reason == domain.ReasonFocusFollowup &&
				(got.Action != domain.DecisionReply || !cls.GroupParticipation.ForeignMentionsAreReferents || cls.GroupParticipation.BoundReplyMessageID != 106) {
				t.Fatalf("confirmed turn not bound: %+v", cls.GroupParticipation)
			}
		})
	}
}

func TestGroupParticipationSelectsReplyPathIndependently(t *testing.T) {
	in := participationTestWindow()
	in.Messages[3].QQ.Mentions = []string{in.SelfSender}
	var wire map[string]any
	if err := json.Unmarshal(participationTestResponse(t, "directed_to_nagi", "none", "none", []string{"m4"}), &wire); err != nil {
		t.Fatal(err)
	}
	for _, input := range []any{"ordinary", "history_or_memory", "tool_or_media", "unknown", "untrusted", 42} {
		wire["reply_path"] = input
		raw, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		parsed := ParseGroupParticipation(in, raw)
		if !parsed.Available || parsed.GroupParticipation.Relation != domain.GroupRelationDirected {
			t.Fatalf("reply path %v altered ownership: %+v", input, parsed)
		}
		path := parsed.GroupParticipation.ReplyPath
		switch input {
		case "ordinary", "history_or_memory", "tool_or_media":
			if string(path) != input {
				t.Fatalf("reply path = %q, want %v", path, input)
			}
		default:
			if path != "" {
				t.Fatalf("unrecognized route %v was accepted", input)
			}
		}
	}
}

func TestGroupParticipationReviewIsBounded(t *testing.T) {
	in := participationTestWindow()
	in.Messages[3].Text = "这事挺有意思，Nagi 你知道吗？"
	main := participationTestResponse(t, "unknown", "none", "none", []string{"m4"})
	open := participationTestResponse(t, "open_group", "none", "none", []string{"m4"})
	direct := participationTestResponse(t, "directed_to_nagi", "none", "none", []string{"m4"})
	for _, tc := range []struct {
		name   string
		main   []byte
		review bool
		want   []bool
	}{
		{"valid open stays single", open, false, []bool{false}},
		{"unknown with independent route", main, true, []bool{false, true}},
		{"unknown without independent route", main, false, []bool{false, true}},
		{"malformed stays single", []byte("{}"), false, []bool{false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := in
			window.Messages = slices.Clone(in.Messages)
			if strings.HasPrefix(tc.name, "unknown") {
				window.Messages[3].QQ.Mentions = []string{window.SelfSender}
			}
			var calls []bool
			got, err := RunGroupParticipation(window, func(review bool) ([]byte, error) {
				calls = append(calls, review)
				if !review {
					return tc.main, nil
				}
				if !tc.review {
					return nil, ErrGroupParticipationReviewUnavailable
				}
				return direct, nil
			})
			if err != nil || !slices.Equal(calls, tc.want) || got.Available != (tc.review || tc.name == "valid open stays single") {
				t.Fatalf("calls=%v available=%t err=%v", calls, got.Available, err)
			}
		})
	}
}

func TestGroupParticipationReviewTimeoutPreservesAmbiguity(t *testing.T) {
	in := participationTestWindow()
	in.Messages[3].Text = "这事挺有意思，Nagi 你知道吗？"
	in.Messages[3].QQ.Mentions = []string{in.SelfSender}
	main := participationTestResponse(t, "unknown", "none", "none", []string{"m4"})
	got, err := RunGroupParticipation(in, func(review bool) ([]byte, error) {
		if review {
			return nil, context.DeadlineExceeded
		}
		return main, nil
	})
	if err != context.DeadlineExceeded || got.FailureCode != domain.ReasonParticipationUncertain {
		t.Fatalf("failure=%q err=%v", got.FailureCode, err)
	}
}

func TestGroupParticipationMaterialMaintainsOrderedEvidenceAndReceipt(t *testing.T) {
	in := participationTestWindow()
	in.WaitingRelation, in.waitingReplyID = domain.GroupRelationDirected, 102
	in.FollowupIDs = []string{"m5"}
	in.Messages = append(in.Messages, RelationShadowMessage{ID: "m5", Sender: "member_1", PlatformMessageID: 105, Text: "完整日志"})
	raw := []byte(`{"material":"delivered","resolution":"unresolved","refs":["m5","m4"]}`)
	answer := ParseGroupParticipation(in, raw)
	p := answer.GroupParticipation
	if !answer.Available || p.Relation != domain.GroupRelationContinuation || !p.CandidateBound || p.CandidateID != "i1" || p.BoundReplyMessageID != 102 {
		t.Fatalf("unexpected resumed relation: %+v", p)
	}
	if !slices.Equal(p.Refs, []string{"m5", "m4", "m1", "m2"}) || !slices.Equal(p.EvidenceMessageIDs, []int64{105, 104, 101, 102}) {
		t.Fatalf("evidence aliases lost alignment: %+v", p)
	}
	in.Interactions = nil
	answer = ParseGroupParticipation(in, raw)
	if answer.Available || answer.FailureCode != domain.ReasonParticipationUncertain {
		t.Fatalf("stale bound receipt was reused: %+v", answer.GroupParticipation)
	}
}

func participationTestWindow() RelationShadowInput {
	return RelationShadowInput{SelfSender: "agent", SelfNames: map[string]string{"call": "Nagi"}, TriggerID: "m4",
		Messages: []RelationShadowMessage{
			{ID: "m1", Sender: "member_1", PlatformMessageID: 101, Text: "火星有多大？"},
			{ID: "m2", Sender: "agent", PlatformMessageID: 102, Text: "大约 6779 公里。"},
			{ID: "m3", Sender: "member_2", PlatformMessageID: 103, Text: "这个游戏我玩过。"},
			{ID: "m4", Sender: "member_1", PlatformMessageID: 104, Text: "你知道文明6嘛？"},
		}, Interactions: []RelationShadowInteraction{{ID: "i1", Turns: []RelationShadowTurn{{SourceID: "m1", ReplyID: "m2"}}}}}
}

func participationTestResponse(t *testing.T, relation, candidate, preference string, refs []string) []byte {
	t.Helper()
	need, evidence := "needed", "turn"
	switch relation {
	case domain.GroupRelationDirected:
		evidence = "self_address"
	case domain.GroupRelationOpen:
		need, evidence = "open_help", "group_request"
	case domain.GroupRelationNoResponse:
		need, evidence = "none", "none"
	}
	raw, err := json.Marshal(GroupParticipationWire{Relation: relation, ResponseNeed: need, RecipientEvidence: evidence, CandidateID: candidate, AmbiguityPreference: preference, Refs: refs,
		MessageState: "complete", Resolution: "unresolved", IncrementalValue: "useful", Control: "none"})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestGroupParticipationCompoundRequestAndExpiredHistory(t *testing.T) {
	for _, tc := range []struct {
		name, text, primary, reviewer, candidate, reviewReason string
		expired, otherOwner, foreign, wantReply                bool
	}{
		{name: "110 asks identity", text: "Nagi 你知道我是谁嘛？", primary: domain.GroupRelationDirected, wantReply: true},
		{name: "111 follows up with naming request", text: "以后叫我海盐", primary: domain.GroupRelationContinuation, candidate: "i1", wantReply: true},
		{name: "112 compound after expiry", text: "我最喜欢喝米浆，你知道那是什么嘛？", primary: domain.GroupRelationNoResponse, reviewer: domain.GroupRelationDirected, candidate: "h1", reviewReason: "recent_turn_conflict", expired: true, wantReply: true},
		{name: "113 compound with medial name", text: "我最喜欢喝米浆，Nagi 你知道那是什么嘛？", primary: domain.GroupRelationNoResponse, reviewer: domain.GroupRelationDirected, reviewReason: "recent_turn_conflict", expired: true, wantReply: true},
		{name: "114 summons", text: "Nagi?", primary: domain.GroupRelationDirected, wantReply: true},
		{name: "115 repeats the preference question", text: "我最喜欢喝米浆，你知道那是什么嘛？", primary: domain.GroupRelationContinuation, candidate: "i1", wantReply: true},
		{name: "another member owns the expired receipt", text: "那个你知道吗？", primary: domain.GroupRelationNoResponse, expired: true, otherOwner: true},
		{name: "forwarded name is not addressee", text: "Nagi 刚才说别点链接。", primary: domain.GroupRelationNoResponse, reviewer: domain.GroupRelationNoResponse, reviewReason: "recent_turn_conflict", expired: true},
		{name: "questions to a named member stay silent", text: "群友，你听到 Nagi 刚才的回答了吗？", primary: domain.GroupRelationOther, foreign: true, expired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := participationTestWindow()
			in.Messages[3].Text = tc.text
			in.Interactions[0].Turns[0].Current = true
			in.Messages[0].AtMS, in.Messages[1].AtMS, in.Messages[2].AtMS = -121_000, -111_000, -120_000
			if tc.expired {
				in.Interactions[0].ID = "h1"
				in.RecentExpired, in.Interactions = in.Interactions, nil
			}
			if tc.otherOwner {
				in.Messages[0].Sender = "member_2"
			}
			if tc.foreign {
				in.Messages[3].QQ.Mentions = []string{"member_2"}
			}
			makeResult := func(relation string) []byte {
				wire := GroupParticipationWire{Relation: relation, ResponseNeed: "needed", RecipientEvidence: "self_address", CandidateID: "none",
					Refs: []string{"m4"}, MessageState: "complete", Resolution: "unresolved", IncrementalValue: "useful", Control: "none", AmbiguityPreference: "none"}
				if relation == domain.GroupRelationNoResponse {
					wire.ResponseNeed, wire.RecipientEvidence = "none", "none"
				}
				if tc.foreign {
					wire.ForeignMentionRole, wire.RecipientEvidence = "addressee", "none"
				}
				if tc.candidate != "" && relation != domain.GroupRelationNoResponse {
					wire.CandidateID, wire.RecipientEvidence = tc.candidate, "turn"
					wire.Refs = []string{"m4", "m1", "m2"}
				}
				raw, err := json.Marshal(wire)
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			var calls int
			answer, err := RunGroupParticipation(in, func(review bool) ([]byte, error) {
				calls++
				if review {
					if tc.reviewer == "" {
						t.Fatal("unexpected review")
					}
					return makeResult(tc.reviewer), nil
				}
				return makeResult(tc.primary), nil
			})
			p := answer.GroupParticipation
			if err != nil || p.InitialRelation != tc.primary || p.ReviewReason != tc.reviewReason {
				t.Fatalf("answer=%+v err=%v", p, err)
			}
			if tc.reviewReason != "" {
				outcome := "accepted"
				if tc.reviewer == domain.GroupRelationNoResponse {
					outcome = "kept"
				}
				if calls != 2 || p.ReviewOutcome != outcome {
					t.Fatalf("calls=%d answer=%+v", calls, p)
				}
			}
			if tc.candidate == "h1" && (p.HistoricalReplyID != 102 || p.CandidateBound || p.Correction != "expired_turn_new" || p.ExpiredCandidateID != "h1") {
				t.Fatalf("historical evidence became an active binding: %+v", p)
			}
			reply := p.Relation == domain.GroupRelationDirected || p.Relation == domain.GroupRelationContinuation && p.CandidateBound
			if reply != tc.wantReply {
				t.Fatalf("reply=%t result=%+v", reply, p)
			}
		})
	}
}

func TestGroupParticipationCorrectsConflictingReviewFields(t *testing.T) {
	for _, tc := range []struct {
		name, text, candidate, recipient, need, correction string
		expired, humanAnchor, explicit, wantReply          bool
	}{
		{name: "explicit request misread as public help", text: "已经试过一次，Nagi，按你提的顺序做了，接下来该量哪里？", recipient: "group_request", need: "open_help", correction: "recipient_evidence", explicit: true, wantReply: true},
		{name: "unlisted candidate can be checked through both receipts", text: "那该怎么做？", recipient: "none", need: "needed", correction: "paired_reply", wantReply: true},
		{name: "explicitly selected expired candidate permits unrelated interruption", text: "那该怎么做？", candidate: "h1", recipient: "none", need: "needed", correction: "expired_turn_new", expired: true, wantReply: true},
		{name: "reference to other speaker prevents paired correction", text: "那该怎么做？", recipient: "none", need: "needed", humanAnchor: true},
		{name: "quoted speech stays silent", text: "群友转述：“Nagi，你明白吗？”", recipient: "none", need: "needed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := participationTestWindow()
			in.Messages[3].Text = tc.text
			if !tc.expired {
				in.Messages[2], in.Messages[1] = in.Messages[1], in.Messages[2]
			} else {
				in.Interactions[0].ID = "h1"
				in.RecentExpired, in.Interactions = in.Interactions, nil
			}
			wire := GroupParticipationWire{
				Relation: domain.GroupRelationOpen, ResponseNeed: tc.need, RecipientEvidence: tc.recipient,
				CandidateID: "none", MessageState: "complete", Resolution: "unresolved", IncrementalValue: "useful",
				Control: "none", AmbiguityPreference: "none", Refs: []string{"m4"},
			}
			if tc.explicit {
				in.Messages[3].QQ.Mentions = []string{in.SelfSender}
			}
			if !tc.explicit && tc.name != "quoted speech stays silent" {
				wire.Refs = []string{"m4", "m1", "m2"}
			}
			if tc.humanAnchor {
				wire.Refs = append(wire.Refs, "m3")
			}
			if tc.candidate != "" {
				wire.CandidateID = tc.candidate
			}
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			got, err := RunGroupParticipation(in, func(bool) ([]byte, error) { return raw, nil })
			p := got.GroupParticipation
			replies := got.Available && (p.Relation == domain.GroupRelationDirected || p.Relation == domain.GroupRelationContinuation)
			if err != nil || replies != tc.wantReply || p.Correction != tc.correction && tc.wantReply {
				t.Fatalf("answer=%+v reply=%t error=%v", p, replies, err)
			}
		})
	}
}

func TestGroupParticipationReportedSpeechChecksConfirmedQuote(t *testing.T) {
	const reported = "美术老师转述她之前的提问：『Nagi，这一层该用哪种颜料？』"
	const separateQuestion = reported + "。那我该预留多少空白？"
	for _, tc := range []struct {
		name, text string
		quote      string
	}{
		{name: "third party's reported question", text: reported},
		{name: "separate question with identical model evidence remains ambiguous", text: separateQuestion},
		{name: "separate question quotes the delivered reply", text: separateQuestion, quote: "m2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := participationTestWindow()
			in.Messages[3].Text = tc.text
			if tc.quote != "" {
				in.Messages[3].QQ.Replies = []string{tc.quote}
			}
			raw, err := json.Marshal(GroupParticipationWire{Relation: domain.GroupRelationDirected, CandidateID: "i1",
				ResponseNeed: "needed", RecipientEvidence: "none", MessageState: "complete", Resolution: "unresolved",
				IncrementalValue: "useful", Control: "none", AmbiguityPreference: "none", Refs: []string{"m4", "m1", "m2"}})
			if err != nil {
				t.Fatal(err)
			}
			var calls int
			result, err := RunGroupParticipation(in, func(bool) ([]byte, error) {
				calls++
				return raw, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			p := result.GroupParticipation
			if tc.quote != "" {
				if calls != 1 || !result.Available || p.Relation != domain.GroupRelationContinuation || p.BoundReplyMessageID != 102 {
					t.Fatalf("confirmed quote calls=%d result=%+v", calls, p)
				}
			} else if calls != 2 || result.Available || result.FailureCode != domain.ReasonParticipationUncertain ||
				p.InitialRelation != domain.GroupRelationDirected || p.ReviewReason != "recipient_evidence_conflict" || p.ReviewOutcome != "kept" {
				t.Fatalf("same evidence calls=%d result=%+v failure=%q", calls, p, result.FailureCode)
			}
		})
	}
}

func TestGroupParticipationCurrentRequestAndHistoricalBinding(t *testing.T) {
	for _, tc := range []struct {
		name, scope, evidence, addressee, need string
		role, quote, candidate, resolution     string
		expired, anotherOwner, incomplete      bool
		wantRelation                           string
		wantAction                             domain.Decision
	}{
		{name: "old resolution and invalid candidate cannot silence a new request", scope: "new_request", evidence: "self_address", candidate: "stale", resolution: "resolved", wantRelation: domain.GroupRelationDirected, wantAction: domain.DecisionReply},
		{name: "expired candidate used for new request opens a new round", scope: "new_request", evidence: "turn", expired: true, candidate: "i1", wantRelation: domain.GroupRelationDirected, wantAction: domain.DecisionReply},
		{name: "different speaker's receipt cannot establish a turn", scope: "same_request", evidence: "turn", candidate: "i1", anotherOwner: true, wantRelation: domain.GroupRelationNoResponse, wantAction: domain.DecisionSilent},
		{name: "independent direct addressing opens a new interaction despite a live candidate", scope: "new_request", evidence: "self_address", candidate: "i1", wantRelation: domain.GroupRelationDirected, wantAction: domain.DecisionReply},
		{name: "receipt proves who is addressed without binding a new task to the previous task", scope: "new_request", evidence: "turn", candidate: "i1", resolution: "resolved", wantRelation: domain.GroupRelationDirected, wantAction: domain.DecisionReply},
		{name: "confirmed same request can continue", scope: "same_request", evidence: "turn", candidate: "i1", wantRelation: domain.GroupRelationContinuation, wantAction: domain.DecisionReply},
		{name: "confirmed same request already resolved", scope: "same_request", evidence: "turn", candidate: "i1", resolution: "resolved", wantRelation: domain.GroupRelationContinuation, wantAction: domain.DecisionReply},
		{name: "other person's conversation cited as context", scope: "new_request", evidence: "self_address", wantRelation: domain.GroupRelationDirected, wantAction: domain.DecisionReply},
		{name: "human recipient wins over an incorrectly selected bot turn", scope: "same_request", evidence: "turn", candidate: "i1", quote: "m3", wantRelation: domain.GroupRelationOther, wantAction: domain.DecisionSilent},
		{name: "an incorrectly classified foreign mention cannot create self addressing", scope: "new_request", evidence: "self_address", role: "referent", wantRelation: domain.GroupRelationNoResponse, wantAction: domain.DecisionSilent},
		{name: "a human mention as referent preserves a verified robot turn", scope: "same_request", evidence: "turn", role: "referent", candidate: "i1", wantRelation: domain.GroupRelationContinuation, wantAction: domain.DecisionReply},
		{name: "a human mention as addressee denies robot continuation", scope: "same_request", evidence: "turn", role: "addressee", candidate: "i1", wantRelation: domain.GroupRelationOther, wantAction: domain.DecisionSilent},
		{name: "address and an old resolution do not make a report a request", scope: "new_request", evidence: "self_address", need: "none", resolution: "resolved", wantRelation: domain.GroupRelationNoResponse, wantAction: domain.DecisionSilent},
		{name: "same request missing material enters wait", scope: "same_request", evidence: "turn", candidate: "i1", incomplete: true, wantRelation: domain.GroupRelationContinuation, wantAction: domain.DecisionDefer},
		{name: "resolved open group topic stays silent", scope: "same_request", evidence: "group_request", addressee: "group", need: "open_help", resolution: "resolved", wantRelation: domain.GroupRelationOpen, wantAction: domain.DecisionSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := participationTestWindow()
			input := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "group", BotID: 9},
				Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}}
			if tc.expired {
				window.RecentExpired, window.Interactions = window.Interactions, nil
			}
			if tc.anotherOwner {
				window.Messages[0].Sender = "member_2"
			}
			wire := GroupParticipationWire{Addressee: "nagi", TaskScope: tc.scope, ResponseNeed: "needed", RecipientEvidence: tc.evidence,
				CandidateID: "none", Refs: []string{"m4", "m3"}, MessageState: "complete", Resolution: "unresolved", IncrementalValue: "useful",
				AmbiguityPreference: "none", Control: "none"}
			if tc.candidate != "" {
				wire.CandidateID = tc.candidate
				wire.Refs = []string{"m4", "m1", "m2"}
			}
			if tc.addressee != "" {
				wire.Addressee = tc.addressee
			}
			if tc.need != "" {
				wire.ResponseNeed = tc.need
			}
			if tc.resolution != "" {
				wire.Resolution, wire.IncrementalValue = tc.resolution, "redundant"
			}
			if tc.incomplete {
				wire.MessageState = domain.MessageStateIncomplete
			}
			if tc.role != "" {
				wire.ForeignMentionRole = tc.role
				window.Messages[3].QQ.Mentions = []string{"member_2"}
				input.Task.Segments = []ob.Segment{ob.At(2)}
			}
			if tc.quote != "" {
				window.Messages[3].QQ.Replies = []string{tc.quote}
				input.Task.Segments = []ob.Segment{ob.Reply(103)}
			}
			raw, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			answer := ParseGroupParticipation(window, raw)
			p := answer.GroupParticipation
			rule := domain.EvaluateHardRules(input, answer, domain.MetadataSignals{})
			if !answer.Available || p.Relation != tc.wantRelation || rule.Action != tc.wantAction {
				t.Fatalf("got %+v, rule %+v; want relation %s and action %s", p, rule, tc.wantRelation, tc.wantAction)
			}
			if p.CandidateBound != (tc.wantRelation == domain.GroupRelationContinuation) {
				t.Fatalf("unexpected candidate binding: %+v", p)
			}
		})
	}
}

func TestGroupParticipationReviewsDirectEvidenceIndependently(t *testing.T) {
	window := participationTestWindow()
	window.Messages[3].QQ.Mentions = []string{window.SelfSender}
	wire := GroupParticipationWire{Addressee: "group", TaskScope: "same_request", CandidateID: "none",
		ResponseNeed: "none", RecipientEvidence: "none", Refs: []string{"m4"}, MessageState: "complete",
		Resolution: "resolved", IncrementalValue: "redundant", AmbiguityPreference: "none", Control: "none"}
	calls := 0
	answer, err := RunGroupParticipation(window, func(review bool) ([]byte, error) {
		calls++
		if review {
			wire.Addressee, wire.TaskScope, wire.RecipientEvidence, wire.ResponseNeed = "nagi", "new_request", "protocol", "needed"
		}
		return json.Marshal(wire)
	})
	if p := answer.GroupParticipation; err != nil || calls != 2 || p.Relation != domain.GroupRelationDirected ||
		p.ReviewReason != "direct_address_conflict" || p.ReviewOutcome != "accepted" || p.InitialRelation != domain.GroupRelationNoResponse {
		t.Fatalf("got %+v, calls %d, err %v", p, calls, err)
	}
}

func TestGroupParticipationReviewChecksAmbiguousAddressAgainstSameSenderDelivery(t *testing.T) {
	for _, test := range []struct {
		name, addressee, choice                          string
		cited, expired, otherSpeaker, differentRecipient bool
		wantCalls                                        int
		want                                             string
	}{
		{name: "active delivery conflicts with unsupported directed answer", addressee: "nagi", choice: "i1", cited: true, wantCalls: 2, want: domain.GroupRelationContinuation},
		{name: "expired delivery can support a new round", addressee: "nagi", choice: "i1", cited: true, expired: true, wantCalls: 2, want: domain.GroupRelationDirected},
		{name: "open label conflicts with sole uninterrupted same-sender delivery", addressee: "group", choice: "none", wantCalls: 2, want: domain.GroupRelationContinuation},
		{name: "the trigger quotes another member", addressee: "group", choice: "none", otherSpeaker: true, wantCalls: 1, want: domain.GroupRelationOther},
		{name: "foreign source cannot support the selected receipt", addressee: "nagi", choice: "i1", cited: true, differentRecipient: true, wantCalls: 1, want: domain.GroupRelationNoResponse},
	} {
		t.Run(test.name, func(t *testing.T) {
			window := participationTestWindow()
			window.Interactions[0].Turns[0].Current = true
			window.Messages[2].Sender = "member_1"
			if test.otherSpeaker {
				window.Messages[2].Sender = "member_2"
				window.Messages[3].QQ.Replies = []string{"m3"}
			}
			if test.differentRecipient {
				window.Messages[0].Sender = "member_2"
			}
			if test.expired {
				window.RecentExpired, window.Interactions = window.Interactions, nil
			}
			wire := GroupParticipationWire{Addressee: test.addressee, TaskScope: "same_request", ResponseNeed: "needed",
				RecipientEvidence: "none", CandidateID: test.choice, Refs: []string{"m4"}, MessageState: "complete",
				Resolution: "unresolved", IncrementalValue: "none", AmbiguityPreference: "none", Control: "none"}
			if test.cited {
				wire.Refs = append(wire.Refs, "m1", "m2")
			}
			calls := 0
			answer, err := RunGroupParticipation(window, func(review bool) ([]byte, error) {
				calls++
				if review {
					wire.Addressee, wire.CandidateID = "nagi", "i1"
					if test.addressee != "nagi" {
						wire.RecipientEvidence = "turn"
					}
					wire.Refs = []string{"m4", "m1", "m2"}
				}
				return json.Marshal(wire)
			})
			if p := answer.GroupParticipation; err != nil || calls != test.wantCalls || p.Relation != test.want {
				t.Fatalf("got %+v, calls %d, err %v; want %s after %d calls", p, calls, err, test.want, test.wantCalls)
			}
		})
	}
}

func TestGroupParticipationReviewsUnsupportedGroupAddressWithoutAssumingBotIsRecipient(t *testing.T) {
	for _, test := range []struct {
		name, addressee, need, evidence, want string
	}{
		{"new request to the bot", "nagi", "needed", "self_address", domain.GroupRelationDirected},
		{"valid public help", "group", "open_help", "group_request", domain.GroupRelationOpen},
		{"unverified other does not become an established recipient", "other", "needed", "none", domain.GroupRelationNoResponse},
		{"question mentioned in conversation", "unknown", "none", "none", domain.GroupRelationNoResponse},
	} {
		t.Run(test.name, func(t *testing.T) {
			window := participationTestWindow()
			window.Interactions = nil
			wire := GroupParticipationWire{Addressee: "group", TaskScope: "new_request", ResponseNeed: "needed",
				RecipientEvidence: "none", CandidateID: "none", Refs: []string{"m4"}, MessageState: "complete",
				Resolution: "unresolved", IncrementalValue: "useful", AmbiguityPreference: "none", Control: "none"}
			calls := 0
			answer, err := RunGroupParticipation(window, func(review bool) ([]byte, error) {
				calls++
				if review {
					wire.Addressee, wire.ResponseNeed, wire.RecipientEvidence = test.addressee, test.need, test.evidence
				}
				return json.Marshal(wire)
			})
			if p := answer.GroupParticipation; err != nil || calls != 2 || p.Relation != test.want ||
				p.ReviewReason != "unsupported_group_address" {
				t.Fatalf("got %+v, calls %d, err %v; want %s", p, calls, err, test.want)
			}
		})
	}
}

func TestGroupParticipationConflictingHumanRecipientIsNotReplacedByEarlierBotTurn(t *testing.T) {
	window := participationTestWindow()
	window.Interactions[0].Turns[0].Current = true
	wire := GroupParticipationWire{Addressee: "other", TaskScope: "new_request", ResponseNeed: "needed",
		RecipientEvidence: "none", CandidateID: "i1", Refs: []string{"m4", "m1", "m2"}, MessageState: "complete",
		Resolution: "unresolved", IncrementalValue: "none", AmbiguityPreference: "none", Control: "none"}
	calls := 0
	answer, err := RunGroupParticipation(window, func(review bool) ([]byte, error) {
		calls++
		if review {
			wire.Addressee = "nagi"
		}
		return json.Marshal(wire)
	})
	if p := answer.GroupParticipation; err != nil || calls != 2 || p.Relation != domain.GroupRelationNoResponse || p.Addressee != "unknown" ||
		p.CandidateBound || p.HistoricalReplyID != 0 {
		t.Fatalf("got %+v, calls %d, err %v; prior turn is not current addressing", p, calls, err)
	}
}

func TestGroupParticipationReviewPreservesOpenGroupPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, need, resolution   string
		allow, silenced, limited bool
		want                     string
	}{
		{name: "needs a genuine open request", need: "needed", allow: true, want: domain.ReasonNoResponseNeeded},
		{name: "disabled proactive", need: "open_help", want: domain.ReasonProactiveDisabled},
		{name: "silenced speaker", need: "open_help", allow: true, silenced: true, want: domain.ReasonSilenced},
		{name: "proactive rate exceeded", need: "open_help", allow: true, limited: true, want: domain.ReasonRateLimited},
		{name: "wait for humans", need: "open_help", allow: true, want: domain.ReasonWaitHumanAnswer},
		{name: "answer already present", need: "open_help", resolution: "resolved", allow: true, want: domain.ReasonNoResponseNeeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := participationTestWindow()
			window.Interactions = nil
			wire := GroupParticipationWire{Addressee: "group", TaskScope: "new_request", ResponseNeed: "needed",
				RecipientEvidence: "none", CandidateID: "none", Refs: []string{"m4"}, MessageState: "complete",
				Resolution: "unresolved", IncrementalValue: "useful", AmbiguityPreference: "none", Control: "none"}
			answer, err := RunGroupParticipation(window, func(review bool) ([]byte, error) {
				if review {
					wire.RecipientEvidence, wire.ResponseNeed = "group_request", tc.need
					if tc.resolution == "resolved" {
						wire.Resolution, wire.Refs = tc.resolution, []string{"m4", "m3"}
					}
				}
				return json.Marshal(wire)
			})
			if err != nil {
				t.Fatal(err)
			}
			in := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "group", BotID: 9},
				Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased},
				Engine: domain.EngineConfig{AllowProactive: tc.allow}}
			in.Policy.ToolPermissions = map[string]bool{"qq.reply.current": true}
			if tc.limited {
				in.Policy.MaxRepliesPerHour = 1
				in.Activity = domain.BotActivity{Known: true, RepliesLastHour: 1}
			}
			got := domain.EvaluateHardRules(in, answer, domain.MetadataSignals{Silenced: tc.silenced})
			if got.ReasonCode != tc.want || got.Action == domain.DecisionReply {
				t.Fatalf("got %+v for %+v; want %s", got, answer.GroupParticipation, tc.want)
			}
		})
	}
}

func TestGroupParticipationVerifiesWhomQuotedRequestAddresses(t *testing.T) {
	for _, tc := range []struct {
		name, text, need, firstRole, reviewRole, redirect string
		citeRedirect, incomplete                          bool
		calls                                             int
		want                                              domain.Decision
		reason                                            string
	}{
		{name: "quoted acknowledgement does not need a reply", text: "收到，谢啦。", need: "none", firstRole: "direct_address", calls: 1, want: domain.DecisionSilent, reason: domain.ReasonNoResponseNeeded},
		{name: "review establishes the question is directed at the quoted bot", text: "我刚确认已经打开了，还能撤回吗？", need: "needed", firstRole: "uncertain", reviewRole: "direct_address", calls: 2, want: domain.DecisionReply, reason: domain.ReasonExplicitMention},
		{name: "confirmed request still waits for missing materials", text: "请帮我看看还能不能撤回，我马上发弹窗截图。", need: "needed", firstRole: "uncertain", reviewRole: "direct_address", incomplete: true, calls: 2, want: domain.DecisionDefer, reason: domain.ReasonWaitMerge},
		{name: "same quoted background serves a different listener", text: "客服小周，我引用这句给你看。发出去之后在哪里能查有没有被打开？", need: "needed", firstRole: "uncertain", reviewRole: "topic_reference", redirect: "m3", citeRedirect: true, calls: 2, want: domain.DecisionSilent, reason: domain.ReasonFocusOther},
		{name: "bare claims of redirect stay uncertain", text: "我这边已经打开了，之前发的还能收回来吗？", need: "needed", firstRole: "uncertain", reviewRole: "topic_reference", redirect: "m3", calls: 2, want: domain.DecisionSilent, reason: domain.ReasonParticipationUncertain},
		{name: "unclear quotation is not resolved by agreement on a bare label", text: "这事应该问问，可能还能收回来？", need: "needed", firstRole: "uncertain", reviewRole: "uncertain", calls: 2, want: domain.DecisionSilent, reason: domain.ReasonParticipationUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := participationTestWindow()
			window.Messages[0].Text = "帮我确认发送的电子贺卡能否撤回。"
			window.Messages[1].Text = "需要先知道它是不是已经被打开。"
			window.Messages[2].Text = "我是这家电子贺卡平台的客服。"
			window.Messages[3].Text = tc.text
			window.Messages[3].QQ.Replies = []string{"m2"}
			wire := GroupParticipationWire{Addressee: "other", QuoteRole: tc.firstRole, RedirectRef: "none",
				TaskScope: "same_request", ResponseNeed: tc.need, RecipientEvidence: "none", CandidateID: "none",
				Refs: []string{"m4", "m2"}, MessageState: "complete", Resolution: "unresolved",
				IncrementalValue: "useful", AmbiguityPreference: "none", Control: "none"}
			if tc.incomplete {
				wire.MessageState = domain.MessageStateIncomplete
			}
			calls := 0
			answer, err := RunGroupParticipation(window, func(review bool) ([]byte, error) {
				calls++
				if review {
					wire.QuoteRole = tc.reviewRole
					if tc.redirect != "" {
						wire.RedirectRef = tc.redirect
					}
					if tc.citeRedirect {
						wire.Refs = append(wire.Refs, tc.redirect)
					}
				}
				return json.Marshal(wire)
			})
			if err != nil {
				t.Fatal(err)
			}
			input := domain.Input{GroupParticipation: true,
				Task:   domain.Task{Kind: "group", BotID: 9, Segments: []ob.Segment{ob.Reply(102)}},
				Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased},
				Recent: []domain.Message{{MessageID: 102, SenderID: 9}},
			}
			got := domain.EvaluateHardRules(input, answer, domain.MetadataSignals{})
			if calls != tc.calls || got.Action != tc.want || got.ReasonCode != tc.reason {
				t.Fatalf("got %+v, calls %d, classification %+v", got, calls, answer.GroupParticipation)
			}
		})
	}
}

func TestGroupParticipationUnaddressedActiveTurn(t *testing.T) {
	for _, tc := range []struct {
		name, scope, reviewNeed string
		reviewOther             bool
		mutate                  func(*RelationShadowInput)
		noHistory               bool
		want                    domain.Decision
		bound                   bool
	}{
		{name: "new topic without repeated address", scope: "new_request", reviewNeed: "needed", want: domain.DecisionReply},
		{name: "same question binds the verified turn", scope: "same_request", reviewNeed: "needed", want: domain.DecisionReply, bound: true},
		{name: "acknowledgment does not reply or close", scope: "same_request", reviewNeed: "none", want: domain.DecisionSilent},
		{name: "intervening member blocks inference", scope: "new_request", reviewNeed: "needed", want: domain.DecisionSilent, mutate: func(w *RelationShadowInput) { w.Messages[2].Sender = "member_2" }},
		{name: "natural address to another person without QQ metadata stays silent", scope: "new_request", reviewNeed: "needed", reviewOther: true, want: domain.DecisionSilent, mutate: func(w *RelationShadowInput) {
			w.Messages[3].Text = "老周，你周末有空吗？"
		}},
		{name: "other member quote wins", scope: "new_request", reviewNeed: "needed", want: domain.DecisionSilent, mutate: func(w *RelationShadowInput) {
			w.Messages[2].Sender = "member_2"
			w.Messages[3].QQ.Replies = []string{"m3"}
		}},
		{name: "expired turn cannot prove recipient", scope: "new_request", reviewNeed: "needed", want: domain.DecisionSilent, mutate: func(w *RelationShadowInput) { w.RecentExpired, w.Interactions = w.Interactions, nil }},
		{name: "different sender cannot reuse receipt", scope: "new_request", reviewNeed: "needed", want: domain.DecisionSilent, mutate: func(w *RelationShadowInput) { w.Messages[0].Sender = "member_2" }},
		{name: "multiple candidates do not pick a recipient", scope: "new_request", reviewNeed: "needed", want: domain.DecisionSilent, mutate: func(w *RelationShadowInput) {
			w.Interactions = append(w.Interactions, RelationShadowInteraction{ID: "i2"})
		}},
		{name: "history permission still applies", scope: "new_request", reviewNeed: "needed", noHistory: true, want: domain.DecisionSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := participationTestWindow()
			window.Messages[2].Sender = "member_1"
			window.Messages[3].Text = "那你记得我平时爱喝什么吗？"
			window.Interactions[0].Turns[0].Current = true
			if tc.mutate != nil {
				tc.mutate(&window)
			}
			wire := GroupParticipationWire{Addressee: "other", TaskScope: tc.scope, ResponseNeed: "none",
				RecipientEvidence: "none", CandidateID: "i1", Refs: []string{"m4"}, MessageState: "complete",
				Resolution: "unresolved", IncrementalValue: "none", AmbiguityPreference: "none", Control: "none"}
			answer, err := RunGroupParticipation(window, func(review bool) ([]byte, error) {
				if review {
					wire.ResponseNeed = tc.reviewNeed
					if !tc.reviewOther {
						wire.Addressee = "unknown"
					} else {
						wire.RecipientEvidence = "turn"
					}
				}
				return json.Marshal(wire)
			})
			if err != nil {
				t.Fatal(err)
			}
			input := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "group", BotID: 9},
				Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: !tc.noHistory, ReplyMode: scope.ModeIntentBased}}
			rule := domain.EvaluateHardRules(input, answer, domain.MetadataSignals{})
			p := answer.GroupParticipation
			if rule.Action != tc.want || p.CandidateBound != tc.bound || p.Closure != nil {
				t.Fatalf("got rule %+v, participation %+v; want action %s, bound %t, no closure", rule, p, tc.want, tc.bound)
			}
			if tc.want == domain.DecisionReply && (p.Addressee != "nagi" || p.ReviewOutcome != "accepted" || p.Correction != "active_turn_address") {
				t.Fatalf("expected reviewed server-backed addressing, got %+v", p)
			}
		})
	}
}

func TestGroupParticipationReviewsInterleavedTurn(t *testing.T) {
	for _, tc := range []struct {
		name, text, addressee, need, evidence, scope string
		firstAddressee, firstNeed, firstEvidence     string
		competing, noHistory                         bool
		want                                         domain.Decision
		wantBound                                    bool
	}{
		{name: "unrelated interjection does not break a confirmed follow-up", text: "那里面有哪些资源？", addressee: "nagi", need: "needed", scope: "same_request", want: domain.DecisionReply, wantBound: true},
		{name: "independent review permits a new topic without old task binding", text: "对了，你还知道什么策略游戏？", addressee: "nagi", need: "needed", scope: "new_request", want: domain.DecisionReply},
		{name: "interleaved new topic still needs history permission", text: "对了，你还知道什么策略游戏？", addressee: "nagi", need: "needed", scope: "new_request", noHistory: true, want: domain.DecisionSilent},
		{name: "competing cited listener prevents turn inference", text: "你说的那个是什么？", addressee: "nagi", need: "needed", scope: "same_request", competing: true, want: domain.DecisionSilent},
		{name: "natural human redirect needs no native mention or ref to block fallback", text: "老周，你说的是什么？", addressee: "other", need: "needed", scope: "same_request", want: domain.DecisionSilent},
		{name: "unsupported first-pass other does not block a reviewed bot addressee", text: "老周，你知道这事吗？", addressee: "nagi", need: "needed", scope: "same_request", firstAddressee: "other", want: domain.DecisionReply, wantBound: true},
		{name: "unsupported review other follows the unique delivered turn", text: "那里面有哪些资源？", addressee: "other", need: "needed", evidence: "none", scope: "same_request", firstAddressee: "other", firstNeed: "none", firstEvidence: "none", want: domain.DecisionReply, wantBound: true},
		{name: "ambiguous listener does not gain a reply from proximity", text: "是这样吗？", addressee: "unknown", need: "needed", scope: "same_request", want: domain.DecisionSilent},
		{name: "both passes can choose silence without ending the turn", text: "嗯嗯。", addressee: "nagi", need: "none", scope: "same_request", want: domain.DecisionSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := participationTestWindow()
			window.Messages[2].Text = "哈哈"
			window.Messages[3].Text = tc.text
			window.Interactions[0].Turns[0].Current = true
			firstNeed, firstEvidence := "needed", "turn"
			if tc.firstNeed != "" {
				firstNeed = tc.firstNeed
			}
			if tc.firstEvidence != "" {
				firstEvidence = tc.firstEvidence
			}
			wire := GroupParticipationWire{Addressee: "nagi", TaskScope: tc.scope, ResponseNeed: firstNeed,
				RecipientEvidence: firstEvidence, CandidateID: "i1", Refs: []string{"m4", "m1", "m2"}, MessageState: "complete",
				Resolution: "unresolved", IncrementalValue: "useful", AmbiguityPreference: "none", Control: "none"}
			if tc.firstAddressee != "" {
				wire.Addressee = tc.firstAddressee
			}
			if tc.need == "none" {
				wire.ResponseNeed = "none"
			}
			calls := 0
			answer, err := RunGroupParticipation(window, func(review bool) ([]byte, error) {
				calls++
				if review {
					wire.Addressee, wire.ResponseNeed = tc.addressee, tc.need
					if tc.evidence != "" {
						wire.RecipientEvidence = tc.evidence
					}
					if tc.competing {
						wire.Refs = append(wire.Refs, "m3")
					}
				}
				return json.Marshal(wire)
			})
			if err != nil || calls != 2 {
				t.Fatalf("expected independent review, calls %d, err %v", calls, err)
			}
			input := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "group", BotID: 9},
				Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: !tc.noHistory, ReplyMode: scope.ModeIntentBased}}
			rule := domain.EvaluateHardRules(input, answer, domain.MetadataSignals{})
			p := answer.GroupParticipation
			if rule.Action != tc.want || p.CandidateBound != tc.wantBound || p.Closure != nil {
				t.Fatalf("got rule %+v, participation %+v; want %s, bound %t, no closure", rule, p, tc.want, tc.wantBound)
			}
			if tc.want == domain.DecisionReply && p.ReviewOutcome != "accepted" {
				t.Fatalf("reply bypassed independent review: %+v", p)
			}
		})
	}
}

func TestGroupParticipationVerifiedOtherBlocksTurnCorrection(t *testing.T) {
	window := participationTestWindow()
	window.Messages[2].Text = "哈哈"
	window.Messages[3].Text = "你知道这事吗？"
	window.Interactions[0].Turns[0].Current = true
	first := &domain.GroupParticipationResult{Status: "complete", Relation: domain.GroupRelationOther,
		Addressee: "other", ResponseNeed: "needed", RecipientEvidence: "turn", MessageState: "complete"}
	raw, err := json.Marshal(GroupParticipationWire{Addressee: "nagi", TaskScope: "same_request", ResponseNeed: "needed",
		RecipientEvidence: "turn", CandidateID: "i1", Refs: []string{"m4", "m1", "m2"}, MessageState: "complete",
		Resolution: "unresolved", IncrementalValue: "useful", AmbiguityPreference: "none", Control: "none"})
	if err != nil {
		t.Fatal(err)
	}
	answer := parseGroupParticipation(window, raw, first)
	input := domain.Input{GroupParticipation: true, Task: domain.Task{Kind: "group", BotID: 9},
		Policy: scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true, ReplyMode: scope.ModeIntentBased}}
	rule := domain.EvaluateHardRules(input, answer, domain.MetadataSignals{})
	if rule.Action != domain.DecisionSilent || answer.GroupParticipation.CandidateBound {
		t.Fatalf("verified other recipient should stay silent, got rule %+v, participation %+v", rule, answer.GroupParticipation)
	}
}
