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
		in.Request.Delta = append(in.Request.Delta, domain.Message{SenderID: 9, Text: strconv.Itoa(i) + "[图片]" + strings.Repeat("补", 188)})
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
					Delta json.RawMessage     `json:"wait_delta"`
					Group domain.GroupContext `json:"group_context"`
				}
				if err := json.Unmarshal(body.State, &state); err != nil {
					t.Error(err)
					return
				}
				if state.Group.Current.Text != "原问题" {
					t.Error("lost original message")
				}
				if allowed {
					var delta []struct{ Sender, Text string }
					if err := json.Unmarshal(state.Delta, &delta); err != nil || len(delta) != 6 {
						t.Errorf("delta length=%d, err=%v", len(delta), err)
						return
					}
					for i, m := range delta {
						if !strings.HasPrefix(m.Text, strconv.Itoa(i+2)+"[图片]") || len([]rune(m.Text)) != 192 || m.Sender != "user_9" {
							t.Errorf("incorrect delta at %d", i)
						}
					}
					if state.Group.HistoryUnits+len(state.Delta) > domain.GroupContextBudget || !state.Group.Truncated {
						t.Error("history and delta exceeded the shared budget")
					}
				} else if state.Delta != nil {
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
