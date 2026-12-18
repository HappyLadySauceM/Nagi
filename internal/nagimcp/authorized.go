package nagimcp

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	intent "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
)

type inboundListArgs struct {
	BotID       string `json:"bot_id"`
	Kind        string `json:"kind"`
	TargetID    string `json:"target_id"`
	SenderID    string `json:"sender_id"`
	BeforeRowID string `json:"before_row_id,omitempty"`
}

type inboundEvaluateArgs struct {
	RowID        string `json:"row_id"`
	PreviewReply bool   `json:"preview_reply,omitempty"`
}

type toolResult[Out any] struct {
	turn    access.Dialogue
	output  Out
	usage   access.Usage
	outcome access.Outcome
	recheck intent.InboundRecheck
	err     error
}

func registerAuthorized[In, Out any](
	server *mcp.Server, name access.Tool, description string, openWorld bool,
	run func(context.Context, access.Principal, In) toolResult[Out],
) {
	mcp.AddTool(server, tool(string(name), description, openWorld), func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		invocation, ok := ctx.Value(invocationContextKey{}).(*bool)
		if ok {
			*invocation = true
		}
		principal, ok := ctx.Value(principalContextKey{}).(access.Principal)
		if !ok {
			return nil, nil, errDenied
		}
		result := run(ctx, principal, in)
		if result.err != nil {
			return nil, nil, publicError(result.err)
		}
		return nil, result.output, nil
	})
}

func authorize[Out any](
	ctx context.Context, auth access.Access, p access.Principal, tool access.Tool, tuple *access.Scope,
	required []access.Permission, run func(context.Context, access.Call) toolResult[Out],
) (result toolResult[Out]) {
	call, err := auth.Begin(ctx, p, tool, tuple, required...)
	if err != nil {
		return toolResult[Out]{err: err}
	}
	finished := false
	defer func() {
		if !finished {
			_ = call.Finish(ctx, access.Failed, result.usage)
		}
	}()
	if run == nil {
		result.err = access.ErrDenied
	} else if err := call.Check(ctx); err != nil {
		result.err = err
	} else {
		result = run(ctx, call)
	}
	if result.err == nil && result.recheck != nil {
		result.err = result.recheck(ctx)
	}
	if ctx.Err() != nil {
		result.err = ctx.Err()
	}
	outcome := result.outcome
	if result.err != nil || outcome == "" {
		outcome = toolOutcome(result.err)
	}
	if outcome == access.Succeeded && result.err == nil {
		call.RecordTurn(result.turn)
	}
	err = call.Finish(ctx, outcome, result.usage)
	finished = true
	if err != nil {
		return toolResult[Out]{err: err}
	}
	if result.err != nil {
		return toolResult[Out]{err: result.err}
	}
	if err = call.Check(ctx); err == nil && result.recheck != nil {
		err = result.recheck(ctx)
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		if discardErr := call.Discard(ctx, toolOutcome(err)); discardErr != nil {
			return toolResult[Out]{err: access.ErrUnavailable}
		}
		return toolResult[Out]{err: err}
	}
	return result
}

func authorizeSynthetic[Out any](ctx context.Context, auth access.Access, p access.Principal, tool access.Tool,
	run func(context.Context) toolResult[Out]) toolResult[Out] {
	return authorize(ctx, auth, p, tool, nil, nil, func(ctx context.Context, call access.Call) toolResult[Out] {
		ctx = intent.WithSyntheticDispatchCheck(ctx, func(ctx context.Context) error { return call.Check(ctx) })
		return run(ctx)
	})
}

func rejectReal[Out any](ctx context.Context, auth access.Access, p access.Principal, tool access.Tool) toolResult[Out] {
	return authorize[Out](ctx, auth, p, tool, nil, nil, nil)
}

func registerInbound(server *mcp.Server, auth access.Access, source intent.InboundPreviewSource, inbound intent.InboundPreview) {
	registerAuthorized(server, access.InboundList, "List inbound message row IDs in one authorized conversation and sender scope.", false,
		func(ctx context.Context, p access.Principal, in inboundListArgs) toolResult[intent.InboundPage] {
			tuple := access.Scope{BotID: parseID(in.BotID), Kind: in.Kind, TargetID: parseID(in.TargetID), SenderID: parseID(in.SenderID)}
			if !p.Has(access.RealInbound) || !slices.Contains(p.Scopes, tuple) {
				return rejectReal[intent.InboundPage](ctx, auth, p, access.InboundList)
			}
			return authorize(ctx, auth, p, access.InboundList, &tuple, nil,
				func(ctx context.Context, _ access.Call) toolResult[intent.InboundPage] {
					before := parseID(in.BeforeRowID)
					if in.BeforeRowID != "" && before == 0 {
						return toolResult[intent.InboundPage]{err: errInvalidArguments}
					}
					if source == nil {
						return toolResult[intent.InboundPage]{err: access.ErrUnavailable}
					}
					page, err := source.ListInbound(ctx, tuple, before, 32)
					return toolResult[intent.InboundPage]{output: page, turn: access.Dialogue{Question: "列出可用的入站消息", Answer: countAnswer(len(page.Items), "条消息")}, err: err}
				})
		})
	registerAuthorized(server, access.InboundEvaluate, "Use the configured models to evaluate an authorized inbound message by row ID.", true,
		func(ctx context.Context, p access.Principal, in inboundEvaluateArgs) toolResult[intent.InboundEvaluation] {
			id := parseID(in.RowID)
			if id == 0 || !p.Has(access.RealInbound) || len(p.Scopes) == 0 ||
				(in.PreviewReply && (!p.Has(access.GenerateReply) || !p.Has(access.RealContextReply))) {
				return rejectReal[intent.InboundEvaluation](ctx, auth, p, access.InboundEvaluate)
			}
			if source == nil || inbound == nil {
				return toolResult[intent.InboundEvaluation]{err: access.ErrUnavailable}
			}
			tuple, err := source.ResolveInbound(ctx, id, p.Scopes)
			if err != nil || !slices.Contains(p.Scopes, tuple) {
				result := rejectReal[intent.InboundEvaluation](ctx, auth, p, access.InboundEvaluate)
				if errors.Is(result.err, access.ErrDenied) && err != nil && !errors.Is(err, access.ErrDenied) {
					result.err = err
				}
				return result
			}
			var required []access.Permission
			if in.PreviewReply {
				required = []access.Permission{access.GenerateReply, access.RealContextReply}
			}
			return authorize(ctx, auth, p, access.InboundEvaluate, &tuple, required,
				func(ctx context.Context, call access.Call) toolResult[intent.InboundEvaluation] {
					result, recheck, err := inbound.EvaluateInbound(ctx, p, call, tuple, id, in.PreviewReply)
					if !in.PreviewReply {
						result.Reply = ""
					}
					outcome := decisionOutcome(result.PreviewStatus == "generation_failed", result.ReviewStatus)
					return toolResult[intent.InboundEvaluation]{output: result, turn: inboundTurn(id, result), usage: result.Usage, outcome: outcome, recheck: recheck, err: err}
				})
		})
}

func parseID(id string) int64 {
	value, err := strconv.ParseInt(id, 10, 64)
	if err != nil || value <= 0 || strconv.FormatInt(value, 10) != id {
		return 0
	}
	return value
}

func toolOutcome(err error) access.Outcome {
	switch {
	case err == nil:
		return access.Succeeded
	case errors.Is(err, access.ErrDenied):
		return access.Denied
	case errors.Is(err, context.Canceled):
		return access.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return access.TimedOut
	case errors.Is(err, errInvalidArguments), errors.Is(err, intent.ErrInvalidSyntheticCase):
		return access.Invalid
	default:
		return access.Failed
	}
}

func publicError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return errCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return errTimedOut
	case errors.Is(err, intent.ErrInvalidSyntheticCase), errors.Is(err, errInvalidArguments):
		return errInvalidArguments
	case errors.Is(err, intent.ErrSyntheticUnavailable), errors.Is(err, access.ErrUnavailable):
		return errUnavailable
	case errors.Is(err, access.ErrDenied), errors.Is(err, access.ErrUnauthorized):
		return errDenied
	default:
		return errToolFailed
	}
}

func modelUsage(calls ...*intent.SyntheticModelCall) access.Usage {
	var usage access.Usage
	inputComplete, outputComplete := true, true
	var inputs, outputs int64
	for _, call := range calls {
		if call == nil || call.Requests == 0 {
			continue
		}
		usage.Requests += int64(call.Requests)
		if call.InputTokens == nil {
			inputComplete = false
		} else {
			inputs += *call.InputTokens
		}
		if call.OutputTokens == nil {
			outputComplete = false
		} else {
			outputs += *call.OutputTokens
		}
	}
	if usage.Requests != 0 && inputComplete {
		usage.InputTokens = &inputs
	}
	if usage.Requests != 0 && outputComplete {
		usage.OutputTokens = &outputs
	}
	return usage
}

func decisionOutcome(failed bool, review string, calls ...*intent.SyntheticModelCall) access.Outcome {
	for _, call := range calls {
		failed = failed || (call != nil && call.Failure != "")
	}
	if failed || review == "timeout" || review == "unavailable" || review == "invalid_answer" {
		return access.Failed
	}
	return access.Succeeded
}
