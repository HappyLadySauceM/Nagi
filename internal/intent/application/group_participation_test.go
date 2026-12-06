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
	main := participationTestResponse(t, "unknown", "none", "none", []string{"m4"})
	open := participationTestResponse(t, "open_group", "none", "none", []string{"m4"})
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
			var calls []bool
			got, err := RunGroupParticipation(in, func(review bool) ([]byte, error) {
				calls = append(calls, review)
				if !review {
					return tc.main, nil
				}
				if !tc.review {
					return nil, ErrGroupParticipationReviewUnavailable
				}
				return open, nil
			})
			if err != nil || !slices.Equal(calls, tc.want) || got.Available != (tc.review || tc.name == "valid open stays single") {
				t.Fatalf("calls=%v available=%t err=%v", calls, got.Available, err)
			}
		})
	}
}

func TestGroupParticipationReviewTimeoutPreservesAmbiguity(t *testing.T) {
	in := participationTestWindow()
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
