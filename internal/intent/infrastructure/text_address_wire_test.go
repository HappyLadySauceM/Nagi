package infrastructure

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

func TestTextAddressSystemOneWire(t *testing.T) {
	f, err := os.Open("testdata/text-address/cases.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cases := bufio.NewScanner(f)
	for cases.Scan() {
		var tc struct {
			ID, Alias, Text, PriorHuman, ExpectedTarget string
			ReplyToHuman                                bool
		}
		if err := json.Unmarshal(cases.Bytes(), &tc); err != nil {
			t.Fatal(err)
		}
		t.Run(tc.ID, func(t *testing.T) {
			in := classificationFixture()
			in.SemanticV3 = true
			in.Now = time.Unix(20, 0)
			in.Task.Message.CreatedAt = in.Now
			in.Task.Message.Text = tc.Text
			in.Task.Segments = []ob.Segment{ob.Text(tc.Text)}
			in.Policy.StoreMessages = true
			in.CallIdentity = &domain.CallIdentity{BotID: in.Task.BotID, CallName: tc.Alias}
			g := &domain.GroupContext{Current: domain.GroupEvidence{MessageID: in.Task.Message.MessageID, SenderID: in.Task.Message.SenderID, Text: tc.Text}}
			in.GroupContext = g
			if tc.PriorHuman != "" {
				g.Messages = []domain.GroupEvidence{{MessageID: 17, SenderID: 15, Text: tc.PriorHuman, MillisecondsAgo: 500}}
			}
			if tc.ReplyToHuman {
				g.Current.Replies = []string{"17"}
				in.Task.Segments = append([]ob.Segment{{Type: ob.SegReply, Data: map[string]string{"id": "17"}}}, in.Task.Segments...)
			}
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var wire struct {
					State     domain.SemanticV3Input
					Questions map[string]systemOneQuestion
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				if err = json.Unmarshal(body, &wire); err != nil {
					t.Error(err)
					return
				}
				state := wire.State
				if len(state.Messages) != 1+len(g.Messages) {
					t.Error("wrong window")
					return
				}
				msg := state.Messages[len(state.Messages)-1]
				q := wire.Questions[domain.QuestionTargetKey]
				if state.SelfNames["call_name"] != tc.Alias || state.SelfSender != "agent" || msg.Bot || msg.Sender == state.SelfSender || msg.ID != state.TriggerID || msg.Text != tc.Text || len(state.Candidates) != 0 || len(msg.Mentions) != 0 || !strings.Contains(q.Instructions, "self_names") || len(q.Criteria) != 5 || q.Criteria["human"] == "" || q.Criteria["other_agent"] != "" || q.Criteria["other_bot"] != "" {
					t.Errorf("lost address evidence: %+v %+v", state, q)
				}
				if tc.ReplyToHuman {
					if msg.ReplyTo != state.Messages[0].ID || msg.ReplyToSender != state.Messages[0].Sender || msg.ReplyToSender == state.SelfSender {
						t.Error("lost referenced human")
					}
				} else if msg.ReplyTo != "" || msg.ReplyToSender != "" {
					t.Error("unexpected reply edge")
				}
				if tc.PriorHuman != "" && state.Messages[0].Text != tc.PriorHuman {
					t.Error("lost same-name context")
				}
				t.Logf("sha256=%x self=%s self_name=%s trigger=%s sender=%s reply_to=%q replied_sender=%q text=%q", sha256.Sum256(body), state.SelfSender, state.SelfNames["call_name"], state.TriggerID, msg.Sender, msg.ReplyTo, msg.ReplyToSender, msg.Text)
				var flat map[string]any
				_ = json.Unmarshal([]byte(v3Answer), &flat)
				answers := map[string]any{}
				for k, v := range flat {
					answers[k] = map[string]any{"choice": v}
				}
				for k, v := range map[string]string{"target": "human", "primary_scene": "A01", "focus_relation": "none", "focus_candidate_id": "no_candidate", "speech_act": "request", "response_need": "required"} {
					answers[k] = map[string]string{"choice": v}
				}
				for i := range 4 {
					v := "no_evidence"
					if i == 0 {
						v = "message_" + strconv.Itoa(len(state.Messages)-1)
					}
					answers["evidence_"+strconv.Itoa(i)] = map[string]string{"choice": v}
				}
				answers["confidence"] = map[string]float64{"noul": 0.9}
				_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
			}))
			defer server.Close()
			client, err := NewSystemOneClient(SystemOneConfig{Endpoint: server.URL, Model: "decision-model-preview"}, slog.Default())
			if err != nil {
				t.Fatal(err)
			}
			answer, err := client.Decide(context.Background(), in)
			if err != nil || calls != 1 || !answer.Available || answer.Target != domain.TargetHuman || answer.SemanticV3 == nil || answer.SemanticV3.Status != "complete" {
				t.Fatalf("calls=%d classification=%+v err=%v", calls, answer, err)
			}
			if tc.ID == "01" {
				rule := domain.EvaluateHardRules(in, answer, domain.MetadataSignals{NameCalled: true})
				if rule.Action != domain.DecisionSilent || rule.ReasonCode != domain.ReasonTargetOther {
					t.Fatal(rule)
				}
			}
		})
	}
	if err := cases.Err(); err != nil {
		t.Fatal(err)
	}
}
