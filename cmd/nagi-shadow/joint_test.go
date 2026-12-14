package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/intent/application"
)

func TestJointSyntheticCrossTopic(t *testing.T) {
	inputs, err := jointFixtures.ReadFile(jointFixture + "inputs.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	deliveries, err := jointFixtures.ReadFile(jointFixture + "synthetic-turns.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for i, test := range []struct{ recipient, relation, anchor, action string }{{"agent", "new_topic", "m2", "reply"}, {"member_2", "switch_recipient", "m3", "silent"}} {
		var c jointCase
		var turns jointTurns
		if err := jointDecode(jointLines(inputs)[8+i], &c); err != nil {
			t.Fatal(err)
		}
		if err := jointDecode(jointLines(deliveries)[8+i], &turns); err != nil {
			t.Fatal(err)
		}
		projected, err := jointProject(c, turns)
		if err != nil {
			t.Fatal(err)
		}
		if len(c.State.LegacyCandidates) != 0 || len(projected.Interactions) != 1 || projected.Interactions[0].Turns[0].ReplyID != "m2" {
			t.Fatalf("ordinary reply not projected: %+v", projected.Interactions)
		}
		result := application.RunRelationShadowModel(context.Background(), projected, func(_ context.Context, req application.RelationShadowModelRequest) ([]byte, error) {
			if bytes.Contains([]byte(req.UserPrompt), []byte("synthetic")) {
				t.Fatal("sent fixture metadata")
			}
			return fmt.Appendf(nil, `{"relation":%q,"interaction_id":"","anchor_id":%q,"refs":["m4",%q],"speech_act":"question","topic_relation":"new_topic","message_state":"complete","response_need":"required","support":"positive"}`, test.relation, test.anchor, test.anchor), nil
		})
		action := jointAction(result)
		if result.Status != "BOUND" || result.Resolution.Recipient != test.recipient || action == nil || *action != test.action {
			t.Fatalf("unexpected result %+v action %v", result, action)
		}
		c.State.Messages[0].Bot = nil
		if _, err := jointProject(c, turns); err == nil {
			t.Fatal("missing bot field accepted")
		}
	}
}

func TestJointReplayArchivedSyn02Selection(t *testing.T) {
	const id = "syn-02"
	archive, err := os.ReadFile("../../testdata/interaction-systemone-relation-pilot/results.jsonl")
	if err != nil || jointSHA(archive) != "5eba92142c32086b2ba89aceba591ba86ba40cfa575fc721e6a5161298be5acf" {
		t.Fatalf("archived categorical results mismatch: %v", err)
	}
	var archived struct {
		ID, Choice, Status string
		SelectedOption     application.RelationShadowSelection  `json:"selected_option"`
		Resolution         application.RelationShadowResolution `json:"resolution"`
	}
	if err := json.Unmarshal(jointLines(archive)[2], &archived); err != nil || archived.ID != id || archived.Status != "valid" || archived.Choice != "turn_m2" {
		t.Fatalf("wrong archived selection: %+v, %v", archived, err)
	}
	var input jointCase
	var turns jointTurns
	var label jointGold
	for name, dst := range map[string]any{"inputs.jsonl": &input, "synthetic-turns.jsonl": &turns, "gold.jsonl": &label} {
		data, err := jointFixtures.ReadFile(jointFixture + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := jointDecode(jointLines(data)[1], dst); err != nil {
			t.Fatal(err)
		}
	}
	in, err := jointProject(input, turns)
	if err != nil || input.ID != id || label.ID != id {
		t.Fatalf("wrong replay fixture: %v", err)
	}
	resolved := application.ResolveRelationShadow(in, archived.SelectedOption)
	if resolved != archived.Resolution || resolved.Recipient != "" || resolved.Status == "bound" {
		t.Fatalf("archived selection bound or changed resolution: %+v", resolved)
	}
	response, err := json.Marshal(struct {
		application.RelationShadowModelCandidate
		AnchorID string `json:"anchor_id"`
	}{application.RelationShadowModelCandidate{RelationShadowSelection: archived.SelectedOption, SpeechAct: "unknown", TopicRelation: "unknown", MessageState: "unknown", ResponseNeed: "unknown", Support: "positive"}, ""})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		want string
		err  error
	}{{"UNCERTAIN", nil}, {"TIMEOUT", context.DeadlineExceeded}} {
		t.Run(tc.want, func(t *testing.T) {
			result := application.RunRelationShadowModel(context.Background(), in, func(context.Context, application.RelationShadowModelRequest) ([]byte, error) {
				return response, tc.err
			})
			action := jointAction(result)
			if result.Status != tc.want || result.Resolution.Recipient != "" || result.ResponseExpected != nil || action != nil {
				t.Fatalf("unexpected shadow decision: %+v, action %v", result, action)
			}
			p := result.ProtocolAddressee
			if tc.err == nil {
				if result.Resolution != resolved || p == nil || p.Recipient != "member_2" || p.Source != "reply" || !slices.Equal(p.Refs, []string{"m4", "m3"}) {
					t.Fatalf("archived selection lost its QQ evidence: %+v, protocol %+v", result.Resolution, p)
				}
			} else if p != nil || result.Candidate != nil {
				t.Fatalf("timeout produced evidence or a candidate: %+v", result)
			}
			summary := summarizeJoint([]jointPrepared{{in: in, label: label}}, []jointRow{{ModelResult: result, ShadowAction: action}})
			metrics := summary["metrics"].(map[string]int)
			if summary["rows"] != 1 || metrics["recipient_correct"] != 0 || metrics["action_correct"] != 0 || metrics["strict_correct"] != 0 {
				t.Fatalf("replay changed the denominator or credited an unbound decision: %v", summary)
			}
		})
	}
}

func TestJointScoresVerifiedTurnBinding(t *testing.T) {
	in := application.RelationShadowInput{
		SelfSender: "agent", TriggerID: "m5",
		Messages: []application.RelationShadowMessage{
			{ID: "m1", Sender: "member_1"}, {ID: "m2", Sender: "agent"},
			{ID: "m3", Sender: "member_1"}, {ID: "m4", Sender: "agent"},
			{ID: "m5", Sender: "member_1", QQ: application.RelationShadowQQFacts{Mentions: []string{"agent"}}},
		},
		Interactions: []application.RelationShadowInteraction{{ID: "i1", Turns: []application.RelationShadowTurn{
			{SourceID: "m1", ReplyID: "m2"}, {SourceID: "m3", ReplyID: "m4"},
		}}},
	}
	prepared := []jointPrepared{{in: in, label: jointGold{Arm: "agent", Recipient: "agent", Relation: "continue", Topic: "same_topic", Anchor: "m2", Action: "reply"}}}
	for _, tc := range []struct {
		name, refs                         string
		wantRecipient, wantAnchorAndStrict int
	}{
		{"paired", `["m5","m2","m1"]`, 1, 1},
		{"speaker only", `["m5","m2"]`, 1, 0},
		{"competing pairs", `["m5","m2","m1","m4","m3"]`, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := application.RunRelationShadowModel(context.Background(), in, func(context.Context, application.RelationShadowModelRequest) ([]byte, error) {
				return fmt.Appendf(nil, `{"relation":"continue","interaction_id":"i1","anchor_id":"","refs":%s,"speech_act":"question","topic_relation":"same_topic","message_state":"complete","response_need":"required","support":"positive"}`, tc.refs), nil
			})
			metrics := summarizeJoint(prepared, []jointRow{{ModelResult: result, ShadowAction: jointAction(result)}})["metrics"].(map[string]int)
			if metrics["recipient_correct"] != tc.wantRecipient || metrics["anchor_correct"] != tc.wantAnchorAndStrict || metrics["strict_correct"] != tc.wantAnchorAndStrict {
				t.Fatalf("unexpected score: %v", metrics)
			}
		})
	}
}

func TestJointRejectsShortModelEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.txt")
	if err := os.WriteFile(path, []byte("x\nhttp://example.invalid\nplaceholder\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadJointHTTP(context.Background(), path); err == nil {
		t.Fatal("invalid model entry accepted")
	}
}

func TestJointRejectsMismatchedSealAndTruncatedReply(t *testing.T) {
	if err := runJoint([]string{"-dispatch-seal", "not-a-seal"}, &bytes.Buffer{}); err == nil {
		t.Fatal("dispatch without baseline accepted")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			MaxTokens int    `json:"max_tokens"`
			Model     string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.MaxTokens != 2048 || payload.Model != jointModel {
			t.Errorf("invalid payload %+v: %v", payload, err)
		}
		_, _ = fmt.Fprint(w, `{"model":"hy4-flash-free","choices":[{"finish_reason":"length","message":{"content":"partial"}}],"usage":{"completion_tokens":2048}}`)
	}))
	defer server.Close()
	row := jointRow{}
	h := jointHTTP{server.Client(), server.URL, "fixture-key"}
	if response, err := h.call(context.Background(), jointPayload(application.RelationShadowModelRequest{}), &row); err == nil || response != nil || row.Attempts != 1 || row.HTTP != 200 || row.Finish != "length" || row.ResponseSHA == "" || row.Usage.Output == nil || *row.Usage.Output != 2048 {
		t.Fatalf("missing truncation audit %+v, %v", row, err)
	}
}
