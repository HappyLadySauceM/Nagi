package nagimcp

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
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
	errInvalidArguments = errors.New("invalid MCP tool arguments")
	errDenied           = errors.New("MCP permission denied")
	errUnavailable      = errors.New("MCP tool unavailable")
	errCanceled         = errors.New("MCP tool call canceled")
	errTimedOut         = errors.New("MCP tool call timed out")
	errToolFailed       = errors.New("MCP tool call failed")
	errBusy             = errors.New("MCP is busy")
)

type capabilities struct {
	Sources       []access.Scope `json:"search_sources,omitempty"`
	SyntheticOnly bool           `json:"synthetic_only"`
	SendsMessages bool           `json:"sends_messages"`
	Tools         []string       `json:"tools"`
}

type invocationContextKey struct{}

// NewServer exposes tools guarded by persisted MCP client grants.
// NewServer 通过持久化的 MCP 客户端授权公开各工具。
func NewServer(preview intent.SyntheticPreview, auth access.Access, source intent.InboundPreviewSource, inbound intent.InboundPreview) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "nagi", Version: version.Version}, &mcp.ServerOptions{
		Logger:       slog.New(slog.DiscardHandler),
		Capabilities: &mcp.ServerCapabilities{},
	})
	registerAuthorized(server, access.Capabilities, "Inspect Nagi's preview capabilities.", false,
		func(ctx context.Context, p access.Principal, _ struct{}) toolResult[capabilities] {
			return authorize(ctx, auth, p, access.Capabilities, nil, nil, func(context.Context, access.Call) toolResult[capabilities] {
				out := capabilities{SyntheticOnly: !p.Has(access.RealInbound) || len(p.Scopes) == 0, Tools: availableTools(p)}
				if p.Has(access.MessageSearch) && len(p.Scopes) > 0 {
					out.Sources = slices.Clone(p.Scopes)
					out.SyntheticOnly = false
				}
				return toolResult[capabilities]{turn: access.Dialogue{Question: "我能用哪些功能？", Answer: countAnswer(len(out.Tools), "项可用工具")}, output: out}
			})
		})
	registerAuthorized(server, access.IntentEvaluate, "Evaluate a fictional conversation and return the recipient, verified memory subjects, and mention roles using fictional aliases.", true,
		func(ctx context.Context, p access.Principal, in intent.SyntheticCase) toolResult[intent.SyntheticDecision] {
			return authorizeSynthetic(ctx, auth, p, access.IntentEvaluate, func(ctx context.Context) toolResult[intent.SyntheticDecision] {
				if preview == nil {
					return toolResult[intent.SyntheticDecision]{err: intent.ErrSyntheticUnavailable}
				}
				out, err := preview.Evaluate(ctx, in)
				outcome := decisionOutcome(out.Status == "failed", out.ReviewStatus, out.FirstCall, out.ReviewCall)
				return toolResult[intent.SyntheticDecision]{output: out, turn: syntheticTurn(in, out, ""), usage: modelUsage(out.FirstCall, out.ReviewCall), outcome: outcome, err: err}
			})
		})
	registerAuthorized(server, access.ReplyPreview, "Preview a reply for a fictional conversation without sending it. Optional synthetic_memories are filtered by subject, kind and visibility.", true,
		func(ctx context.Context, p access.Principal, in intent.SyntheticCase) toolResult[intent.SyntheticReply] {
			return authorizeSynthetic(ctx, auth, p, access.ReplyPreview, func(ctx context.Context) toolResult[intent.SyntheticReply] {
				if preview == nil {
					return toolResult[intent.SyntheticReply]{err: intent.ErrSyntheticUnavailable}
				}
				out, err := preview.ReplyPreview(ctx, in)
				outcome := decisionOutcome(out.Status == "decision_failed" || out.Status == "generation_failed",
					out.Decision.ReviewStatus, out.Decision.FirstCall, out.Decision.ReviewCall, out.Generation)
				return toolResult[intent.SyntheticReply]{output: out, turn: syntheticTurn(in, out.Decision, out.Text), usage: modelUsage(out.Decision.FirstCall, out.Decision.ReviewCall, out.Generation), outcome: outcome, err: err}
			})
		})
	registerAuthorized(server, access.IntentRegression, "Use the configured model provider to run a regression on a built-in dataset or fictional cases.", true,
		func(ctx context.Context, p access.Principal, in intent.SyntheticRegressionRequest) toolResult[intent.SyntheticRegression] {
			return authorizeSynthetic(ctx, auth, p, access.IntentRegression, func(ctx context.Context) toolResult[intent.SyntheticRegression] {
				if preview == nil {
					return toolResult[intent.SyntheticRegression]{err: intent.ErrSyntheticUnavailable}
				}
				out, err := preview.Regression(ctx, in)
				var calls []*intent.SyntheticModelCall
				outcome := access.Succeeded
				for _, row := range out.Results {
					calls = append(calls, row.FirstCall, row.ReviewCall)
					rowOutcome := decisionOutcome(row.Status == "failed", row.ReviewStatus, row.FirstCall, row.ReviewCall)
					if rowOutcome == access.Failed {
						outcome = rowOutcome
					}
				}
				return toolResult[intent.SyntheticRegression]{output: out, turn: access.Dialogue{Question: "批量检查对话判断", Answer: countAnswer(out.Valid, "条有效") + "，" + countAnswer(out.Failed, "条失败")}, usage: modelUsage(calls...), outcome: outcome, err: err}
			})
		})
	registerInbound(server, auth, source, inbound)
	registerSearch(server, auth, source)
	slots := make(chan struct{}, maxConcurrent)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, resultErr error) {
			if method == "tools/list" {
				result, err := next(ctx, method, req)
				list, ok := result.(*mcp.ListToolsResult)
				p, authenticated := ctx.Value(principalContextKey{}).(access.Principal)
				if !ok || !authenticated || err != nil {
					return result, err
				}
				allowed := availableTools(p)
				list.Tools = slices.DeleteFunc(list.Tools, func(tool *mcp.Tool) bool { return !slices.Contains(allowed, tool.Name) })
				return list, nil
			}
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
			deadline := time.Now().Add(timeout)
			httpCtx, _ := ctx.Value(httpRequestContextKey{}).(context.Context)
			if httpCtx != nil {
				if httpDeadline, exists := httpCtx.Deadline(); exists && httpDeadline.Before(deadline) {
					deadline = httpDeadline
				}
			}
			callCtx, cancel := context.WithDeadline(ctx, deadline)
			defer cancel()
			if httpCtx != nil {
				stop := context.AfterFunc(httpCtx, func() {
					if errors.Is(httpCtx.Err(), context.Canceled) {
						cancel()
					}
				})
				defer stop()
			}
			defer func() {
				if recover() != nil {
					result, resultErr = failedTool(errToolFailed), nil
				}
			}()
			entered := false
			callCtx = context.WithValue(callCtx, invocationContextKey{}, &entered)
			result, err := next(callCtx, method, req)
			if !entered {
				if p, ok := callCtx.Value(principalContextKey{}).(access.Principal); ok {
					started, auditErr := auth.Begin(callCtx, p, access.Tool(call.Params.Name), nil)
					if auditErr != nil && !errors.Is(auditErr, access.ErrDenied) {
						return failedTool(publicError(auditErr)), nil
					}
					if started != nil {
						if auditErr := started.Finish(callCtx, access.Invalid, access.Usage{}); auditErr != nil {
							return failedTool(publicError(auditErr)), nil
						}
					}
				}
				return failedTool(errInvalidArguments), nil
			}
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

func availableTools(p access.Principal) []string {
	names := []string{capabilitiesTool}
	if p.Has(access.SyntheticEvaluate) {
		names = append(names, evaluateTool)
		if p.Has(access.Regression) {
			names = append(names, regressionTool)
		}
		if p.Has(access.GenerateReply) {
			names = append(names, replyPreviewTool)
		}
	}
	if p.Has(access.RealInbound) && len(p.Scopes) != 0 {
		names = append(names, string(access.InboundList), string(access.InboundEvaluate))
	}
	if p.Has(access.MessageSearch) && len(p.Scopes) > 0 {
		names = append(names, string(access.SearchMessages))
	}
	return names
}

func failedTool(err error) *mcp.CallToolResult {
	var result mcp.CallToolResult
	result.SetError(err)
	return &result
}

func sanitizeToolError(result *mcp.CallToolResult) *mcp.CallToolResult {
	if len(result.Content) == 1 {
		if msg, ok := result.Content[0].(*mcp.TextContent); ok {
			for _, allowed := range []error{errInvalidArguments, errUnavailable, errDenied, errCanceled, errTimedOut, errToolFailed, errBusy} {
				if msg.Text == allowed.Error() {
					return failedTool(allowed)
				}
			}
		}
	}
	return failedTool(errInvalidArguments)
}
