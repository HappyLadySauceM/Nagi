package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	plugins "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	"github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
)

func TestWebSearch(t *testing.T) {
	for _, tc := range []struct {
		name, input, mode, code string
	}{
		{name: "SSE", mode: "sse"},
		{name: "JSON", mode: "json"},
		{name: "limited", mode: "limited", code: "web_search_rate_limit"},
		{name: "upstream error", mode: "failed", code: "web_search_unavailable"},
		{name: "blank query", input: `{"query":" "}`, code: "web_search_invalid_query"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Method string
					Params struct {
						Name      string
						Arguments struct {
							Query, Objective string
							NumResults       int
						}
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || r.Method != http.MethodPost ||
					request.Method != "tools/call" || request.Params.Name != "web_search_exa" ||
					request.Params.Arguments.Query != "Go 安装" || request.Params.Arguments.Objective == "" ||
					request.Params.Arguments.NumResults != 3 || r.Header.Get("Authorization") != "" {
					t.Error("unexpected search request")
				}
				switch tc.mode {
				case "limited":
					w.WriteHeader(http.StatusTooManyRequests)
					return
				case "failed":
					fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"isError":true}}`)
					return
				case "sse":
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "event: message\ndata: ")
				}
				text := "Title: Go\nURL: https://go.dev/doc/install\n" + strings.Repeat("安装", 1000) + "\n---\nTitle: Go Wiki\nURL: https://go.dev/wiki/"
				reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{
					"content": []map[string]string{{"type": "text", "text": text}},
				}})
				fmt.Fprintf(w, "%s\n\n", reply)
			}))
			defer server.Close()
			provider := webSearchProvider{client: server.Client(), endpoints: map[string]string{"exa": server.URL}, settings: func() ([]string, string, string, error) {
				return []string{"exa"}, "", "", nil
			}}
			tools, err := provider.Tools(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			registered := tools[0]
			permission := registered.Descriptor.Permission
			if plugins.ResolvePermissions(tools, nil, nil)[permission] {
				t.Fatal("external search must require opt-in")
			}
			input := tc.input
			if input == "" {
				input = `{"query":" Go 安装 "}`
			}
			result, err := registered.Invoke(t.Context(), input)
			if tc.code != "" {
				if err == nil || err.Error() != tc.code {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err != nil || !utf8.ValidString(result) || len(result) > 2100 || !strings.Contains(result, "https://go.dev/doc/install") || !strings.Contains(result, "https://go.dev/wiki/") {
				t.Fatalf("expected both sources in a bounded result, got %d bytes and error %v", len(result), err)
			}
		})
	}
}

func TestWebSearchFallback(t *testing.T) {
	const key = "fixture-search-key"
	const result = `{"results":[{"title":"Go 官网","url":"https://go.dev/","summary":"文档"}]}`
	for _, tc := range []struct {
		name        string
		order       []string
		credential  string
		configError error
		primary     string
		want        []string
		source      string
	}{
		{"rate limit and empty", []string{"exa", "keenable", "parallel", "deepseek"}, key, nil, "rate", []string{"exa", "keenable", "parallel"}, "parallel"},
		{"timeout and malformed response", []string{"exa", "keenable", "deepseek"}, key, nil, "timeout", []string{"exa", "keenable", "deepseek"}, "deepseek"},
		{"broken credential leaves free backends usable", []string{"deepseek", "keenable"}, key, errors.New("cipher unavailable"), "", []string{"keenable"}, "keenable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := make(chan string, len(tc.order))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				name := strings.TrimPrefix(r.URL.Path, "/")
				called <- name
				wantAuth := ""
				if name == "deepseek" {
					wantAuth = "Bearer " + key
				}
				if r.Header.Get("Authorization") != wantAuth {
					t.Error("credential sent to the wrong backend")
				}
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				switch name {
				case "exa":
					if tc.primary == "timeout" {
						<-r.Context().Done()
						return
					}
					w.WriteHeader(http.StatusTooManyRequests)
				case "keenable":
					if r.Header.Get("X-Keenable-Title") != "Nagi" {
						t.Error("missing client title")
					}
					if tc.primary == "rate" {
						fmt.Fprint(w, `{"results":[]}`)
						return
					}
					if tc.primary == "timeout" {
						fmt.Fprint(w, `not json`)
						return
					}
					fmt.Fprint(w, result)
				case "parallel":
					if !strings.Contains(string(body["params"]), `"search_queries":["Go 官网"]`) {
						t.Error("missing Parallel query")
					}
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"structuredContent":%s}}`, result)
				case "deepseek":
					if string(body["count"]) != "3" || string(body["query"]) != `"Go 官网"` {
						t.Error("incorrect DeepSeek request")
					}
					fmt.Fprint(w, result)
				}
			}))
			defer server.Close()
			p := webSearchProvider{client: server.Client(), endpoints: map[string]string{}, settings: func() ([]string, string, string, error) { return tc.order, "", tc.credential, tc.configError }}
			for _, name := range tc.order {
				p.endpoints[name] = server.URL + "/" + name
			}
			ctx, cancel := context.WithTimeout(t.Context(), 900*time.Millisecond)
			defer cancel()
			got, err := p.search(ctx, `{"query":"Go 官网"}`)
			if err != nil || !strings.Contains(got, tc.source+" 返回") || !strings.Contains(got, "https://go.dev/") {
				t.Fatalf("search = %q, %v", got, err)
			}
			for _, want := range tc.want {
				select {
				case name := <-called:
					if name != want {
						t.Fatalf("wanted %q, called %q", want, name)
					}
				default:
					t.Fatalf("did not call %q", want)
				}
			}
			if len(called) != 0 {
				t.Fatal("called another backend after success")
			}
		})
	}
}

func TestSearXNGSearch(t *testing.T) {
	const query = "Go 官网 & 中文"
	const result = `{"results":[{"title":"Go","url":"https://go.dev/","content":"官方文档"}]}`
	for _, status := range []int{http.StatusOK, http.StatusForbidden, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := make(chan string, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls <- r.URL.Path
				switch r.URL.Path {
				case "/instance/search":
					if r.Method != http.MethodGet || r.URL.Query().Get("q") != query || r.URL.Query().Get("format") != "json" || r.Header.Get("Authorization") != "" {
						t.Error("unexpected SearXNG request")
					}
					if status == http.StatusTemporaryRedirect {
						w.Header().Set("Location", "/unexpected")
					}
					w.WriteHeader(status)
					if status == http.StatusOK {
						fmt.Fprint(w, result)
					}
				case "/fallback":
					fmt.Fprint(w, result)
				default:
					t.Error("unexpected redirect")
				}
			}))
			defer server.Close()
			p := NewWebSearchProvider(func() ([]string, string, string, error) {
				return []string{"searxng", "keenable"}, server.URL + "/instance", "fixture-key", nil
			}).(webSearchProvider)
			p.endpoints["keenable"] = server.URL + "/fallback"
			input, _ := json.Marshal(map[string]string{"query": query})
			got, err := p.search(t.Context(), string(input))
			expected := "searxng"
			if status != http.StatusOK {
				expected = "keenable"
			}
			if err != nil || !strings.Contains(got, expected+" 返回") || !strings.Contains(got, "官方文档") {
				t.Fatalf("search = %q, %v", got, err)
			}
			if len(calls) == 0 || <-calls != "/instance/search" {
				t.Fatal("did not call SearXNG first")
			}
			if expected == "keenable" && (len(calls) == 0 || <-calls != "/fallback") {
				t.Fatal("did not fall back")
			}
			if len(calls) != 0 {
				t.Fatal("unexpected extra request")
			}
		})
	}
}

func TestProactiveEmptySearchStopsAtFirstProvider(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			t.Error("unbudgeted fallback")
		}
		fmt.Fprint(w, `{"results":[]}`)
	}))
	defer server.Close()
	provider := NewWebSearchProvider(func() ([]string, string, string, error) { return []string{"searxng", "keenable"}, server.URL, "", nil }).(webSearchProvider)
	provider.endpoints["keenable"] = server.URL + "/fallback"
	if text, err := provider.search(contracts.WithProactiveLookup(t.Context()), `{"query":"fixture"}`); err == nil || text != "" {
		t.Fatal("empty result must not count as evidence")
	}
}
