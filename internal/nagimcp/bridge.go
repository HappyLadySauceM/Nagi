package nagimcp

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/version"
)

const defaultEndpoint = "http://127.0.0.1:5080" + Path

// RunStdio forwards the local MCP tool calls to the configured Nagi backend.
// RunStdio 把本机 MCP 工具调用转发给配置的 Nagi 后端。
func RunStdio(ctx context.Context, endpoint, token string) error {
	value, ok := strings.CutPrefix(token, access.TokenPrefix)
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if !ok || len(value) != 43 || err != nil || len(decoded) != 32 {
		return errors.New("NAGI_MCP_TOKEN must be an MCP client credential")
	}
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	u, err := parseTrustedURL(endpoint)
	if err != nil || u.EscapedPath() != Path {
		return errors.New("NAGI_MCP_URL must be an HTTPS or loopback HTTP URL ending in /mcp")
	}

	network := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second,
		IdleConnTimeout:     30 * time.Second,
	}
	defer network.CloseIdleConnections()
	client := mcp.NewClient(&mcp.Implementation{Name: "nagi-mcp", Version: version.Version}, &mcp.ClientOptions{
		Logger: slog.New(slog.DiscardHandler),
	})
	connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	// Keep tools/list uncached so each request sees the upstream auth policy.
	// 不缓存工具列表，使每次请求都使用后端的当前授权策略。
	upstream, err := client.Connect(connectCtx, &mcp.StreamableClientTransport{
		Endpoint:             u.String(),
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
		HTTPClient: &http.Client{
			Transport: bearerTransport{next: network, token: token},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Timeout: transportTimeout,
		},
	}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	cancel()
	if err != nil {
		return errors.New("cannot connect to the Nagi MCP endpoint")
	}
	defer upstream.Close()

	server := mcp.NewServer(&mcp.Implementation{Name: "nagi-mcp", Version: version.Version}, &mcp.ServerOptions{
		Logger:       slog.New(slog.DiscardHandler),
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	slots := make(chan struct{}, maxConcurrent)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(callCtx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			switch method {
			case "tools/list":
				list := req.(*mcp.ListToolsRequest)
				listCtx, cancel := context.WithTimeout(callCtx, 10*time.Second)
				defer cancel()
				params := &mcp.ListToolsParams{}
				if list.Params != nil {
					params.Cursor = list.Params.Cursor
				}
				result, err := upstream.ListTools(listCtx, params)
				if err != nil {
					return nil, errUnavailable
				}
				return result, nil
			case "tools/call":
				if !mcp.HasParams(req) {
					return failedTool(errInvalidArguments), nil
				}
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
				default:
					return failedTool(errBusy), nil
				}
				call := req.(*mcp.CallToolRequest)
				callCtx, cancel := context.WithTimeout(callCtx, transportTimeout)
				defer cancel()
				stop := context.AfterFunc(ctx, cancel)
				defer stop()
				result, err := upstream.CallTool(callCtx, &mcp.CallToolParams{Name: call.Params.Name, Arguments: call.Params.Arguments})
				if err != nil {
					return failedTool(errToolFailed), nil
				}
				if result.IsError {
					return sanitizeToolError(result), nil
				}
				return result, nil
			default:
				return next(callCtx, method, req)
			}
		}
	})
	if err := server.Run(ctx, &mcp.StdioTransport{MaxLineLength: maxRequestBytes}); err != nil && !errors.Is(err, context.Canceled) {
		return errors.New("Nagi MCP stdio connection failed")
	}
	return nil
}

type bearerTransport struct {
	next  http.RoundTripper
	token string
}

func (t bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	request := r.Clone(r.Context())
	request.Header.Set("Authorization", "Bearer "+t.token)
	return t.next.RoundTrip(request)
}
