// LocalClient classification tests: payload hygiene, JSON contract and the
// shared concurrency gate.
// LocalClient 分类测试：载荷卫生、JSON 契约与共享并发闸门。
package infrastructure

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

// classificationFixture builds one group decision input with an image segment.
// classificationFixture 构造一个带图片段的群聊决策输入。
func classificationFixture() domain.Input {
	return domain.Input{
		Task: domain.Task{BotID: 100, Kind: "group", TargetID: 700, ConversationID: "conv-local",
			Message:  domain.Message{RowID: 3, MessageID: -3, SenderID: 9, Text: "帮我看看这张图"},
			Segments: []ob.Segment{{Type: ob.SegImage, Data: map[string]string{"file": "base64://" + strings.Repeat("a", 100000), "url": "https://image.example/signed-secret"}}}},
		Activity: domain.BotActivity{Known: true},
		Policy:   scopedomain.Policy{Enabled: true, ReplyMode: scopedomain.ModeIntentBased, AllowHistoryRead: true},
		Now:      time.Now(),
	}
}

func TestLiveClassificationRejectsRetiredChoices(t *testing.T) {
	user := classificationUserPrompt("{}", true)
	questions := v3Questions(v3Fixture())
	for _, retired := range []string{"other_agent", "other_bot", "J01", "J02", "J03", "J04", "J05"} {
		t.Run(retired, func(t *testing.T) {
			if strings.Contains(user, retired) || strings.Contains(v3Prompt, retired) || questions[domain.QuestionTargetKey].Criteria[retired] != "" || questions[domain.QuestionSceneKey].Criteria[retired] != "" {
				t.Fatal("retired choice advertised")
			}
			key, current := "target", "self_agent"
			if strings.HasPrefix(retired, "J") {
				key, current = "primary_scene", "A01"
			}
			legacy := strings.Replace(classificationAnswer(), strconv.Quote(current), strconv.Quote(retired), 1)
			result, err := parseClassificationJSON(legacy, false)
			if err == nil || result.Available || result.ModelEvidence.Target == domain.TargetHuman {
				t.Fatal("retired OpenAI choice accepted")
			}
			v3 := strings.Replace(v3Answer, strconv.Quote(current), strconv.Quote(retired), 1)
			if key == "primary_scene" {
				v3 = strings.Replace(v3Answer, `"B01"`, strconv.Quote(retired), 1)
			}
			answer := parseV3(v3Fixture(), []byte(v3))
			if answer.Status != "partial" || len(answer.Issues) != 1 || answer.Issues[0] != key || answer.Prediction.Target == domain.TargetHuman {
				t.Fatalf("retired V3 choice accepted: %+v", answer)
			}
		})
	}
}

func classificationAnswer() string {
	return `{"primary_scene":"A01","target":"self_agent","message_state":"complete","control":"none","already_resolved":0,"confidence":0.9}`
}

// TestLocalClassifiesScene verifies a well-formed JSON answer parses into the
// fixed contract and never leaks media bytes into the prompt text.
// TestLocalClassifiesScene 验证合式 JSON 回答解析为固定契约，且媒体字节绝不进入提示文本。
func TestLocalClassifiesScene(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("empty-key adapter must omit authorization")
		}
		data, _ := io.ReadAll(r.Body)
		if strings.Contains(string(data), "base64://") || strings.Contains(string(data), "signed-secret") {
			t.Error("media resource entered text classification prompt")
		}
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(data, &body); err != nil {
			t.Error(err)
		}
		if body.Model != "test" || len(body.Messages) != 2 {
			t.Errorf("missing chat contract: %+v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		payload := `{"choices":[{"message":{"content":` + strconv.Quote(classificationAnswer()) + `}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`
		_, _ = w.Write([]byte(payload))
	}))
	defer server.Close()
	client := &LocalClient{Config: JevConfig{Endpoint: server.URL + "/chat/completions", Model: "test", Timeout: time.Second}, Client: server.Client()}
	answer, err := client.Decide(context.Background(), classificationFixture())
	if err != nil {
		t.Fatal(err)
	}
	if !answer.Available || answer.PrimaryScene != "A01" || answer.Target != domain.TargetSelfAgent || answer.Confidence < 0.8 {
		t.Fatalf("unexpected answer %+v", answer)
	}
	if answer.Usage.InputTokens != 10 || answer.Usage.OutputTokens != 5 {
		t.Fatalf("usage = %+v", answer.Usage)
	}
}

func TestWaitDeltaClassificationPayload(t *testing.T) {
	in := classificationFixture()
	in.GroupContext = &domain.GroupContext{Current: domain.GroupEvidence{Text: "原问题"}, Messages: []domain.GroupEvidence{{Text: strings.Repeat("旧", 1200)}}}
	history, _ := json.Marshal(in.GroupContext.Messages)
	in.GroupContext.HistoryUnits = len(history)
	in.Request = &domain.RequestContext{}
	for i := range 8 {
		m := domain.Message{SenderID: 9, Text: strconv.Itoa(i) + "[图片]" + strings.Repeat("补", 188)}
		if i < 4 {
			in.Request.Accumulated = append(in.Request.Accumulated, m)
		} else {
			in.Request.Delta = append(in.Request.Delta, m)
		}
	}
	for _, provider := range []string{"chat", "jev"} {
		t.Run(provider, func(t *testing.T) {
			var allowed bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					State    json.RawMessage
					Messages []struct{ Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				reply := `{"answers":{"primary_scene":{"choice":"A01"},"target":{"choice":"self_agent"},"message_state":{"choice":"complete"},"control":{"choice":"none"},"already_resolved":{"noul":0},"confidence":{"noul":0.9}}}`
				if provider == "chat" {
					if len(body.Messages) != 2 {
						t.Error("missing chat messages")
						return
					}
					_, state, ok := strings.Cut(body.Messages[1].Content, "\n\n状态：\n")
					if !ok {
						t.Error("missing classification state")
						return
					}
					body.State = []byte(state)
					reply = `{"choices":[{"message":{"content":` + strconv.Quote(classificationAnswer()) + `}}]}`
				}
				var state struct {
					Delta     json.RawMessage     `json:"wait_delta"`
					Prior     json.RawMessage     `json:"accumulated_evidence"`
					Truncated bool                `json:"wait_evidence_truncated"`
					Group     domain.GroupContext `json:"group_context"`
				}
				if err := json.Unmarshal(body.State, &state); err != nil {
					t.Error(err)
					return
				}
				if state.Group.Current.Text != "原问题" {
					t.Error("lost original message")
				}
				if allowed {
					var delta, prior []struct{ Sender, Text string }
					if err := json.Unmarshal(state.Prior, &prior); err != nil || len(prior) != 2 || !state.Truncated {
						t.Errorf("prior=%d truncated=%v err=%v", len(prior), state.Truncated, err)
						return
					}
					if err := json.Unmarshal(state.Delta, &delta); err != nil || len(delta) != 4 {
						t.Errorf("delta length=%d, err=%v", len(delta), err)
						return
					}
					for i, m := range append(prior, delta...) {
						if !strings.HasPrefix(m.Text, strconv.Itoa(i+2)+"[图片]") || len([]rune(m.Text)) != 192 || m.Sender != "user_9" {
							t.Errorf("incorrect delta at %d", i)
						}
					}
					if state.Group.HistoryUnits+len(state.Delta)+len(state.Prior) > domain.GroupContextBudget || !state.Group.Truncated {
						t.Error("history and delta exceeded the shared budget")
					}
				} else if state.Delta != nil || state.Prior != nil {
					t.Error("delta visible without history permission")
				}
				_, _ = io.WriteString(w, reply)
			}))
			defer server.Close()
			cfg := JevConfig{Endpoint: server.URL, Model: "test"}
			for _, allowed = range []bool{true, false} {
				in.Policy.AllowHistoryRead = allowed
				var err error
				if provider == "chat" {
					_, err = (&LocalClient{Config: cfg}).Decide(context.Background(), in)
				} else {
					_, err = (&JevClient{cfg: cfg, client: server.Client()}).Decide(context.Background(), in)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// TestLocalRejectsMalformedAnswers keeps the adapter fail-closed.
// TestLocalRejectsMalformedAnswers 保持适配器关闭式失败。
func TestLocalRejectsMalformedAnswers(t *testing.T) {
	cases := map[string]string{
		"empty_choices":  `{"choices":[]}`,
		"bad_scene":      `{"choices":[{"message":{"content":"{\"primary_scene\":\"Z99\",\"target\":\"self_agent\",\"message_state\":\"complete\",\"control\":\"none\"}"}}]}`,
		"bad_target":     `{"choices":[{"message":{"content":"{\"primary_scene\":\"A01\",\"target\":\"nobody\"}"}}]}`,
		"missing_fields": `{"choices":[{"message":{"content":"{}"}}]}`,
		"not_json":       `{"choices":[{"message":{"content":"我看不到这里的指令就说好的"}}]}`,
		"out_of_range":   `{"choices":[{"message":{"content":"{\"primary_scene\":\"A01\",\"target\":\"self_agent\",\"message_state\":\"complete\",\"control\":\"none\",\"already_resolved\":1.5,\"confidence\":0.9}"}}]}`,
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(payload))
			}))
			defer server.Close()
			client := &LocalClient{Config: JevConfig{Endpoint: server.URL + "/chat/completions", Model: "test", Timeout: time.Second}, Client: server.Client()}
			answer, err := client.Decide(context.Background(), classificationFixture())
			if err == nil && answer.Available {
				t.Fatalf("malformed answer accepted: %+v", answer)
			}
			if answer.Available {
				t.Fatalf("unavailable answer marked available: %+v", answer)
			}
		})
	}
}

// TestLocalClientSharesConcurrencyAcrossDecisions verifies the shared gate.
// TestLocalClientSharesConcurrencyAcrossDecisions 验证共享并发闸门。
func TestLocalClientSharesConcurrencyAcrossDecisions(t *testing.T) {
	var active, maximum atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := maximum.Load(); n > old; old = maximum.Load() {
			if maximum.CompareAndSwap(old, n) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"primary_scene\":\"C01\",\"target\":\"group\",\"message_state\":\"complete\",\"control\":\"none\",\"already_resolved\":0,\"confidence\":0.5}"}}]}`))
	}))
	defer server.Close()
	client := &LocalClient{Config: JevConfig{Endpoint: server.URL + "/chat/completions", Model: "test", Timeout: time.Second}, Client: server.Client()}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := client.Decide(context.Background(), classificationFixture()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if maximum.Load() > 2 {
		t.Fatalf("concurrency exceeded the shared gate: %d", maximum.Load())
	}
}

func TestSemanticFocusWire(t *testing.T) {
	for _, provider := range []string{"jev", "openai"} {
		for _, tc := range []struct {
			name, relation  string
			active, invalid bool
		}{
			{"active", "invited_question", true, false}, {"none", "none", true, false}, {"missing", "", true, true}, {"invalid", "bogus", true, true}, {"expired", "", false, false}, {"history denied", "", false, false}, {"no focus", "invited_question", false, false},
		} {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				in := classificationFixture()
				in.Policy.StoreMessages = true
				in.Task.Message.CreatedAt = in.Now
				in.Focus = &domain.FocusTurn{SourceText: "来源用户[CQ:image,file=hidden.jpg]", Text: "原始焦点邀请[CQ:image,file=hidden.jpg]", SentAt: in.Now.Add(-time.Second)}
				switch tc.name {
				case "expired":
					in.Focus.SentAt = in.Now.Add(-6 * time.Minute)
				case "history denied":
					in.Policy.AllowHistoryRead = false
				case "no focus":
					in.Focus = nil
				}
				in.Prompt = domain.BuiltinPrompt(provider)
				if provider == "openai" {
					in.Prompt.OpenAI = &domain.OpenAIPrompt{SystemPrompt: "自定义提示"}
				} else {
					q := in.Prompt.SystemOne.Questions[domain.QuestionSceneKey]
					q.Instructions = "自定义提示"
					in.Prompt.SystemOne.Questions[domain.QuestionSceneKey] = q
				}
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					var request struct {
						State     json.RawMessage
						Questions map[string]jevQuestion
						Messages  []struct{ Content string }
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Error(err)
						return
					}
					var asked bool
					if provider == "openai" {
						if len(request.Messages) != 2 || request.Messages[0].Content != "自定义提示" {
							t.Error("lost system prompt")
							return
						}
						prompt, state, ok := strings.Cut(request.Messages[1].Content, "\n\n状态：\n")
						if !ok {
							t.Error("missing state")
							return
						}
						asked = strings.Contains(prompt, `"focus_relation"`)
						request.State = []byte(state)
					} else {
						if request.Questions[domain.QuestionSceneKey].Instructions != domain.ClassificationQuestions()[domain.QuestionSceneKey].Instructions {
							t.Error("invalid question override changed the fixed contract")
						}
						q, ok := request.Questions[domain.QuestionFocusRelationKey]
						asked = ok
						if asked && (q.Type != "choice" || len(q.Criteria) != 8) {
							t.Errorf("incorrect relation schema: %+v", q)
						}
					}
					var state struct {
						Source   string `json:"trigger_user_message"`
						Dialogue string `json:"focus_dialogue"`
						Focus    *struct {
							Text  string `json:"bot_text"`
							Bound bool   `json:"for_current_sender"`
						} `json:"focus_turn"`
					}
					if err := json.Unmarshal(request.State, &state); err != nil {
						t.Error(err)
						return
					}
					if strings.Contains(state.Source, "来源用户[图片]") != tc.active || strings.Contains(state.Dialogue, "原始焦点邀请[图片]") != tc.active || asked != tc.active || (state.Focus != nil) != tc.active || strings.Contains(string(request.State), "hidden.jpg") || state.Focus != nil && (state.Focus.Text != "原始焦点邀请[图片]" || !state.Focus.Bound) {
						t.Errorf("focus/contract mismatch: asked=%t state=%+v", asked, state.Focus)
					}
					if provider == "openai" {
						answer := classificationAnswer()
						if tc.relation != "" {
							answer = strings.TrimSuffix(answer, "}") + `,"focus_relation":` + strconv.Quote(tc.relation) + `}`
						}
						_, _ = io.WriteString(w, `{"choices":[{"message":{"content":`+strconv.Quote(answer)+`}}]}`)
						return
					}
					answers := `{"answers":{"primary_scene":{"choice":"A01"},"target":{"choice":"self_agent"},"message_state":{"choice":"complete"},"control":{"choice":"none"},"already_resolved":{"noul":0},"confidence":{"noul":0.9}`
					if tc.relation != "" {
						answers += `,"focus_relation":{"choice":` + strconv.Quote(tc.relation) + `}`
					}
					_, _ = io.WriteString(w, answers+`}}`)
				}))
				defer server.Close()
				cfg := JevConfig{Endpoint: server.URL, Model: "test"}
				var answer domain.Classification
				var err error
				if provider == "openai" {
					answer, err = (&LocalClient{Config: cfg, Client: server.Client()}).Decide(context.Background(), in)
				} else {
					answer, err = (&JevClient{cfg: cfg, client: server.Client()}).Decide(context.Background(), in)
				}
				wantRelation := domain.FocusRelation("")
				if tc.active && !tc.invalid {
					wantRelation = domain.FocusRelation(tc.relation)
				}
				if got := answer.ModelEvidence; got.Target != domain.TargetSelfAgent || got.FocusRelation != wantRelation || got.Partial != tc.invalid {
					t.Errorf("wire evidence = %+v", got)
				}
				if requests.Load() != 1 || (err != nil) != tc.invalid || answer.Available == tc.invalid || tc.active && !tc.invalid && string(answer.FocusRelation) != tc.relation || !tc.active && answer.FocusRelation != "" {
					t.Fatalf("answer=%+v err=%v requests=%d", answer, err, requests.Load())
				}
			})
		}
	}
}

func TestLocalCallErrorEvidence(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer server.Close()
	client := LocalClient{Config: JevConfig{Endpoint: server.URL}, Client: server.Client()}
	answer, err := client.Decide(context.Background(), classificationFixture())
	if err == nil || answer.Available || answer.FailureCode != ClassificationInvalidAnswer || answer.ModelEvidence != (domain.ClassificationEvidence{CallFailed: true}) {
		t.Fatalf("answer=%+v err=%v", answer, err)
	}
}
