package infrastructure

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// TestHTTPTesterExercisesDeclaredCapabilities checks actual upstream payloads rather than presence in a model list.
// TestHTTPTesterExercisesDeclaredCapabilities 验证真实接口载荷而不是模型列表是否存在。
func TestHTTPTesterExercisesDeclaredCapabilities(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("missing authentication")
		}
		switch r.URL.Path {
		case "/chat/completions":
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("bad chat payload")
			}
			if body["tools"] != nil {
				if body["reasoning_effort"] != "none" && body["tool_choice"] != "auto" {
					t.Error("thinking tools must use auto choice")
				}
				fmt.Fprint(w, `{"choices":[{"message":{"tool_calls":[{"function":{"name":"model_probe","arguments":"{}"}}]}}]}`)
			} else {
				fmt.Fprint(w, `{"choices":[{"message":{"content":"OK"}}]}`)
			}
		case "/audio/transcriptions":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
			}
			f, _, err := r.FormFile("file")
			if err != nil {
				t.Error("missing built-in audio")
			} else {
				f.Close()
			}
			fmt.Fprint(w, `{"text":"Hello"}`)
		case "/audio/speech":
			w.Write(probeMP3)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	tester := HTTPTester{
		Client:      server.Client(),
		ValidateMP3: func(context.Context, []byte) error { return nil },
	}
	for _, usage := range []string{"generation", "asr", "tts"} {
		err := tester.TestModel(context.Background(), models.Resolved{Profile: models.Profile{Usage: usage, BaseURL: server.URL, Model: "model", Thinking: true, ReasoningEffort: "high", Images: true, Tools: true, Voice: "voice"}, APIKey: "secret"})
		if err != nil {
			t.Fatal(usage, err)
		}
	}
	if calls != 5 {
		t.Fatalf("declared capabilities not probed: %d", calls)
	}
}
func TestHTTPTesterRedactsFailureAndHonorsCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		fmt.Fprint(w, "credential-secret signed-url")
	}))
	defer server.Close()
	m := models.Resolved{Profile: models.Profile{Usage: "generation", BaseURL: server.URL, Model: "test"}}
	err := (HTTPTester{Client: server.Client()}).TestModel(context.Background(), m)
	if err == nil || err.Error() != "文字测试失败：模型服务返回 HTTP 401" {
		t.Fatal("unsafe error", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err = (HTTPTester{}).TestModel(ctx, m); err == nil {
		t.Fatal("cancel ignored")
	}
}

// TestProbeImageDecodes guards against a corrupt image causing false model capability failures.
// TestProbeImageDecodes 防止损坏测试图导致错误判定模型能力。
func TestProbeImageDecodes(t *testing.T) {
	img, err := png.Decode(bytes.NewReader(probeImage))
	if err != nil || img.Bounds().Dx() < 32 || img.Bounds().Dy() < 32 {
		t.Fatal("invalid model probe image", err)
	}
}

func TestHTTPTesterRequiresPlainReplyStreamOnlyWhenConfigured(t *testing.T) {
	for _, body := range []string{
		"data: {\"choices\":[{\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
		"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"checking\"}}]}\n\ndata: [DONE]\n\n",
	} {
		var preferred atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var request struct {
				Effort string `json:"reasoning_effort"`
				Stream bool
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
				return
			}
			if request.Stream {
				preferred.Add(1)
				if request.Effort != "no_think" {
					t.Errorf("plain effort = %q", request.Effort)
				}
				fmt.Fprint(w, body)
				return
			}
			if request.Effort != "high" {
				t.Errorf("ordinary model probe effort = %q", request.Effort)
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"OK"}}]}`)
		}))
		profile := models.Profile{Usage: "generation", BaseURL: server.URL, Model: "fixture", Thinking: true, ReasoningEffort: "high"}
		tester := HTTPTester{Client: server.Client()}
		err := tester.TestModel(t.Context(), models.Resolved{Profile: profile})
		if err != nil || preferred.Load() != 0 {
			t.Fatal("an empty override must keep existing probes")
		}

		profile.PlainReplyReasoningEffort = "no_think"
		err = tester.TestModel(t.Context(), models.Resolved{Profile: profile})
		server.Close()
		if (err == nil) != strings.Contains(body, `"content":"OK"`) || preferred.Load() != 1 {
			t.Fatalf("plain reply probe accepted=%t, calls=%d", err == nil, preferred.Load())
		}
	}
}

func TestMatchingCapacity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" || r.Method != "GET" {
			t.Error(r.URL.Path)
		}
		fmt.Fprint(w, `{"data":[{"id":"a","context_length":262144},{"id":"b","context_window":32768,"context_length":4096}]}`)
	}))
	defer server.Close()
	for model, want := range map[string]int{"a": 262144, "b": 0, "other": 0} {
		got := (HTTPTester{}).ModelCapacity(t.Context(), models.Resolved{Profile: models.Profile{BaseURL: server.URL, Model: model}})
		if got != want {
			t.Error(model, got)
		}
	}
}

func TestRecallStreamSettings(t *testing.T) {
	for _, tc := range []struct {
		p    models.Profile
		want string
	}{
		{models.Profile{}, "none"},
		{models.Profile{DisabledReasoningEffort: "no_think"}, "no_think"},
		{models.Profile{DisabledReasoningEffort: "custom"}, "custom"},
		{models.Profile{OmitDisabledReasoningEffort: true}, ""},
		{models.Profile{Thinking: true, ReasoningEffort: "high", OmitDisabledReasoningEffort: true, PlainReplyReasoningEffort: "low"}, "high"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req map[string]any
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["stream"] != true {
				t.Error("missing stream")
			}
			if got, ok := req["reasoning_effort"]; ok != (tc.want != "") || ok && got != tc.want {
				t.Errorf("effort=%v want %q", got, tc.want)
			}
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"reasoning_content":"private","content":"OK"},"finish_reason":"stop"}]}`)
		}))
		tc.p.BaseURL = server.URL
		notice, err := (HTTPTester{Client: server.Client()}).ProbeRecall(t.Context(), models.Resolved{Profile: tc.p})
		server.Close()
		if err != nil || strings.Contains(notice, "private") || strings.Contains(notice, "关闭") == tc.p.Thinking {
			t.Fatal(notice, err)
		}
	}
}
