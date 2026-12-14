package nagimcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/testsupport"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
)

const (
	fixtureToken = "nagi_mcp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	fixtureAdmin = "fictional-management-token-for-tests"
	modelError   = "upstream internal endpoint and credential"
)

type previewStub struct {
	evaluate func(context.Context, intent.SyntheticCase) (intent.SyntheticDecision, error)
}

func (s previewStub) Evaluate(ctx context.Context, c intent.SyntheticCase) (intent.SyntheticDecision, error) {
	return s.evaluate(ctx, c)
}

func (s previewStub) ReplyPreview(ctx context.Context, c intent.SyntheticCase) (intent.SyntheticReply, error) {
	d, err := s.Evaluate(ctx, c)
	return intent.SyntheticReply{Decision: d, Text: "合成预览"}, err
}

func (s previewStub) Regression(ctx context.Context, input intent.SyntheticRegressionRequest) (intent.SyntheticRegression, error) {
	d, err := s.Evaluate(ctx, input.Cases[0])
	return intent.SyntheticRegression{Results: []intent.SyntheticDecision{d}}, err
}

func serveTestHTTP(t *testing.T, preview intent.SyntheticPreview, origin string) (*httptest.Server, *testsupport.MCPAccessFake) {
	t.Helper()
	auth := testsupport.NewSyntheticMCPAccess(fixtureToken)
	handler, err := Mount(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}), NewServer(preview, auth, nil, nil), auth, origin)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server, auth
}

func connectTestMCP(t *testing.T, server *httptest.Server, protocol string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "nagi-test", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: server.URL + Path, MaxRetries: -1, DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: bearerTransport{next: server.Client().Transport, token: fixtureToken}},
	}, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestHTTPToolsAndErrorRedaction(t *testing.T) {
	hit := make(chan intent.SyntheticCase, 3)
	server, _ := serveTestHTTP(t, previewStub{evaluate: func(_ context.Context, c intent.SyntheticCase) (intent.SyntheticDecision, error) {
		hit <- c
		if c.ID == "failure" {
			return intent.SyntheticDecision{}, errors.New(modelError + fixtureToken)
		}
		return intent.SyntheticDecision{ID: c.ID, Outcome: "reply"}, nil
	}}, "")
	session := connectTestMCP(t, server, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tools, err := session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 4 {
		t.Fatalf("list tools = %+v, %v", tools, err)
	}
	input := intent.SyntheticCase{ID: "test", State: intent.SyntheticDialogueState{
		SelfSender: "nagi", TriggerID: "m", DecisionAtMS: 1,
		Messages: []intent.SyntheticMessage{{ID: "m", Sender: "alice", Text: "你好", Mentions: []string{"nagi"}, ImageDescription: "说明"}},
	}}
	for _, tc := range []struct {
		name    string
		args    any
		output  string
		isError bool
	}{
		{capabilitiesTool, struct{}{}, "synthetic_only", false},
		{evaluateTool, input, "reply", false},
		{replyPreviewTool, input, "合成预览", false},
		{regressionTool, intent.SyntheticRegressionRequest{Cases: []intent.SyntheticCase{input}}, "results", false},
		{evaluateTool, map[string]any{"endpoint": "https://untrusted.invalid", "api_key": fixtureToken}, errInvalidArguments.Error(), true},
		{evaluateTool, intent.SyntheticCase{ID: "failure", State: input.State}, errToolFailed.Error(), true},
	} {
		t.Run(tc.name+"/"+tc.output, func(t *testing.T) {
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tc.name, Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError != tc.isError || !bytes.Contains(body, []byte(tc.output)) ||
				bytes.Contains(body, []byte(fixtureToken)) || bytes.Contains(body, []byte(modelError)) ||
				(!tc.isError && result.StructuredContent == nil) {
				t.Fatalf("unexpected tool result for %s", tc.name)
			}
		})
		if tc.name != capabilitiesTool && tc.output != errInvalidArguments.Error() {
			select {
			case got := <-hit:
				if len(got.State.Messages) != 1 || got.State.Messages[0].ImageDescription != "说明" {
					t.Fatal("synthetic message fields were lost")
				}
			default:
				t.Fatal("valid request did not reach the preview service")
			}
		}
	}
	if len(hit) != 0 {
		t.Fatal("invalid arguments reached the preview service")
	}
}

func TestHTTPTransportGuards(t *testing.T) {
	const allowedOrigin = "https://preview.example"
	auth := testsupport.NewSyntheticMCPAccess(fixtureToken)
	handler, err := Mount(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), NewServer(nil, auth, nil, nil), auth, allowedOrigin)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path, bearer, origin, remote, body string
		want                                     int
	}{
		{"unauthorized", Path, "", "", "", "{}", 401},
		{"unknown MCP client", Path, "nagi_mcp_unknown", "", "", "{}", 401},
		{"admin blocked", Path, fixtureAdmin, "", "", "{}", 401},
		{"research blocked", Path, "fictional-research-token", "", "", "{}", 401},
		{"cross-site blocked", Path, fixtureToken, "https://other.example", "", "{}", 403},
		{"plaintext blocked", Path, fixtureToken, "", "192.0.2.1:123", "{}", 403},
		{"management blocked", "/api/v1/settings", fixtureToken, "", "", "{}", 401},
		{"management usable", "/api/v1/settings", fixtureAdmin, "", "", "{}", 204},
		{"oversize", Path, fixtureToken, "", "", strings.Repeat("x", maxRequestBytes+1), 413},
		{"allowed origin", Path, fixtureToken, allowedOrigin, "", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+tc.path, strings.NewReader(tc.body))
			r.RemoteAddr = "127.0.0.1:123"
			if tc.remote != "" {
				r.RemoteAddr = tc.remote
			}
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "application/json, text/event-stream")
			if tc.bearer != "" {
				r.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d, body = %q", w.Code, tc.want, w.Body.String())
			}
		})
	}

}

func TestHTTPCancelsPreviewOnAbortedPOST(t *testing.T) {
	for _, protocol := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(protocol, func(t *testing.T) {
			started := make(chan struct{})
			stopped := make(chan struct{})
			audited := make(chan struct{})
			server, auth := serveTestHTTP(t, previewStub{evaluate: func(ctx context.Context, _ intent.SyntheticCase) (intent.SyntheticDecision, error) {
				close(started)
				select {
				case <-ctx.Done():
					close(stopped)
					return intent.SyntheticDecision{}, ctx.Err()
				case <-time.After(4 * time.Second):
					return intent.SyntheticDecision{}, errors.New("missing cancellation")
				}
			}}, "")
			auth.Mutex.Lock()
			auth.OnFinish = func() { close(audited) }
			auth.Mutex.Unlock()
			session := connectTestMCP(t, server, protocol)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: evaluateTool, Arguments: intent.SyntheticCase{
					ID: "cancel", State: intent.SyntheticDialogueState{Messages: []intent.SyntheticMessage{}},
				}})
				done <- err
			}()
			waitSignal(t, started)
			cancel()
			waitSignal(t, stopped)
			waitSignal(t, audited)
			if entries := auth.Audits(); len(entries) != 1 || entries[0].Outcome != access.Canceled {
				t.Fatalf("expected one canceled audit, got %+v", entries)
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("canceled request completed")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("client did not terminate")
			}
		})
	}
}

func TestHTTPChunkedBodyLimit(t *testing.T) {
	server, _ := serveTestHTTP(t, nil, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+Path,
		io.NopCloser(strings.NewReader(strings.Repeat("x", maxRequestBytes+1))))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+fixtureToken)
	resp, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("got status %d", resp.StatusCode)
	}
}

func waitSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for preview")
	}
}

func TestHTTPConcurrencyLimit(t *testing.T) {
	started := make(chan struct{}, maxConcurrent)
	release := make(chan struct{})
	server, _ := serveTestHTTP(t, previewStub{evaluate: func(ctx context.Context, c intent.SyntheticCase) (intent.SyntheticDecision, error) {
		started <- struct{}{}
		select {
		case <-release:
			return intent.SyntheticDecision{ID: c.ID}, nil
		case <-ctx.Done():
			return intent.SyntheticDecision{}, ctx.Err()
		}
	}}, "")
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session := connectTestMCP(t, server, "")
	done := make(chan error, maxConcurrent)
	for range maxConcurrent {
		go func() {
			_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: evaluateTool, Arguments: intent.SyntheticCase{
				ID: "parallel", State: intent.SyntheticDialogueState{Messages: []intent.SyntheticMessage{}},
			}})
			done <- err
		}()
	}
	for range maxConcurrent {
		waitSignal(t, started)
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+Path, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+fixtureToken)
	res, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", res.StatusCode, http.StatusTooManyRequests)
	}
}

func TestHTTPForwardsOnlyProtocolHeaders(t *testing.T) {
	auth := testsupport.NewSyntheticMCPAccess(fixtureToken)
	server := NewServer(nil, auth, nil, nil)
	headers := make(chan http.Header, 1)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/call" {
				headers <- req.(*mcp.CallToolRequest).Extra.Header
			}
			return next(ctx, method, req)
		}
	})
	handler, err := Mount(http.NotFoundHandler(), server, auth, "")
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"nagi_capabilities","arguments":{}}}`))
	r.RemoteAddr = "127.0.0.1:123"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Authorization", "Bearer "+fixtureToken)
	r.Header.Set("X-Research-Token", fixtureToken)
	r.Header.Set("Cookie", "private="+fixtureToken)
	r.Header.Set("Traceparent", fixtureToken)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("tool call returned status %d", w.Code)
	}
	select {
	case got := <-headers:
		if len(got) != 2 || got.Get("Accept") == "" || got.Get("Content-Type") == "" {
			t.Fatal("tool received headers beyond the protocol allowlist")
		}
	default:
		t.Fatal("tool handler did not receive the request")
	}
}
