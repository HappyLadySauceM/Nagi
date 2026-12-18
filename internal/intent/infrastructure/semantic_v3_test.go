package infrastructure

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

func v3Fixture() domain.SemanticV3Input {
	return domain.SemanticV3Input{SelfSender: "agent", Messages: []domain.SemanticV3Message{
		{ID: "m1", Sender: "member", Text: "选哪条路？"},
		{ID: "m2", Sender: "agent", Text: "你想看哪条？", Bot: true, AtMS: 1},
		{ID: "m3", Sender: "member", Text: "西边的", ReplyTo: "m2", AtMS: 2},
	}, TriggerID: "m3", DecisionAtMS: 10, Candidates: []domain.SemanticV3Candidate{{ID: "f1", SourceID: "m1", ReplyID: "m2"}}}
}

const v3Answer = `{"schema_version":"intent-semantic-v3","primary_scene":"B01","target":"self_agent","speech_act":"answer","focus_relation":"choice_answer","focus_candidate_id":"f1","message_state":"complete","response_need":"required","topic_relation":"same_topic","resolution":"unresolved","incremental_value":"useful","control":"none","evidence_message_ids":["m2","m3"],"confidence":0}`

func TestSemanticV3OpenAI(t *testing.T) {
	in := v3Fixture()
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var request struct {
			Messages []struct{ Role, Content string }
			Model    string
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if request.Model != "fixture" || len(request.Messages) != 2 || request.Messages[0].Role != "system" || domain.PromptTextHash(request.Messages[0].Content) != SemanticV3PromptHash() {
			t.Error("invalid prompt")
			return
		}
		var got domain.SemanticV3Input
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &got); err != nil || got.DecisionAtMS != 10 || got.Messages[2].ReplyToSender != "agent" || !reflect.DeepEqual(got.Messages, identityWindow(in).Messages) || !reflect.DeepEqual(got.Candidates, in.Candidates) {
			t.Error("lost evidence window")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": v3Answer}}}, "usage": map[string]int{"prompt_tokens": 300, "completion_tokens": 40}})
	}))
	defer server.Close()
	client := LocalClient{Client: server.Client(), Config: SystemOneConfig{Model: "fixture", Endpoint: server.URL}}
	r, err := client.DecideV3(context.Background(), in)
	p := r.Prediction
	if err != nil || r.Status != "complete" || p.FocusCandidateID != "f1" || p.Target != domain.TargetSelfAgent || p.FocusRelation != domain.FocusRelationChoiceAnswer || p.Confidence == nil || *p.Confidence != 0 || len(p.EvidenceMessageIDs) != 2 || r.Usage.InputTokens != 300 || r.Usage.OutputTokens != 40 {
		t.Fatalf("result=%+v error=%v", r, err)
	}
	for _, bad := range []func(*domain.SemanticV3Input){func(v *domain.SemanticV3Input) { v.DecisionAtMS = 0 }, func(v *domain.SemanticV3Input) { v.Messages[2].ReplyTo = "invisible" }, func(v *domain.SemanticV3Input) { v.Candidates[0].ReplyID = "m1" }, func(v *domain.SemanticV3Input) { v.Messages[2].ID = "m1" }} {
		v := v3Fixture()
		bad(&v)
		got, err := client.DecideV3(context.Background(), v)
		if err == nil || got.Status != "skipped" || calls != 1 {
			t.Fatalf("bad input dispatched: %+v", got)
		}
	}
}

func TestSemanticV3Partial(t *testing.T) {
	for _, tc := range []struct{ name, from, to, status, issue string }{
		{"relation missing", `"focus_relation":"choice_answer",`, "", "partial", "focus_relation"},
		{"candidate outside window", `"f1"`, `"outside"`, "partial", "focus_candidate_id"},
		{"evidence outside window", `["m2","m3"]`, `["m2","outside"]`, "partial", "evidence_message_ids"},
		{"type error", `"confidence":0`, `"confidence":"0.4"`, "partial", "confidence"},
		{"invalid schema", "intent-semantic-v3", "another-version", "failed", "schema_version"},
		{"extra data", "}", "}{}", "failed", "invalid_json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := parseV3(v3Fixture(), []byte(strings.Replace(v3Answer, tc.from, tc.to, 1)))
			p := r.Prediction
			if r.Status != tc.status || !slices.Contains(r.Issues, tc.issue) {
				t.Fatalf("result=%+v", r)
			}
			if r.Status == "partial" && p.Target != domain.TargetSelfAgent {
				t.Fatal("lost valid target")
			}
			if tc.issue == "evidence_message_ids" && len(p.EvidenceMessageIDs) > 0 || tc.issue == "focus_candidate_id" && p.FocusCandidateID != "" || tc.issue == "focus_relation" && p.FocusRelation != "" {
				t.Fatalf("invalid field retained %+v", p)
			}
		})
	}
}

func TestSemanticV3ConsistencyDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, scene, target, relation, candidate, confidence string
		issues                                               []string
		status                                               string
	}{
		{"coherent", "B01", "self_agent", "choice_answer", "f1", "0", nil, "complete"},
		{"candidate without relation at high confidence", "B01", "self_agent", "none", "f1", "1", []string{"focus_candidate_without_relation"}, "complete"},
		{"candidate without relation at low confidence", "B01", "self_agent", "none", "f1", "0", []string{"focus_candidate_without_relation"}, "complete"},
		{"human with an own-candidate link", "B01", "human", "followup", "f1", "1", []string{"focus_target_conflict"}, "complete"},
		{"retired target with an own-candidate link", "B01", "other_agent", "invited_question", "f1", "0", []string{"target"}, "partial"},
		{"transfer to human without a link", "B01", "human", "none", "", "1", nil, "complete"},
		{"permitted group focus", "B01", "group", "choice_answer", "f1", "1", nil, "complete"},
		{"group focus outside B01", "A01", "group", "choice_answer", "f1", "1", []string{"focus_target_conflict"}, "complete"},
		{"unknown target", "B01", "unknown", "choice_answer", "f1", "1", nil, "complete"},
		{"closure to human", "B01", "human", "closure", "f1", "1", nil, "complete"},
		{"invalid candidate is a field issue", "B01", "human", "followup", "outside", "1", []string{"focus_candidate_id"}, "partial"},
		{"confidence validation and consistency can coexist", "B01", "human", "followup", "f1", "null", []string{"confidence", "focus_target_conflict"}, "partial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.NewReplacer(`"B01"`, strconv.Quote(tc.scene), `"self_agent"`, strconv.Quote(tc.target),
				`"choice_answer"`, strconv.Quote(tc.relation), `"f1"`, strconv.Quote(tc.candidate), `"confidence":0`, `"confidence":`+tc.confidence).Replace(v3Answer)
			r := parseV3(v3Fixture(), []byte(body))
			if r.Status != tc.status || !slices.Equal(r.Issues, tc.issues) {
				t.Fatalf("status/issues = %s/%v, want %s/%v", r.Status, r.Issues, tc.status, tc.issues)
			}
			var want domain.SemanticV3Prediction
			if err := json.Unmarshal([]byte(body), &want); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(tc.issues, "target") {
				want.Target = ""
			}
			if slices.Contains(tc.issues, "focus_candidate_id") {
				want.FocusCandidateID = ""
			}
			if !reflect.DeepEqual(r.Prediction, want) {
				t.Fatal("prediction changed beyond field validation")
			}
		})
	}
}

func TestV3ConsistencyDiagnosticsPreserveFocusGates(t *testing.T) {
	for _, tc := range []struct {
		name, target, reason string
		store, foreign       bool
		decision             domain.Decision
	}{
		{"permitted group focus", "group", domain.ReasonFocusChoice, true, false, domain.DecisionReply},
		{"group focus without storage permission", "group", domain.ReasonNotAddressed, false, false, domain.DecisionSilent},
		{"foreign target", "human", domain.ReasonTargetOther, true, false, domain.DecisionSilent},
		{"foreign protocol direction", "human", domain.ReasonFocusOther, true, true, domain.DecisionSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := classificationFixture()
			in.SemanticV3 = true
			in.Policy.StoreMessages = tc.store
			in.Task.Message.CreatedAt = in.Now
			in.Task.Segments = nil
			if tc.foreign {
				in.Task.Segments = []ob.Segment{ob.At(101)}
			}
			in.Focus = &domain.FocusTurn{OutboundID: "synthetic-receipt", OwnerSenderID: in.Task.Message.SenderID, SentAt: in.Now.Add(-time.Second)}
			body := strings.Replace(v3Answer, `"self_agent"`, strconv.Quote(tc.target), 1)
			result := parseV3(v3Fixture(), []byte(body))
			result.FocusEvidenceBound = true
			cls := domain.Classification{Available: true, PrimaryScene: result.Prediction.PrimaryScene, Target: result.Prediction.Target, SemanticV3: &result}
			hard := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{})
			if hard.Action != tc.decision || hard.ReasonCode != tc.reason {
				t.Fatalf("action/reason = %s/%s, want %s/%s", hard.Action, hard.ReasonCode, tc.decision, tc.reason)
			}
		})
	}
}

func TestV3RejectsEvidenceAfterTrigger(t *testing.T) {
	in := v3Fixture()
	in.Messages = append(in.Messages, domain.SemanticV3Message{ID: "m4", Sender: "member_b", AtMS: 11})
	in.DecisionAtMS = 15
	if validV3Input(in) {
		t.Fatal("accepted evidence after current input")
	}
}

func TestV3SystemOneWireProvenance(t *testing.T) {
	in := classificationFixture()
	in.SemanticV3, in.Policy.StoreMessages = true, true
	in.Task.Segments = nil
	in.Task.Message.CreatedAt = in.Now
	in.GroupContext = &domain.GroupContext{Current: domain.GroupEvidence{MessageID: in.Task.Message.MessageID, SenderID: in.Task.Message.SenderID, Text: "fixture input"}}
	in.CallIdentity = &domain.CallIdentity{BotID: in.Task.BotID, CallName: "fixture-name"}
	type observed struct{ hash, name string }
	seen := make(chan observed, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			State     domain.SemanticV3Input
			Questions json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		seen <- observed{domain.PromptTextHash(string(req.Questions)), req.State.SelfNames["call_name"]}
		_, _ = w.Write([]byte(`{"answers":{"target":{"choice":"self_agent"}}}`))
	}))
	defer srv.Close()
	client, err := NewSystemOneClient(SystemOneConfig{Endpoint: srv.URL, Model: "fixture"}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	var firstHash string
	for _, wantName := range []string{"fixture-name", ""} {
		if wantName == "" {
			in.CallIdentity.BotID++
			in.GroupContext.Current.Text = "different fixture input"
		}
		got, err := client.Decide(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		actual := <-seen
		wire := got.SemanticV3.SystemOneWire
		if actual.name != wantName || wire == nil || wire.QuestionHash != actual.hash || wire.CallNamePresent != (wantName != "") {
			t.Fatalf("question hash or name-presence mismatch: %+v", wire)
		}
		if firstHash != "" && wire.QuestionHash != firstHash {
			t.Fatal("question hash includes identity or chat content")
		}
		firstHash = wire.QuestionHash
	}
}

func TestSystemOneSemanticV3SingleRequest(t *testing.T) {
	in := v3Fixture()
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct {
			State     domain.SemanticV3Input
			Questions map[string]systemOneQuestion
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.State.SelfSender != "agent" || req.State.Messages[2].ReplyToSender != "agent" || req.State.TriggerID != "m3" || req.Questions["focus_candidate_id"].Criteria["candidate_0"] != "f1" || req.Questions["evidence_2"].Type != "choice" || len(req.Questions) != 16 {
			t.Errorf("request questions=%d", len(req.Questions))
		}
		var flat map[string]any
		_ = json.Unmarshal([]byte(v3Answer), &flat)
		answers := map[string]any{}
		for key, v := range flat {
			answers[key] = map[string]any{"choice": v}
		}
		answers["focus_candidate_id"] = map[string]string{"choice": "candidate_0"}
		answers["confidence"] = map[string]float64{"noul": 0}
		answers["evidence_0"] = map[string]string{"choice": "message_1"}
		answers["evidence_1"] = map[string]string{"choice": "message_2"}
		answers["evidence_2"] = map[string]any{"type": "choice", "choice": "message_1", "confidence": 0.81}
		answers["evidence_3"] = map[string]string{"choice": "no_evidence"}
		if calls == 3 {
			for i := range 4 {
				answers["evidence_"+strconv.Itoa(i)] = map[string]any{"type": "choice", "choice": "message_1", "confidence": 0.9, "probabilities": map[string]float64{"message_1": 0.9, "no_evidence": 0.1}}
			}
		}
		if calls == 4 {
			delete(answers, "evidence_2")
		}
		if calls == 2 {
			delete(answers, "focus_relation")
			answers["evidence_1"] = map[string]string{"choice": "invalid"}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers, "usage": map[string]int{"input_tokens": 12, "output_tokens": 6}})
	}))
	defer server.Close()
	client, err := NewSystemOneClient(SystemOneConfig{Endpoint: server.URL, Model: "fixture"}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"complete", "partial", "complete", "partial"} {
		got, err := client.DecideV3(context.Background(), in)
		if err != nil || got.Status != status || got.Usage.InputTokens != 12 || got.Usage.OutputTokens != 6 || got.Prediction.FocusCandidateID != "f1" || got.Prediction.Target != domain.TargetSelfAgent {
			t.Fatalf("got %+v %v", got, err)
		}
		want := []string{"m2", "m3"}
		if calls == 3 {
			want = []string{"m2"}
		}
		if status == "complete" && (!slices.Equal(got.Prediction.EvidenceMessageIDs, want) || len(got.Issues) != 0) || status == "partial" && (!slices.Contains(got.Issues, "evidence_message_ids") || len(got.Prediction.EvidenceMessageIDs) != 0) || calls == 2 && !slices.Contains(got.Issues, "focus_relation") {
			t.Fatalf("invalid evidence %+v", got)
		}
	}
	if calls != 4 {
		t.Fatalf("requests=%d", calls)
	}
}

func TestProductionV3OptIn(t *testing.T) {
	in := classificationFixture()
	in.Task.Segments = nil
	in.SemanticV3 = true
	in.Policy.StoreMessages = true
	in.Task.Message.CreatedAt = in.Now.Add(-10 * time.Second)
	in.GroupContext = &domain.GroupContext{Current: domain.GroupEvidence{MessageID: in.Task.Message.MessageID, SenderID: in.Task.Message.SenderID, Text: "本轮触发"}, Messages: []domain.GroupEvidence{{MessageID: 88, SenderID: 77, Text: "私有历史", MillisecondsAgo: 3000}}}
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if calls < 3 {
			var got domain.SemanticV3Input
			if err := json.Unmarshal([]byte(req.Messages[1].Content), &got); err != nil {
				t.Error(err)
				return
			}
			if calls == 1 && (got.TriggerID != "m2" || len(got.Messages) != 2 || got.Messages[0].Sender == "77") {
				t.Errorf("wrong current window %+v", got)
			}
			if calls == 2 && (got.TriggerID != "m1" || len(got.Messages) != 1) {
				t.Errorf("history leaked %+v", got)
			}
			answer := strings.Replace(v3Answer, `"focus_candidate_id":"f1"`, `"focus_candidate_id":"invented"`, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": answer}}}})
		} else {
			if strings.Contains(req.Messages[0].Content, domain.SemanticV3Schema) {
				t.Error("v3 prompt without opt in")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": classificationAnswer()}}}})
		}
	}))
	defer server.Close()
	client := LocalClient{Config: SystemOneConfig{Endpoint: server.URL, Model: "fixture"}, Client: server.Client()}
	for _, allow := range []bool{true, false} {
		in.Policy.AllowHistoryRead = allow
		answer, err := client.Decide(context.Background(), in)
		if err != nil || !answer.Available || answer.SemanticV3 == nil || answer.SemanticV3.Status != "partial" || answer.Target != domain.TargetSelfAgent || answer.FocusRelation != "" || answer.ModelEvidence.FocusRelation != domain.FocusRelationChoiceAnswer {
			t.Fatalf("classification=%+v err=%v", answer, err)
		}
	}
	in.Policy.Enabled = false
	ans, err := client.Decide(context.Background(), in)
	if err == nil || ans.SemanticV3.Status != "skipped" || calls != 2 {
		t.Fatal("disabled scope dispatched")
	}
	in.Policy.Enabled = true
	in.SemanticV3 = false
	ans, err = client.Decide(context.Background(), in)
	if err != nil || !ans.Available || ans.SemanticV3 != nil || calls != 3 {
		t.Fatalf("legacy %+v err=%v", ans, err)
	}
}

func TestV3ProjectsOnlyOwnedVisibleFocus(t *testing.T) {
	in := classificationFixture()
	in.Task.Segments = nil
	in.Policy.StoreMessages = true
	in.Task.Message.CreatedAt = in.Now
	in.GroupContext = &domain.GroupContext{Current: domain.GroupEvidence{MessageID: in.Task.Message.MessageID, SenderID: in.Task.Message.SenderID}, Messages: []domain.GroupEvidence{{MessageID: 71, SenderID: in.Task.Message.SenderID, MillisecondsAgo: 4000}, {MessageID: -72, SenderID: in.Task.BotID, Bot: true, MillisecondsAgo: 3000}}}
	focus := domain.FocusTurn{OutboundID: "trusted-receipt", SourceMessageID: 71, OwnerSenderID: in.Task.Message.SenderID, MessageID: -72, SentAt: in.Now.Add(-3 * time.Second)}
	for _, tc := range []struct {
		name   string
		update func(*domain.FocusTurn)
		want   bool
	}{{"confirmed", func(*domain.FocusTurn) {}, true}, {"other owner", func(f *domain.FocusTurn) { f.OwnerSenderID++ }, false}, {"source outside window", func(f *domain.FocusTurn) { f.SourceMessageID++ }, false}, {"old snapshot", func(f *domain.FocusTurn) { f.OutboundID = "" }, false}, {"expired", func(f *domain.FocusTurn) { f.SentAt = in.Now.Add(-10 * time.Minute) }, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := focus
			tc.update(&f)
			in.Focus = &f
			got, err := productionV3(in)
			if err != nil || (len(got.Candidates) == 1) != tc.want {
				t.Fatalf("window=%+v err=%v", got, err)
			}
			if tc.want && (got.Candidates[0].ID != "f1" || got.Candidates[0].SourceID != "m1" || got.Candidates[0].ReplyID != "m2") {
				t.Fatalf("candidate=%+v", got.Candidates)
			}
			for _, refs := range [][]string{{"m1", "m3"}, {"m2"}, {"m2", "m3"}} {
				cls, err := classifyV3(context.Background(), in, nil, func(_ context.Context, window domain.SemanticV3Input) (domain.SemanticV3Result, error) {
					encoded, err := json.Marshal(refs)
					if err != nil {
						t.Fatal(err)
					}
					answer := strings.Replace(v3Answer, `"evidence_message_ids":["m2","m3"]`, `"evidence_message_ids":`+string(encoded), 1)
					return parseV3(window, []byte(answer)), nil
				})
				if err != nil || cls.SemanticV3.FocusEvidenceBound != (tc.want && slices.Equal(refs, []string{"m2", "m3"})) {
					t.Fatalf("refs=%v result=%+v err=%v", refs, cls.SemanticV3, err)
				}
			}

		})
	}
}

func TestExplicitCrossTopicInvitationProjection(t *testing.T) {
	in := classificationFixture()
	in.Policy.StoreMessages = true
	in.Task.Message.CreatedAt = in.Now
	trigger := in.Task.Message
	in.GroupContext = &domain.GroupContext{Current: domain.GroupEvidence{MessageID: trigger.MessageID, SenderID: trigger.SenderID}}
	f := domain.FocusTurn{InvitationSourceAt: in.Now.Add(-151 * time.Second), SentAt: in.Now.Add(-149 * time.Second), ExpiresAt: in.Now.Add(151 * time.Second), InteractionKind: "invitation", OutboundID: "confirmed", SourceMessageID: 71, MessageID: 72, OwnerSenderID: trigger.SenderID, SourceText: strings.Repeat("甲", 210), Text: "可以另问一个问题"}
	in.FocusCandidates = []domain.FocusTurn{f}
	check := func(want int) {
		t.Helper()
		got, err := productionV3(in)
		if err != nil || len(got.Candidates) != want {
			t.Fatalf("candidates=%v err=%v", got.Candidates, err)
		}
		if want == 1 && (got.TriggerID != "m3" || got.Candidates[0].SourceID != "m1" || got.Candidates[0].ReplyID != "m2" || len([]rune(got.Messages[0].Text)) != 192 || got.Messages[2].AtMS != 151000) {
			t.Fatalf("window=%+v", got)
		}
	}
	check(1)
	in.Policy.AllowHistoryRead = false
	check(0)
	in.Policy.AllowHistoryRead = true
	in.FixedBackground = true
	check(0)
	in.FixedBackground = false
	in.GroupContext.HistoryUnits = domain.GroupContextBudget
	check(0)
	in.GroupContext.HistoryUnits = 0
	in.FocusCandidates[0].OwnerSenderID++
	check(0)
	in.FocusCandidates[0] = f
	in.FocusCandidates[0].SentAt = in.Now.Add(time.Second)
	check(0)
	in.FocusCandidates[0] = f
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var frozen domain.FocusTurn
	if err = json.Unmarshal(raw, &frozen); err != nil {
		t.Fatal(err)
	}
	in.FocusCandidates[0] = frozen
	check(0)
}

type fixtureImageReader []byte

func (b fixtureImageReader) Parts(ctx context.Context, bot int64, conversation string, segments []ob.Segment, text string) ([]media.Part, error) {
	index := 0
	return []media.Part{{MIME: "image/png", Base64: base64.StdEncoding.EncodeToString(b), PictureSegment: &index}}, nil
}

func TestV3CurrentPictureWire(t *testing.T) {
	for _, protocol := range []string{"openai", "systemone"} {
		for _, file := range []string{"a", "b"} {
			t.Run(protocol+"/"+file, func(t *testing.T) {
				picture, err := os.ReadFile("testdata/v3-image/" + file + ".png")
				if err != nil {
					t.Fatal(err)
				}
				calls := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					var wire struct {
						Image     struct{ URL string }
						State     domain.SemanticV3Input
						Messages  []struct{ Content json.RawMessage }
						Questions map[string]systemOneQuestion
					}
					if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
						t.Error(err)
						return
					}
					uri := wire.Image.URL
					state := wire.State
					if protocol == "openai" {
						var parts []struct {
							Type, Text string
							ImageURL   struct{ URL string } `json:"image_url"`
						}
						if len(wire.Messages) != 2 || json.Unmarshal(wire.Messages[1].Content, &parts) != nil || len(parts) != 2 || parts[1].Type != "image_url" {
							t.Error("missing user image part")
							return
						}
						uri = parts[1].ImageURL.URL
						if json.Unmarshal([]byte(parts[0].Text), &state) != nil {
							t.Error("missing state")
							return
						}
					} else if len(wire.Questions) > 16 {
						t.Error("too many SystemOne questions")
					}
					if state.TriggerID != "m1" || state.Messages[0].Text != "这个够了吗？" {
						t.Errorf("lost trigger: %+v", state)
					}
					raw, ok := strings.CutPrefix(uri, "data:image/png;base64,")
					b, err := base64.StdEncoding.DecodeString(raw)
					if !ok || err != nil || !bytes.Equal(picture, b) {
						t.Error("model did not receive exact fixture bytes")
					}
					if protocol == "openai" {
						_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": v3Answer}}}})
					} else {
						_, _ = w.Write([]byte(`{"answers":{"target":{"choice":"self_agent"}}}`))
					}
				}))
				defer server.Close()
				in := classificationFixture()
				in.SemanticV3 = true
				in.Task.Message.CreatedAt = in.Now.Add(-time.Second)
				in.Policy.StoreMessages = true
				in.GroupContext = &domain.GroupContext{Current: domain.GroupEvidence{MessageID: in.Task.Message.MessageID, SenderID: in.Task.Message.SenderID, Text: "这个够了吗？"}}
				cfg := SystemOneConfig{Model: "decision-model", Endpoint: server.URL, CurrentImageReader: fixtureImageReader(picture)}
				call := (&LocalClient{Config: cfg, Client: server.Client()}).Decide
				if protocol == "systemone" {
					client, err := NewSystemOneClient(cfg, slog.Default())
					if err != nil {
						t.Fatal(err)
					}
					call = client.Decide
				}
				answer, err := call(context.Background(), in)
				if err != nil || answer.SemanticV3 == nil || calls != 1 {
					t.Fatalf("calls=%d answer=%+v err=%v", calls, answer, err)
				}
				in.Policy.StoreMessages = false
				_, err = call(context.Background(), in)
				if err == nil || calls != 1 {
					t.Fatal("storage revocation did not stop image")
				}
			})
		}
	}
}

func TestProductionIdentityAcrossTopics(t *testing.T) {
	in := classificationFixture()
	in.Task.Message.CreatedAt = in.Now
	in.Policy.StoreMessages = true
	in.CallIdentity = &domain.CallIdentity{BotID: 100, CallName: "织雾", GroupNickname: "北岸"}
	in.GroupContext = &domain.GroupContext{Messages: []domain.GroupEvidence{
		{MessageID: -8, SenderID: 100, Text: "钟摆先放着，你再挑个别的问题。", MillisecondsAgo: 200},
		{MessageID: -7, SenderID: 19, Text: "我正琢磨帆布袋的扣子。", MillisecondsAgo: 100},
	}, Current: domain.GroupEvidence{MessageID: -3, SenderID: 9, Text: "北岸说过「@19」；@1900 那个扣子叫什么？", Mentions: []string{"19", "1900"}}}
	for _, tc := range []struct{ reply, sender string }{{"-8", "agent"}, {"-7", "member_1"}} {
		in.GroupContext.Current.Replies = []string{tc.reply}
		window, err := productionV3(in)
		if err != nil {
			t.Fatal(err)
		}
		wire := identityWindow(window)
		now := wire.Messages[2]
		if wire.SelfSender != wire.Messages[0].Sender || wire.SelfNames["group_nickname"] != "北岸" || now.ReplyToSender != tc.sender || now.Text != "北岸说过「@member_1」；@member_3 那个扣子叫什么？" || !slices.Equal(now.Mentions, []string{"member_1", "member_3"}) {
			t.Fatalf("unresolved speaker or mention: %+v", wire)
		}
	}
	in.CallIdentity.BotID = 88
	in.Policy.AllowHistoryRead = false
	window, err := productionV3(in)
	if err != nil {
		t.Fatal(err)
	}
	wire := identityWindow(window)
	if len(wire.SelfNames) != 0 || len(wire.Messages) != 1 || wire.Messages[0].ReplyToSender != "" {
		t.Fatalf("unavailable identity leaked: %+v", wire)
	}
}

func TestV3SelectsOnlyCitedVisibleReceipt(t *testing.T) {
	in := classificationFixture()
	in.Task.Segments = nil
	in.SemanticV3 = true
	in.Policy.StoreMessages = true
	owner := in.Task.Message.SenderID
	in.Task.Message.CreatedAt = in.Now
	in.GroupContext = &domain.GroupContext{Current: domain.GroupEvidence{MessageID: in.Task.Message.MessageID, SenderID: owner}, Messages: []domain.GroupEvidence{{MessageID: 11, SenderID: owner, MillisecondsAgo: 5000}, {MessageID: 12, SenderID: in.Task.BotID, MillisecondsAgo: 4000}, {MessageID: 13, SenderID: owner, MillisecondsAgo: 3000}, {MessageID: 14, SenderID: in.Task.BotID, MillisecondsAgo: 2000}}}
	in.FocusCandidates = []domain.FocusTurn{{OutboundID: "secret-a", OwnerSenderID: owner, SourceMessageID: 11, MessageID: 12, SentAt: in.Now.Add(-4 * time.Second)}, {OutboundID: "secret-b", OwnerSenderID: owner, SourceMessageID: 13, MessageID: 14, SentAt: in.Now.Add(-2 * time.Second), InteractionKind: "choice", ExpectedSlots: []string{"route"}}}
	for _, tc := range []struct {
		name, id, refs string
		want           bool
	}{{"second", "f2", `["m4","m5"]`, true}, {"other reply", "f2", `["m2","m5"]`, false}, {"competing replies", "f2", `["m2","m4","m5"]`, false}, {"invented", "secret-b", `["m4","m5"]`, false}} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			cls, err := classifyV3(context.Background(), in, nil, func(_ context.Context, w domain.SemanticV3Input) (domain.SemanticV3Result, error) {
				calls++
				body, _ := json.Marshal(w)
				if len(w.Candidates) != 2 || strings.Contains(string(body), "secret-") || !slices.Equal(w.Candidates[1].ExpectedSlots, []string{"route"}) || w.Candidates[1].InteractionKind != "choice" {
					t.Fatalf("wrong window %s", body)
				}
				return parseV3(w, []byte(strings.NewReplacer(`"f1"`, strconv.Quote(tc.id), `["m2","m3"]`, tc.refs).Replace(v3Answer))), nil
			})
			in.BindV3Focus(cls)
			if err != nil || calls != 1 || (in.Focus != nil) != tc.want || tc.want && in.Focus.OutboundID != "secret-b" {
				t.Fatalf("calls=%d selected=%v err=%v", calls, in.Focus, err)
			}
			got, err := json.Marshal(cls.SemanticV3Window)
			want := `{"schema_version":"intent-semantic-v3","outcome":"answered","trigger_id":"m5","truncated":false,"candidates":[{"id":"f1","source_id":"m1","reply_id":"m2"},{"id":"f2","source_id":"m3","reply_id":"m4"}]}`
			if err != nil || string(got) != want {
				t.Fatalf("window = %s, error = %v", got, err)
			}
		})
	}
}

type v3TestGuard struct {
	RequestGuard
	completions                 int
	written, partial, uncertain bool
	reason                      string
}

func (g *v3TestGuard) Complete(written, partial, uncertain bool, reason string) {
	g.completions++
	g.written, g.partial, g.uncertain, g.reason = written, partial, uncertain, reason
}

func TestV3WindowDispatchEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, status, outcome              string
		fixed, written, partial, uncertain bool
	}{
		{name: "answered", status: "partial", outcome: "answered", written: true},
		{name: "partial write", status: "failed", outcome: "dispatch_unknown", written: true, partial: true},
		{name: "uncertain write", status: "failed", outcome: "dispatch_unknown", uncertain: true},
		{name: "before write", status: "failed"},
		{name: "preflight", status: "skipped"},
		{name: "fixed", status: "complete", fixed: true, written: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := classificationFixture()
			in.Task.Segments = nil
			in.Task.Message.CreatedAt, in.Policy.StoreMessages = in.Now, true
			in.GroupContext = &domain.GroupContext{Current: domain.GroupEvidence{MessageID: in.Task.Message.MessageID, SenderID: in.Task.Message.SenderID, Text: "fixture private text"}, Truncated: true}
			in.FixedBackground = tc.fixed
			guard := &v3TestGuard{}
			failure := errors.New("fixture provider failure")
			cls, err := classifyV3(WithRequestGuard(context.Background(), guard), in, nil, func(ctx context.Context, _ domain.SemanticV3Input) (domain.SemanticV3Result, error) {
				ctx.Value(requestGuardKey{}).(RequestGuard).Complete(tc.written, tc.partial, tc.uncertain, "fixture reason")
				if tc.status == "failed" || tc.status == "skipped" {
					return domain.SemanticV3Result{Status: tc.status}, failure
				}
				return domain.SemanticV3Result{Status: tc.status}, nil
			})
			if (err == failure) != (tc.status == "failed" || tc.status == "skipped") || cls.SemanticV3.Status != tc.status || cls.Available {
				t.Fatalf("classification = %+v, error = %v", cls, err)
			}
			if guard.completions != 1 || guard.written != tc.written || guard.partial != tc.partial || guard.uncertain != tc.uncertain || guard.reason != "fixture reason" {
				t.Fatalf("guard completion = %+v", guard)
			}
			if tc.outcome == "" {
				if cls.SemanticV3Window != nil {
					t.Fatalf("unobserved window = %+v", cls.SemanticV3Window)
				}
				return
			}
			got, err := json.Marshal(cls.SemanticV3Window)
			want := `{"schema_version":"intent-semantic-v3","outcome":"` + tc.outcome + `","trigger_id":"m1","truncated":true,"candidates":[]}`
			if err != nil || string(got) != want {
				t.Fatalf("window = %s, error = %v", got, err)
			}
		})
	}
}

func TestStandaloneV3RequestRequiresTrigger(t *testing.T) {
	for _, tc := range []struct {
		name, target, refs, state, relation, candidate, resolution string
		quote                                                      bool
		want                                                       domain.Decision
	}{
		{"current request", "self_agent", `["m3"]`, "complete", "none", "", "unresolved", false, domain.DecisionReply},
		{"historical evidence", "self_agent", `["m2"]`, "complete", "none", "", "unresolved", false, domain.DecisionSilent},
		{"invalid evidence", "self_agent", `["bad","m3"]`, "complete", "none", "", "unresolved", false, domain.DecisionSilent},
		{"incomplete prediction", "self_agent", `["m3"]`, "invalid", "none", "", "unresolved", false, domain.DecisionSilent},
		{"human target", "human", `["m3"]`, "complete", "none", "", "unresolved", false, domain.DecisionSilent},
		{"other agent", "other_agent", `["m3"]`, "complete", "none", "", "unresolved", false, domain.DecisionSilent},
		{"unknown quote", "self_agent", `["m3"]`, "complete", "none", "", "unresolved", true, domain.DecisionSilent},
		{"resolved", "self_agent", `["m3"]`, "complete", "none", "", "resolved", false, domain.DecisionSilent},
		{"unbound followup", "self_agent", `["m3"]`, "complete", "followup", "", "unresolved", false, domain.DecisionSilent},
		{"invented candidate", "self_agent", `["m3"]`, "complete", "none", "f9", "unresolved", false, domain.DecisionSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := v3Fixture()
			window.Candidates = nil
			var fields map[string]any
			if err := json.Unmarshal([]byte(v3Answer), &fields); err != nil {
				t.Fatal(err)
			}
			fields["target"], fields["speech_act"], fields["focus_relation"], fields["focus_candidate_id"] = tc.target, "request", tc.relation, tc.candidate
			fields["evidence_message_ids"], fields["message_state"], fields["resolution"] = json.RawMessage(tc.refs), tc.state, tc.resolution
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			result := parseV3(window, body)
			in := classificationFixture()
			in.SemanticV3 = true
			in.Focus = nil
			in.Task.Segments = nil
			in.Policy.StoreMessages = true
			if tc.quote {
				in.Task.Segments = []ob.Segment{ob.Reply(-500)}
			}
			cls := domain.Classification{Available: true, PrimaryScene: "B01", Target: result.Prediction.Target, SemanticV3: &result}
			hard := domain.EvaluateHardRules(in, cls, domain.MetadataSignals{})
			if hard.Action != tc.want || hard.ReasonCode == "" {
				t.Fatalf("%s/%s, want %s", hard.Action, hard.ReasonCode, tc.want)
			}
		})
	}
}

func TestV4SystemOneCarriesCandidatesAndIndependentNeeds(t *testing.T) {
	const triggerText = "再加一项，把我的偏好也拿来和图片里这份比较。"
	requests := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var wire struct {
			Questions map[string]systemOneQuestion
			State     struct {
				Speakers     map[string]domain.ParticipantContext `json:"speaker_background_untrusted"`
				Legacy       json.RawMessage                      `json:"current_participant"`
				CurrentImage map[string]string                    `json:"current_image_evidence_untrusted"`
				Messages     []struct{ ID, Text string }
				Candidates   []struct{ ID string } `json:"action_candidates"`
			}
			Image json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
			t.Error(err)
			return
		}
		answers := map[string]map[string]string{}
		for key, question := range wire.Questions {
			if question.Type != "choice" {
				t.Errorf("SystemOne question %q is %q", key, question.Type)
			}
			choice := map[string]string{"action": "revise@t2", "previous_task_effect": "keep", "task_effect_evidence": "none",
				"previous_task_progress": "awaiting_input@t2", "information_needs.task_context": "yes", "information_needs.history": "no",
				"information_needs.personal_memory": "yes", "information_needs.group_memory": "no", "capability_needs.tool": "no",
				"capability_needs.media": "yes", "social_intent": "none", "control": "none", "memory_action": "recall", "refs": "m4,m3"}[key]
			if _, ok := question.Criteria[choice]; !ok {
				t.Errorf("question %q lacks choice %q", key, choice)
			}
			answers[key] = map[string]string{"choice": choice}
		}
		if len(wire.Questions) != 14 || len(wire.State.Candidates) != 1 || wire.State.Candidates[0].ID != "t2" ||
			len(wire.State.Messages) != 4 || wire.State.Messages[3].Text != triggerText ||
			!strings.Contains(wire.Questions["action"].Instructions, domain.IntentImageInstruction) ||
			!strings.Contains(wire.Questions["action"].Instructions, "speaker_background_untrusted") ||
			wire.State.CurrentImage["description"] != "合成图示" || len(wire.State.Speakers) != 1 ||
			len(wire.State.Legacy) != 0 || wire.State.Speakers["member"].QQID != "990001" || len(wire.Image) != 0 {
			t.Errorf("unexpected model wire: %+v", wire)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	}))
	defer upstream.Close()
	client, err := NewSystemOneClient(SystemOneConfig{Endpoint: upstream.URL, Model: "decision-model"}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	req := v4ParticipationProtocolFixture(triggerText)
	raw, _, err := client.GroupParticipation(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	var answer domain.ParticipationDecision
	if requests != 1 || json.Unmarshal(raw, &answer) != nil || answer.Action != "revise@t2" ||
		answer.PreviousTaskEffect.Effect != "keep" || answer.MemoryAction != "recall" ||
		!slices.Equal(answer.InformationNeeds, []string{"personal_memory", "task_context"}) ||
		!slices.Equal(answer.CapabilityNeeds, []string{"media"}) || !slices.Equal(answer.Refs, []string{"m4", "m3"}) {
		t.Fatalf("unexpected V4 response: requests=%d answer=%s", requests, raw)
	}
}

func v4ParticipationProtocolFixture(triggerText string) contracts.GroupParticipationRequest {
	return contracts.GroupParticipationRequest{
		Instructions: domain.IntentImageInstruction, UsesParticipantContext: true, SpeakerBackgroundByAlias: true,
		Participant: &domain.ParticipantContext{Alias: "member", QQID: "990001"},
		State:       json.RawMessage(`{"decision_version":4,"action_candidates":[{"id":"t2","source_id":"m1","delivered_reply_id":"m2"}],"self_sender":"agent","trigger_id":"m4","current_image_evidence_untrusted":{"description":"合成图示"},"messages":[{"id":"m1","sender":"member"},{"id":"m2","sender":"agent"},{"id":"m3","sender":"other_member"},{"id":"m4","sender":"member","text":"` + triggerText + `","qq":{"replies":["m2"]}}]}`),
		TriggerID:   "m4", Turns: map[string]string{"m2": "m1"}, Refs: []string{"m1", "m2", "m3", "m4"},
		Choices: map[string][]string{
			"action": {"revise@t2", "to_other"}, "previous_task_effect": {"keep", "transfer@t2"},
			"task_effect_evidence": {"none", "m4"}, "previous_task_progress": {"none", "awaiting_input@t2"},
			"information_needs": {"task_context", "history", "personal_memory", "group_memory"},
			"capability_needs":  {"tool", "media"}, "control": {"none"}, "social_intent": {"none"}, "memory_action": {"none", "recall"},
		},
	}
}

func TestV4OpenAIProjectsTheSameDecisionContract(t *testing.T) {
	const trigger = "请按我的偏好修改。"
	fixture := v4ParticipationProtocolFixture(trigger)
	const modelReply = `{"action":"revise@t2","previous_task_effect":{"effect":"keep"},"task_effect_evidence":"none","previous_task_progress":"awaiting_input@t2","information_needs":["task_context","personal_memory"],"capability_needs":["media"],"social_intent":"none","memory_action":"recall","control":"none","refs":["m4"]}`
	requests := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var request struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if len(request.Messages) != 2 || request.Messages[0].Content != GroupParticipationPrompt(fixture, "openai") ||
			strings.Contains(request.Messages[0].Content, `"response_need"`) || !strings.Contains(request.Messages[0].Content, `"revise@t2"`) {
			t.Fatalf("missing compound action or openai prompt: %+v", request.Messages)
		}
		modelState, err := fixture.ModelState()
		if err != nil || request.Messages[1].Content != string(modelState) {
			t.Fatalf("received state differs from the prepared state: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": modelReply}}}})
	}))
	defer upstream.Close()
	client := LocalClient{Client: upstream.Client(), Config: SystemOneConfig{Model: "fixture", Endpoint: upstream.URL}}
	raw, _, err := client.GroupParticipation(t.Context(), fixture)
	if err != nil || requests != 1 || string(raw) != modelReply {
		t.Fatalf("OpenAI response requests=%d payload=%s error=%v", requests, raw, err)
	}
}

func TestCorrectionEvidenceInInitialAndReviewPrompts(t *testing.T) {
	req := v4ParticipationProtocolFixture("他其实喜欢另一款游戏。")
	req.Choices["action"] = []string{"revise@t2", "to_other", "uncertain"}
	for _, reasons := range [][]string{nil, {"human_recipient_conflict"}} {
		req.ReviewReasons = reasons
		for _, protocol := range []string{"systemone", "openai-decisions", "openai"} {
			prompt := GroupParticipationPrompt(req, protocol)
			if !strings.Contains(prompt, "纠正机器人刚回答的事实") || !strings.Contains(prompt, "多个解释同样合理") {
				t.Fatalf("%s omitted correction guidance during %v", protocol, reasons)
			}
		}
	}
}

func TestV4HumanRecipientChoiceReachesBothDecisionProtocols(t *testing.T) {
	req := v4ParticipationProtocolFixture("两张都能用。")
	req.Choices["human_recipient_evidence"] = []string{"none", "m3"}
	req.ReviewReasons = []string{"human_recipient_conflict"}
	req.ReviewHumanEvidence = "m3"
	systemOne := groupParticipationQuestions(req)
	if len(systemOne) != 15 || len(systemOne["human_recipient_evidence"].Criteria) != 2 ||
		!strings.Contains(systemOne["action"].Instructions, "真人原话 m3") {
		t.Fatalf("SystemOne did not receive bounded competition: %+v", systemOne)
	}
	decisionsPrompt := GroupParticipationPrompt(req, "openai-decisions")
	for _, expected := range []string{`"human_recipient_evidence"`, `"m3"`, "真人原话 m3", "已送达"} {
		if !strings.Contains(decisionsPrompt, expected) {
			t.Fatalf("OpenAI Decisions prompt omitted %q: %s", expected, decisionsPrompt)
		}
	}
	raw, err := encodeParticipationChoices(map[string]string{"action": "to_other", "human_recipient_evidence": "m3"})
	var got domain.ParticipationDecision
	if err != nil || json.Unmarshal(raw, &got) != nil || got.Action != "to_other" || got.HumanRecipientEvidence != "m3" {
		t.Fatalf("human evidence lost in answer projection: %s, %v", raw, err)
	}
}
