package nagimcp

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	Path      = "/mcp"
	TokenEnv  = "NAGI_MCP_TOKEN"
	URLEnv    = "NAGI_MCP_URL"
	OriginEnv = "NAGI_MCP_ORIGIN"

	maxRequestBytes  = 256 << 10
	maxConcurrent    = 4
	toolTimeout      = 6 * time.Minute
	transportTimeout = toolTimeout + 5*time.Second
)

type httpRequestContextKey struct{}

// Mount adds the MCP endpoint outside the management handler's authentication and logging.
// Mount 将 MCP 端点接在管理处理器的鉴权与日志链之外。
func Mount(management http.Handler, server *mcp.Server, token, origin, adminToken, researchToken string) (http.Handler, error) {
	if token == "" {
		return management, nil
	}
	if !validToken(token) || token == adminToken || token == researchToken {
		return nil, errors.New("NAGI_MCP_TOKEN must be a separate bearer credential of at least 32 characters")
	}
	if origin != "" {
		u, err := parseTrustedURL(origin)
		if err != nil || u.Path != "" || u.RawPath != "" || u.String() != origin {
			return nil, errors.New("invalid NAGI_MCP_ORIGIN")
		}
	}

	digest := sha256.Sum256([]byte(token))
	isMCPToken := func(auth string) bool {
		scheme, credential, ok := strings.Cut(auth, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			return false
		}
		got := sha256.Sum256([]byte(credential))
		return subtle.ConstantTimeCompare(got[:], digest[:]) == 1
	}
	streamable := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Logger:                       slog.New(slog.DiscardHandler),
		Stateless:                    true,
		JSONResponse:                 true,
		MaxRequestBodyBytes:          maxRequestBytes,
		PropagateRequestCancellation: true,
	})
	slots := make(chan struct{}, maxConcurrent)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Values("Authorization")
		if r.URL.EscapedPath() != Path {
			for _, value := range auth {
				if isMCPToken(value) {
					http.Error(w, "Unauthorized", http.StatusUnauthorized)
					return
				}
			}
			management.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		defer func() {
			if recover() != nil {
				http.Error(w, "MCP request failed", http.StatusInternalServerError)
			}
		}()
		if r.TLS == nil && !localRequest(r) {
			http.Error(w, "HTTPS required", http.StatusForbidden)
			return
		}
		origins := r.Header.Values("Origin")
		if len(origins) != 0 && (origin == "" || len(origins) != 1 || origins[0] != origin) {
			http.Error(w, "Forbidden origin", http.StatusForbidden)
			return
		}
		if len(auth) != 1 || !isMCPToken(auth[0]) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if r.ContentLength > maxRequestBytes {
			http.Error(w, "Request too large", http.StatusRequestEntityTooLarge)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "MCP is busy", http.StatusTooManyRequests)
			return
		}
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(transportTimeout))
		ctx, cancel := context.WithTimeout(r.Context(), toolTimeout)
		defer cancel()
		request := r.Clone(context.WithValue(ctx, httpRequestContextKey{}, ctx))
		request.Header = make(http.Header)
		for _, name := range []string{"Accept", "Content-Type", "Mcp-Protocol-Version", "Mcp-Method", "Mcp-Name"} {
			for _, value := range r.Header.Values(name) {
				request.Header.Add(name, value)
			}
		}
		streamable.ServeHTTP(w, request)
	}), nil
}

func localRequest(r *http.Request) bool {
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !loopbackIP(remote) {
		return false
	}
	host := r.Host
	if value, _, err := net.SplitHostPort(host); err == nil {
		host = value
	}
	return loopbackHostname(strings.Trim(host, "[]"))
}

func loopbackIP(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func loopbackHostname(host string) bool {
	return strings.EqualFold(host, "localhost") || loopbackIP(host)
}

func parseTrustedURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery ||
		strings.Contains(raw, "#") || (u.Scheme != "https" && (u.Scheme != "http" || !loopbackHostname(u.Hostname()))) {
		return nil, errors.New("MCP URL requires HTTPS or loopback HTTP")
	}
	return u, nil
}

func validToken(token string) bool {
	if len(token) < 32 || len(token) > 256 {
		return false
	}
	for _, c := range token {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._~+/-=", c) {
			return false
		}
	}
	return true
}
