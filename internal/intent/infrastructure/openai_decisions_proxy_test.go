package infrastructure

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

type decisionsProxyGuard struct {
	v3TestGuard
	deny   bool
	writes int
}

func (g *decisionsProxyGuard) Write(_ context.Context, endpoint string, write func() error) (string, error) {
	g.writes++
	if endpoint != modelhttp.OpenAIDecisionsEndpoint || g.deny {
		return "denied", nil
	}
	return "", write()
}

func TestOpenAIDecisionsProxyKeepsTLSAndWriteGuard(t *testing.T) {
	for _, row := range []struct {
		name, proxyMode string
		guard, deny     bool
		redirect        bool
		wantError       bool
		wantConnect     int32
		wantDirect      int32
		wantUpstream    int32
		wantGuard       int
	}{
		{name: "probe", wantConnect: 1, wantUpstream: 1},
		{name: "live and replay", guard: true, wantConnect: 1, wantUpstream: 1, wantGuard: 1},
		{name: "revoked before first write", guard: true, deny: true, wantError: true, wantConnect: 1, wantGuard: 1},
		{name: "destination redirect", guard: true, redirect: true, wantError: true, wantConnect: 1, wantUpstream: 1, wantGuard: 1},
		{name: "no proxy for matching destination", proxyMode: "bypass", guard: true, wantDirect: 1, wantUpstream: 1, wantGuard: 1},
		{name: "proxy authentication refused", proxyMode: "reject", guard: true, wantError: true, wantConnect: 1},
		{name: "proxy redirect denied", proxyMode: "redirect", guard: true, wantError: true, wantConnect: 1},
		{name: "proxy times out", proxyMode: "timeout", guard: true, wantError: true, wantConnect: 1},
		{name: "malformed proxy denied", proxyMode: "malformed", guard: true, wantError: true},
		{name: "proxy credentials rejected locally", proxyMode: "credentials", guard: true, wantError: true},
		{name: "destination TLS verification failed", proxyMode: "untrusted", guard: true, wantError: true, wantConnect: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			var connects, direct, upstream atomic.Int32
			origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				upstream.Add(1)
				if r.Method != http.MethodPost || r.Host != "api.openai.com" || r.URL.Path != "/v1/decisions" ||
					r.Header.Get("Authorization") != "Bearer fixture-model-token" || !strings.Contains(string(body), "fixture-private-input") {
					t.Error("encrypted destination did not receive the model request")
					http.Error(w, "unexpected model request", http.StatusBadRequest)
					return
				}
				if row.redirect {
					http.Redirect(w, r, "https://other.example/redirect", http.StatusFound)
					return
				}
				io.WriteString(w, `{"answers":[{"name":"action","type":"choice","choice":"new_to_bot"}],"usage":{"input_tokens":20,"output_tokens":0}}`)
			}))
			t.Cleanup(origin.Close)

			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				connects.Add(1)
				if r.Method != http.MethodConnect || r.Host != "api.openai.com:443" ||
					r.RequestURI != "api.openai.com:443" || len(r.Header) != 0 || r.Body != http.NoBody {
					t.Error("proxy received something other than an unauthenticated CONNECT")
					http.Error(w, "invalid tunnel request", http.StatusBadRequest)
					return
				}
				switch row.proxyMode {
				case "reject":
					http.Error(w, "fixture-untrusted-proxy-response", http.StatusProxyAuthRequired)
					return
				case "redirect":
					http.Redirect(w, r, "http://other.example/proxy", http.StatusFound)
					return
				case "timeout":
					<-r.Context().Done()
					return
				}
				up, err := net.Dial("tcp", origin.Listener.Addr().String())
				if err != nil {
					t.Error(err)
					return
				}
				defer up.Close()
				conn, stream, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				if _, err := stream.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
					t.Error(err)
					return
				}
				if err := stream.Flush(); err != nil {
					t.Error(err)
					return
				}
				if prefix, err := stream.Peek(3); err != nil || len(prefix) != 3 || prefix[0] != 0x16 || prefix[1] != 0x03 {
					t.Error("proxy did not see a TLS handshake after CONNECT")
					return
				}
				copyDone := make(chan struct{})
				go func() {
					_, _ = io.Copy(up, stream)
					_ = up.Close()
					close(copyDone)
				}()
				_, _ = io.Copy(conn, up)
				_ = conn.Close()
				<-copyDone
			}))
			t.Cleanup(proxy.Close)
			proxyAddress := strings.TrimPrefix(proxy.URL, "http://")
			proxyURL := proxy.URL
			t.Setenv("NO_PROXY", "example.net")
			t.Setenv("no_proxy", "api.openai.com")
			t.Setenv("https_proxy", "http://127.0.0.1:1")
			switch row.proxyMode {
			case "bypass":
				t.Setenv("NO_PROXY", "example.net,openai.com")
			case "credentials":
				proxyURL = "http://user:fixture-proxy-token@" + proxyAddress
			case "malformed":
				proxyURL = "https://%"
			}
			t.Setenv("HTTPS_PROXY", proxyURL)

			transport := NewRequestTransport()
			transport.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				switch addr {
				case "api.openai.com:443":
					direct.Add(1)
					addr = origin.Listener.Addr().String()
				case proxyAddress:
				default:
					t.Errorf("unexpected dial destination %q", addr)
					return nil, context.Canceled
				}
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			}
			if row.proxyMode != "untrusted" {
				transport.TLSConfig = origin.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
				transport.TLSConfig.ServerName = "example.com"
			}
			client, err := NewOpenAIDecisionsClient(modelhttp.OpenAIDecisionsEndpoint, modelhttp.OpenAIDecisionsModel,
				"fixture-model-token", 2*time.Second, transport, nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			guard := &decisionsProxyGuard{deny: row.deny}
			if row.guard {
				ctx = WithRequestGuard(ctx, guard)
			}
			if row.proxyMode == "timeout" {
				call, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
				defer cancel()
				ctx = call
			}
			_, _, err = client.GroupParticipation(ctx, contracts.GroupParticipationRequest{
				State: []byte(`{"text":"fixture-private-input"}`), TriggerID: "m1",
				Choices: map[string][]string{"action": {"new_to_bot", "to_other"}},
			})
			if (err != nil) != row.wantError || connects.Load() != row.wantConnect || direct.Load() != row.wantDirect ||
				upstream.Load() != row.wantUpstream || guard.writes != row.wantGuard {
				t.Fatalf("model error=%v, CONNECT=%d, direct dial=%d, origin=%d, guard=%d",
					err, connects.Load(), direct.Load(), upstream.Load(), guard.writes)
			}
			if row.proxyMode == "timeout" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("tunnel did not report the caller timeout: %v", err)
			}
			if row.guard && (guard.completions != 1 || guard.written != (row.wantUpstream > 0) || guard.partial || guard.uncertain) {
				t.Fatalf("incorrect first write accounting: %+v", guard)
			}
			if err != nil && (strings.Contains(err.Error(), "fixture-") || strings.Contains(err.Error(), proxyAddress)) {
				t.Fatal("failure exposed private input, credentials or proxy detail")
			}
		})
	}
}

func TestOpenAIDecisionsProxyLeavesOtherSemanticRequestsDirect(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "example.net")
	transport := NewRequestTransport()
	addr := make(chan string, 1)
	transport.Dial = func(_ context.Context, _ string, address string) (net.Conn, error) {
		addr <- address
		return nil, errors.New("fixture direct dial")
	}
	guard := &decisionsProxyGuard{}
	req, err := http.NewRequestWithContext(WithRequestGuard(t.Context(), guard), http.MethodPost,
		modelhttp.OpenAIDecisionsEndpoint, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = transport.RoundTrip(req)
	if err == nil || err.Error() != "fixture direct dial" || <-addr != "api.openai.com:443" || guard.writes != 0 {
		t.Fatalf("non-Decisions request changed transport or recorded a write: %v", err)
	}
}
