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
					wire.Refs = append(wire.Refs, "m1", "m2")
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
				wire.Refs = append(wire.Refs, "m1", "m2")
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
