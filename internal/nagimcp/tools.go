package nagimcp

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/version"
)

const (
	capabilitiesTool  = "nagi_capabilities"
	evaluateTool      = "nagi_intent_evaluate"
	regressionTool    = "nagi_intent_regression"
	replyPreviewTool  = "nagi_reply_preview"
	evaluationTimeout = 45 * time.Second
)

var (
	errInvalidArguments = errors.New("invalid synthetic arguments")
	errUnavailable      = errors.New("synthetic preview unavailable")
	errCanceled         = errors.New("MCP tool call canceled")
	errTimedOut         = errors.New("MCP tool call timed out")
	errToolFailed       = errors.New("MCP tool call failed")
	errBusy             = errors.New("MCP is busy")
)

type capabilities struct {
	SyntheticOnly bool     `json:"synthetic_only"`
	SendsMessages bool     `json:"sends_messages"`
	Tools         []string `json:"tools"`
}

// NewServer exposes the synthetic use cases through the MCP tool contract.
// NewServer 通过 MCP 工具契约公开虚构会话用例。
func NewServer(preview intent.SyntheticPreview) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "nagi", Version: version.Version}, &mcp.ServerOptions{
		Logger:       slog.New(slog.DiscardHandler),
		Capabilities: &mcp.ServerCapabilities{},
	})
	mcp.AddTool(server, tool(capabilitiesTool, "Inspect Nagi's fictional-conversation capabilities.", false), func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, capabilities, error) {
		return nil, capabilities{SyntheticOnly: true, Tools: []string{capabilitiesTool, evaluateTool, regressionTool, replyPreviewTool}}, nil
	})
	register(server, evaluateTool, "Evaluate Nagi's intent decision on one fictional conversation using the configured model provider.", func(ctx context.Context, c intent.SyntheticCase) (intent.SyntheticDecision, error) {
		if preview == nil {
			return intent.SyntheticDecision{}, intent.ErrSyntheticUnavailable
		}
		return preview.Evaluate(ctx, c)
	})
	register(server, replyPreviewTool, "Use the configured model provider to preview a reply for one fictional conversation without sending it.", func(ctx context.Context, c intent.SyntheticCase) (intent.SyntheticReply, error) {
		if preview == nil {
			return intent.SyntheticReply{}, intent.ErrSyntheticUnavailable
		}
		return preview.ReplyPreview(ctx, c)
	})
	register(server, regressionTool, "Use the configured model provider to run a regression on a built-in dataset or fictional cases.", func(ctx context.Context, input intent.SyntheticRegressionRequest) (intent.SyntheticRegression, error) {
		if preview == nil {
			return intent.SyntheticRegression{}, intent.ErrSyntheticUnavailable
		}
		return preview.Regression(ctx, input)
	})
	slots := make(chan struct{}, maxConcurrent)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, resultErr error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				return failedTool(errBusy), nil
			}
			// Older stateless MCP sessions preserve request values but detach cancellation.
			// 旧版无状态 MCP 会话保留请求值，但与 HTTP 请求取消解耦。
			timeout := evaluationTimeout
			if !mcp.HasParams(req) {
				return failedTool(errInvalidArguments), nil
			}
			call := req.(*mcp.CallToolRequest)
			if call.Params.Name == regressionTool {
				timeout = toolTimeout
			}
			callCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			if httpCtx, ok := ctx.Value(httpRequestContextKey{}).(context.Context); ok {
				stop := context.AfterFunc(httpCtx, cancel)
				defer stop()
			}
			defer func() {
				if recover() != nil {
					result, resultErr = failedTool(errToolFailed), nil
				}
			}()
			result, err := next(callCtx, method, req)
			if err != nil {
				return failedTool(errToolFailed), nil
			}
			if failed, ok := result.(*mcp.CallToolResult); ok && failed.IsError {
				return sanitizeToolError(failed), nil
			}
			return result, nil
		}
	})
	return server
}

func tool(name, description string, openWorld bool) *mcp.Tool {
	return &mcp.Tool{
		Name: name, Description: description,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}
}

func register[In, Out any](server *mcp.Server, name, description string, run func(context.Context, In) (Out, error)) {
	mcp.AddTool(server, tool(name, description, true), func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		out, err := run(ctx, in)
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			err = errTimedOut
		case errors.Is(ctx.Err(), context.Canceled):
			err = errCanceled
		case errors.Is(err, intent.ErrInvalidSyntheticCase):
			err = errInvalidArguments
		case errors.Is(err, intent.ErrSyntheticUnavailable):
			err = errUnavailable
		case err != nil:
			err = errToolFailed
		}
		return nil, out, err
	})
}

func failedTool(err error) *mcp.CallToolResult {
	var result mcp.CallToolResult
	result.SetError(err)
	return &result
}

func sanitizeToolError(result *mcp.CallToolResult) *mcp.CallToolResult {
	if len(result.Content) == 1 {
		if msg, ok := result.Content[0].(*mcp.TextContent); ok {
			for _, allowed := range []error{errInvalidArguments, errUnavailable, errCanceled, errTimedOut, errToolFailed, errBusy} {
				if msg.Text == allowed.Error() {
					return failedTool(allowed)
				}
			}
		}
	}
	return failedTool(errInvalidArguments)
}
