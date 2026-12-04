package application

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

const shadowModelContinueJSON = `{"relation":"continue","interaction_id":"i2","anchor_id":"","refs":["m7","m2"],"speech_act":"question","topic_relation":"same_topic","message_state":"complete","response_need":"required","support":"positive"}`

func TestRelationShadowModelRelations(t *testing.T) {
	for _, tc := range []struct {
		name, relation, interaction, anchor, act, topic, need, support string
		refs                                                           []string
		recipient, status, resolution                                  string
		wantExpected                                                   *bool
		single, userReference                                          bool
	}{
		{name: "single topic", relation: "continue", interaction: "i2", act: "question", topic: "same_topic", need: "required", support: "positive", refs: []string{"m7", "m2"}, recipient: "agent", status: "BOUND", resolution: "bound", wantExpected: shadowExpected(true), single: true},
		{name: "interleaved topics select older interaction", relation: "continue", interaction: "i2", act: "question", topic: "same_topic", need: "required", support: "positive", refs: []string{"m7", "m2"}, recipient: "agent", status: "BOUND", resolution: "bound", wantExpected: shadowExpected(true)},
		{name: "new topic statement needs no reply", relation: "new_topic", interaction: "i1", act: "statement", topic: "new_topic", need: "none", support: "positive", refs: []string{"m7", "m6"}, recipient: "agent", status: "BOUND", resolution: "bound", wantExpected: shadowExpected(false)},
		{name: "human addressee needs a reply", relation: "switch_recipient", anchor: "m3", act: "question", topic: "same_topic", need: "required", support: "positive", refs: []string{"m7", "m3"}, recipient: "member_2", status: "BOUND", resolution: "bound", wantExpected: shadowExpected(true)},
		{name: "unrelated no invite despite nearby replies", relation: "unrelated", act: "statement", topic: "unrelated", need: "none", support: "negative", refs: []string{"m7"}, status: "NO_SUPPORT", resolution: "no_recipient", wantExpected: shadowExpected(false)},
		{name: "user reference alone cannot bind", relation: "new_topic", act: "question", topic: "new_topic", need: "required", support: "positive", refs: []string{"m7"}, status: "UNCERTAIN", resolution: "insufficient_evidence", wantExpected: shadowExpected(true), userReference: true},
		{name: "negative support disables otherwise bindable selection", relation: "continue", interaction: "i2", act: "question", topic: "same_topic", need: "required", support: "negative", refs: []string{"m7", "m2"}, status: "NO_SUPPORT", resolution: "no_recipient", wantExpected: shadowExpected(true)},
		{name: "uncertain support preserves abstention", relation: "continue", interaction: "i2", act: "question", topic: "same_topic", need: "unknown", support: "uncertain", refs: []string{"m7", "m2"}, status: "UNCERTAIN", resolution: "no_recipient"},
		{name: "switch to bot contradicts relation", relation: "switch_recipient", interaction: "i2", act: "question", topic: "same_topic", need: "unknown", support: "positive", refs: []string{"m7", "m2"}, status: "UNCERTAIN", resolution: "conflicting_evidence"},
		{name: "continue with human contradicts relation", relation: "continue", anchor: "m3", act: "question", topic: "same_topic", need: "optional", support: "positive", refs: []string{"m7", "m3"}, status: "UNCERTAIN", resolution: "conflicting_evidence", wantExpected: shadowExpected(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, active := shadowInputFixture()
			if tc.userReference {
				in.Task.Segments = []ob.Segment{ob.Text("刚才说到小明了，你们知道怎么回事吗？")}
			}
			window, err := BuildRelationShadowInput(in, active)
			if err != nil {
				t.Fatal(err)
			}
			if tc.single {
				window.Messages = []RelationShadowMessage{window.Messages[0], window.Messages[1], window.Messages[6]}
				window.Interactions = window.Interactions[1:]
			}
			if tc.anchor == "m3" {
				window.Messages[len(window.Messages)-1].QQ.Replies = []string{"m3"}
			}
			raw, err := json.Marshal(map[string]any{
				"relation": tc.relation, "interaction_id": tc.interaction, "anchor_id": tc.anchor, "refs": tc.refs,
				"speech_act": tc.act, "topic_relation": tc.topic, "message_state": "complete", "response_need": tc.need, "support": tc.support,
			})
			if err != nil {
				t.Fatal(err)
			}
			got := RunRelationShadowModel(context.Background(), window, func(context.Context, RelationShadowModelRequest) ([]byte, error) { return raw, nil })
			if got.Status != tc.status || got.Resolution.Status != tc.resolution || got.Resolution.Recipient != tc.recipient || got.Candidate == nil || got.Candidate.Relation != tc.relation {
				t.Fatalf("got %+v, want status %s, resolution %s, recipient %q", got, tc.status, tc.resolution, tc.recipient)
			}
			if (got.ResponseExpected == nil) != (tc.wantExpected == nil) || got.ResponseExpected != nil && *got.ResponseExpected != *tc.wantExpected {
				t.Fatalf("response expectation: %+v, want %+v", got.ResponseExpected, tc.wantExpected)
			}
		})
	}
}

func TestRelationShadowModelProtocolAddressee(t *testing.T) {
	for _, tc := range []struct {
		name          string
		segments      []ob.Segment
		missingSender bool
		resolution    string
		want          *ProtocolAddressee
	}{
		{name: "human quote contradicts model", segments: []ob.Segment{ob.Reply(103)}, resolution: "insufficient_evidence", want: &ProtocolAddressee{"member_2", "reply", []string{"m7", "m3"}}},
		{name: "human at contradicts model", segments: []ob.Segment{ob.At(20)}, resolution: "conflicting_evidence", want: &ProtocolAddressee{"member_2", "at", []string{"m7"}}},
		{name: "agreeing at and reply", segments: []ob.Segment{ob.At(20), ob.Reply(103)}, resolution: "insufficient_evidence", want: &ProtocolAddressee{"member_2", "reply", []string{"m7", "m3"}}},
		{name: "two competing ats", segments: []ob.Segment{ob.At(20), ob.At(30)}, resolution: "conflicting_evidence"},
		{name: "reply with different at", segments: []ob.Segment{ob.Reply(103), ob.At(30)}, resolution: "conflicting_evidence"},
		{name: "two distinct quotes to the bot", segments: []ob.Segment{ob.Reply(102), ob.Reply(106)}, resolution: "bound"},
		{name: "person mentioned in text", segments: []ob.Segment{ob.Text("小明之前也问过这个问题。")}, resolution: "bound"},
		{name: "missing quote with at", segments: []ob.Segment{ob.Reply(999), ob.At(20)}, resolution: "insufficient_evidence"},
		{name: "missing quote sender", segments: []ob.Segment{ob.Reply(103)}, missingSender: true, resolution: "insufficient_evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, active := shadowInputFixture()
			in.Task.Segments = tc.segments
			if tc.missingSender {
				in.Recent[2].SenderID = 0
			}
			window, err := BuildRelationShadowInput(in, active)
			if err != nil {
				t.Fatal(err)
			}
			raw := strings.Replace(shadowModelContinueJSON, `"m7"`, `"`+window.TriggerID+`"`, 1)
			got := RunRelationShadowModel(context.Background(), window, func(context.Context, RelationShadowModelRequest) ([]byte, error) { return []byte(raw), nil })
			if got.Resolution.Status != tc.resolution || !reflect.DeepEqual(got.ProtocolAddressee, tc.want) || got.ResponseExpected == nil || !*got.ResponseExpected {
				t.Fatalf("got resolution %+v, protocol %+v, response expected %v", got.Resolution, got.ProtocolAddressee, got.ResponseExpected)
			}
		})
	}
}

func TestRelationShadowModelTurnBinding(t *testing.T) {
	for _, tc := range []struct {
		name, resolution, source, reply string
		refs                            []string
		segments                        []ob.Segment
		wrongOwner                      bool
		protocolSource                  string
	}{
		{name: "same interaction selects older quote", refs: []string{"m7", "m1", "m2"}, segments: []ob.Segment{ob.Reply(102)}, resolution: "bound", source: "m1", reply: "m2", protocolSource: "reply"},
		{name: "older source is legitimate context", refs: []string{"m7", "m1", "m5", "m6"}, resolution: "bound", source: "m5", reply: "m6"},
		{name: "two replies compete even with a quote", refs: []string{"m7", "m1", "m2", "m5", "m6"}, segments: []ob.Segment{ob.Reply(102)}, resolution: "conflicting_evidence", protocolSource: "reply"},
		{name: "two quotes to the same bot leave a speaker only", refs: []string{"m7", "m1", "m2"}, segments: []ob.Segment{ob.Reply(102), ob.Reply(106)}, resolution: "bound"},
		{name: "unpaired source and reply only identify speaker", refs: []string{"m7", "m1", "m6"}, resolution: "bound"},
		{name: "reply alone preserves recipient", refs: []string{"m7", "m2"}, resolution: "bound"},
		{name: "source and mention alone cannot prove turn", refs: []string{"m7", "m1"}, segments: []ob.Segment{ob.At(1)}, resolution: "insufficient_evidence", protocolSource: "at"},
		{name: "fabricated source", refs: []string{"m7", "m99", "m2"}, resolution: "no_recipient"},
		{name: "candidate owned by another member", refs: []string{"m7", "m1", "m2"}, wrongOwner: true, resolution: "no_recipient"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, active := shadowInputFixture()
			in.Task.Segments = tc.segments
			older, newer := active[1], active[0]
			older.LastActivityAt = newer.LastActivityAt
			older.CompletedTurns = append(older.CompletedTurns, newer.CompletedTurns...)
			if tc.wrongOwner {
				older.OwnerSenderID = 20
			}
			active[0] = older
			window, err := BuildRelationShadowInput(in, active[:1])
			if err != nil {
				t.Fatal(err)
			}
			if tc.wrongOwner && len(window.Interactions) != 0 || !tc.wrongOwner && (len(window.Interactions) != 1 || len(window.Interactions[0].Turns) != 2) {
				t.Fatalf("unexpected candidates: %+v", window.Interactions)
			}
			refs, err := json.Marshal(tc.refs)
			if err != nil {
				t.Fatal(err)
			}
			raw := strings.Replace(shadowModelContinueJSON, `"i2"`, `"i1"`, 1)
			raw = strings.Replace(raw, `["m7","m2"]`, string(refs), 1)
			got := RunRelationShadowModel(context.Background(), window, func(context.Context, RelationShadowModelRequest) ([]byte, error) { return []byte(raw), nil })
			var wantBinding *RelationShadowTurnBinding
			if tc.reply != "" {
				wantBinding = &RelationShadowTurnBinding{InteractionID: "i1", RelationShadowTurn: RelationShadowTurn{SourceID: tc.source, ReplyID: tc.reply}}
			}
			if got.Resolution.Status != tc.resolution || (got.Resolution.Recipient == "agent") != (tc.resolution == "bound") || !reflect.DeepEqual(got.TurnBinding, wantBinding) {
				t.Fatalf("resolution %+v, binding %+v, want %s and %+v", got.Resolution, got.TurnBinding, tc.resolution, wantBinding)
			}
			if tc.protocolSource != "" && (got.ProtocolAddressee == nil || got.ProtocolAddressee.Recipient != "agent" || got.ProtocolAddressee.Source != tc.protocolSource) {
				t.Fatalf("independent protocol evidence lost: %+v", got)
			}
			if tc.resolution == "no_recipient" {
				if got.Status != "INVALID" || got.Candidate != nil {
					t.Fatalf("invalid candidate accepted: %+v", got)
				}
			} else if got.Candidate == nil || got.Candidate.SpeechAct != "question" || got.Candidate.TopicRelation != "same_topic" || got.ResponseExpected == nil || !*got.ResponseExpected {
				t.Fatalf("independent semantics lost: %+v", got)
			}
		})
	}
}

func shadowExpected(value bool) *bool { return &value }

func TestRelationShadowModelStrictOutput(t *testing.T) {
	in, active := shadowInputFixture()
	window, err := BuildRelationShadowInput(in, active)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, response string }{
		{"unknown field", strings.Replace(shadowModelContinueJSON, `{`, `{"recipient":"agent",`, 1)},
		{"case alias", strings.Replace(shadowModelContinueJSON, `"relation"`, `"RELATION"`, 1)},
		{"duplicate key", strings.Replace(shadowModelContinueJSON, `{`, `{"relation":"continue",`, 1)},
		{"trailing object", shadowModelContinueJSON + ` {}`},
		{"missing field", strings.Replace(shadowModelContinueJSON, `"anchor_id":"",`, ``, 1)},
		{"bad enum", strings.Replace(shadowModelContinueJSON, `"question"`, `"ask"`, 1)},
		{"null ref", strings.Replace(shadowModelContinueJSON, `"m2"`, `null`, 1)},
		{"non-string field", strings.Replace(shadowModelContinueJSON, `"i2"`, `3`, 1)},
		{"fabricated ref", strings.Replace(shadowModelContinueJSON, `"m2"`, `"m99"`, 1)},
		{"duplicate ref", strings.Replace(shadowModelContinueJSON, `"m2"`, `"m7"`, 1)},
		{"fabricated interaction", strings.Replace(shadowModelContinueJSON, `"i2"`, `"i99"`, 1)},
		{"no trigger ref", strings.Replace(shadowModelContinueJSON, `"m7",`, ``, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RunRelationShadowModel(context.Background(), window, func(context.Context, RelationShadowModelRequest) ([]byte, error) { return []byte(tc.response), nil })
			if got.Status != "INVALID" || got.Resolution.Recipient != "" || got.Candidate != nil || got.ResponseExpected != nil {
				t.Fatalf("invalid candidate leaked: %+v", got)
			}
		})
	}
}

func TestRelationShadowModelPromptAndAbstentions(t *testing.T) {
	in, active := shadowInputFixture()
	window, err := BuildRelationShadowInput(in, active)
	if err != nil {
		t.Fatal(err)
	}
	window.Messages[0], window.Messages[1] = window.Messages[1], window.Messages[0]
	calls := 0
	call := func(ctx context.Context, req RelationShadowModelRequest) ([]byte, error) {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("adapter did not receive deadline")
		}
		var prompted RelationShadowInput
		if err := json.Unmarshal([]byte(req.UserPrompt), &prompted); err != nil || prompted.Messages[0].ID != "m1" || prompted.Messages[1].ID != "m2" || prompted.TriggerID != window.TriggerID {
			t.Fatalf("bad chronological prompt: %s (%v)", req.UserPrompt, err)
		}
		if !strings.Contains(req.SystemPrompt, "Nearby bot speech") || !json.Valid(req.ResponseSchema) || !strings.Contains(string(req.ResponseSchema), `"additionalProperties":false`) {
			t.Fatalf("bad model request: %+v", req)
		}
		return []byte(shadowModelContinueJSON), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got := RunRelationShadowModel(ctx, window, call)
	if got.Status != "BOUND" || calls != 1 || window.Messages[0].ID != "m2" {
		t.Fatalf("calls = %d, status = %s, input first = %s", calls, got.Status, window.Messages[0].ID)
	}

	expired, closeExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer closeExpired()
	for _, tc := range []struct {
		name, want string
		ctx        context.Context
		adapter    RelationShadowModelCaller
	}{
		{"no adapter", "MISSING", ctx, nil},
		{"empty body", "MISSING", ctx, func(context.Context, RelationShadowModelRequest) ([]byte, error) { return []byte(" \n"), nil }},
		{"context already expired", "TIMEOUT", expired, call},
		{"deadline error discards body", "TIMEOUT", ctx, func(context.Context, RelationShadowModelRequest) ([]byte, error) {
			return []byte(shadowModelContinueJSON), context.DeadlineExceeded
		}},
		{"cancel discards body", "CANCELED", ctx, func(context.Context, RelationShadowModelRequest) ([]byte, error) {
			return []byte(shadowModelContinueJSON), context.Canceled
		}},
		{"other failure discards body", "ERROR", ctx, func(context.Context, RelationShadowModelRequest) ([]byte, error) {
			return []byte(shadowModelContinueJSON), errors.New("adapter error")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RunRelationShadowModel(tc.ctx, window, tc.adapter)
			if got.Status != tc.want || got.Resolution.Recipient != "" || got.Candidate != nil || got.ResponseExpected != nil {
				t.Fatalf("got %+v, want abstention %s", got, tc.want)
			}
		})
	}
	if calls != 1 {
		t.Fatalf("expired context reached adapter: calls=%d", calls)
	}
}
