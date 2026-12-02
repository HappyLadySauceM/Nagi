package builtin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	plugins "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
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
			provider := webSearchProvider{client: server.Client(), endpoint: server.URL}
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
