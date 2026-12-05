package application

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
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
		{"same text after the human reply", "directed_to_nagi", "none", "none", []string{"m4", "m3"}, false, false, "", ""},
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
	raw, err := json.Marshal(GroupParticipationWire{Relation: relation, CandidateID: candidate, AmbiguityPreference: preference, Refs: refs,
		MessageState: "complete", Resolution: "unresolved", IncrementalValue: "useful", Control: "none"})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
