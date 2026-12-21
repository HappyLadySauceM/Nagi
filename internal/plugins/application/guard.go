// Guard enforces server-side authorization, timeouts and size limits around
// every tool invocation; the model never decides permissions.
// Guard 在每次工具调用外层强制服务端授权、超时与大小限制；
// 权限从不由模型决定。
package application

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	auditcontracts "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	outboundcontracts "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	"github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
)

// Tool execution statuses recorded on spans and returned to the model.
// 工具执行状态，写入 span 并回给模型。
const (
	StatusOK       = "ok"
	StatusDenied   = "denied"
	StatusTimeout  = "timeout"
	StatusTooLarge = "too_large"
	StatusError    = "error"
)

// Scope is the per-message security context of one agent run; it is injected
// by the reply pipeline and never enters the prompt.
// Scope 是单次 Agent 运行的消息级安全上下文；由回复流水线注入，
// 绝不进入提示词。
type Scope struct {
	ClaimToken        string
	MessageID         int64
	ResourceToolsOnly bool
	AllowHistoryRead  bool
	AllowMemoryRead   bool
	AllowMemoryWrite  bool
	AuthorizeHistory  func(context.Context) error
	Reauthorize       func(context.Context, contracts.ToolDescriptor) error
	BotID             int64
	// JobID identifies the message job that produced this run; sending tools
	// write their delivery records against it.
	// JobID 标识产生本次运行的消息任务；发送类工具据此写投递记录。
	JobID          int64
	ConversationID string
	Kind           string
	TargetID       int64
	SenderID       int64
	// Permissions is the granted permission set of this run, resolved from the
	// scope policy; it is never derived from the tool snapshot itself.
	// Permissions 是本次运行已授予的权限集合，来自作用域策略，
	// 绝不由工具快照自行推导。
	Permissions map[string]bool
	// Record receives the terminal state of every tool execution; nil disables
	// reporting.
	// Record 接收每次工具执行的终态；nil 表示不上报。
	Record         contracts.RunRecorder
	Timeout        time.Duration
	MaxResultBytes int
}

type scopeKey struct{}

// WithScope attaches the security context to the run context.
// WithScope 把安全上下文附加到运行 ctx。
func WithScope(ctx context.Context, scope Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope)
}

// ScopeFrom reads the security context; a missing scope denies every tool.
// ScopeFrom 读取安全上下文；缺失时拒绝所有工具。
func ScopeFrom(ctx context.Context) (Scope, bool) {
	scope, ok := ctx.Value(scopeKey{}).(Scope)
	return scope, ok
}

// ConsentReplyTool identifies tools whose derived output goes through the group delivery gate.
// ConsentReplyTool 识别使用群聊派发闸门发送派生回复的工具。
func ConsentReplyTool(id string) bool {
	return id == "qq.send_msg" || id == "qq.send_group_msg"
}

// Guard wraps one tool invocation with authorization and resource limits.
// Failures are returned as text so the model can explain them; they never
// become a larger permission or a hard agent crash.
// Guard 为一次工具调用包上授权与资源限制。失败以文本返回，
// 模型可以解释原因，既不会扩大权限，也不会让 Agent 直接崩溃。
func Guard(scope Scope, descriptor contracts.ToolDescriptor, invoke contracts.InvokeFunc) contracts.InvokeFunc {
	// Each guard belongs to one tool in one run. Check permissions even on a cache hit.
	// 每个守卫只服务一次生成中的一个工具，命中缓存也先复查权限。
	if scope.ResourceToolsOnly && descriptor.ReadOnly && !descriptor.SideEffect && !descriptor.Sensitive && !descriptor.ReplyCurrent {
		invoke = reuseRead(invoke, scope.MaxResultBytes)
	}
	return func(ctx context.Context, argumentsInJSON string) (string, error) {
		if scope.ResourceToolsOnly && (descriptor.ID == contracts.MemorySearchToolID || descriptor.ID == contracts.HistorySearchToolID) {
			observability.SuppressContent(ctx)
		}
		if memory.CrossGroupReadUsed(ctx) {
			observability.SuppressContent(ctx)
		}
		if descriptor.Sensitive {
			ctx = observability.WithContentState(ctx)
		}
		ctx, span := tracer().Start(ctx, "nagi.tool")
		defer span.End()
		span.SetAttributes(attribute.String("nagi.tool_id", descriptor.ID))
		var traceInput any
		if !descriptor.Sensitive {
			traceInput = map[string]any{"tool": descriptor.ID, "arguments": toolArguments(argumentsInJSON)}
		}
		observability.RecordObservationSecure(ctx, span, "langfuse.observation.input", traceInput)
		auditInput := map[string]any{"tool": descriptor.ID, "permission": descriptor.Permission, "sensitive": descriptor.Sensitive, "read_only": descriptor.ReadOnly}
		slot := ""
		if descriptor.ID == "qq.send_msg" && !memory.CrossGroupReadUsed(ctx) {
			slot = ExplicitSendSlot(ctx, scope.ClaimToken)
			if slot != "" {
				auditInput["outbound_slot"] = slot
			}
		}
		if !descriptor.Sensitive && observability.ContentEnabled() && !observability.ContentSuppressed(ctx) {
			auditInput["arguments"] = toolArguments(argumentsInJSON)
		} else {
			auditInput["content_redacted"] = "observability_export_disabled"
		}
		auditEvent, auditErr := auditcontracts.StartEvent(ctx, "tool.execute", auditInput)
		if auditErr != nil {
			return "", auditErr
		}
		started := time.Now()
		invoked := false
		complete := func(status string, bytes int, text string, resultCodes ...string) (string, error) {
			result, err := finish(ctx, span, scope, descriptor, started, status, bytes, text, resultCodes...)
			if err != nil {
				return result, err
			}
			auditStatus, code := "succeeded", ""
			switch status {
			case StatusDenied:
				auditStatus = "denied"
			case StatusError, StatusTimeout, StatusTooLarge:
				auditStatus = "failed"
			}
			if len(resultCodes) > 0 {
				code = resultCodes[0]
			}
			auditOutput := map[string]any{"status": status, "bytes": bytes}
			if slot != "" && status == StatusOK {
				var receipt struct {
					Sequence int    `json:"sequence"`
					Status   string `json:"status"`
					Data     struct {
						MessageID int64 `json:"message_id"`
					} `json:"data"`
				}
				if json.Unmarshal([]byte(text), &receipt) == nil && receipt.Sequence > 0 && receipt.Status == "sent" && receipt.Data.MessageID != 0 {
					auditOutput["outbound_receipt"] = map[string]any{"sequence": receipt.Sequence, "status": receipt.Status, "message_id": receipt.Data.MessageID}
				}
			}
			if observability.ContentEnabled() && !observability.ContentSuppressed(ctx) {
				auditOutput["result"] = text
			} else {
				auditOutput["content_redacted"] = "observability_export_disabled"
			}
			if auditErr := auditcontracts.FinishEvent(ctx, auditEvent, auditStatus, code, auditOutput); auditErr != nil {
				if invoked && !descriptor.ReadOnly {
					return result, auditcontracts.UnsafeToRetry("tool.execute", auditErr)
				}
				return result, auditErr
			}
			return result, nil
		}

		if memory.CrossGroupReadUsed(ctx) && !ConsentReplyTool(descriptor.ID) {
			return complete(StatusDenied, 0, "error: 跨群授权回复仅允许当前群文字发送", "cross_group_consent")
		}
		if descriptor.Permission != "" && !scope.Permissions[descriptor.Permission] {
			return complete(StatusDenied, 0,
				"error: permission denied for "+descriptor.ID, "authorization_revoked")
		}
		if scope.Reauthorize != nil {
			if err := scope.Reauthorize(ctx, descriptor); err != nil {
				return complete(StatusDenied, 0, "error: current tool authorization denied", "authorization_revoked")
			}
		}
		if descriptor.Sensitive {
			// Suppression starts only after authorization, so a denied credential
			// call cannot mute the whole turn.
			// 只有授权通过后才开始抑制，被拒绝的凭证调用不会静音整轮。
			observability.SuppressCredentials(ctx)
		}
		timeout := scope.Timeout
		if descriptor.Media {
			timeout = 120 * time.Second
		}
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		// Tools read the same scope to bind bot/target; it stays out of prompts.
		// 工具读取同一份作用域来绑定账号与目标；它不会进入提示词。
		runCtx = WithScope(runCtx, scope)

		var result string
		var err error
		if !descriptor.ReadOnly && outboundcontracts.DraftRevalidation(runCtx) {
			err = memory.ValidateRunReads(runCtx)
		}
		if err == nil && !descriptor.ReadOnly && !ConsentReplyTool(descriptor.ID) && descriptor.ID != "qq.send_private_msg" && !descriptor.ReplyCurrent {
			if fence := outboundcontracts.BeforeOtherWrite(runCtx); fence != nil {
				err = fence(runCtx)
			}
		}
		if err == nil {
			invoked = true
			if !descriptor.ReadOnly {
				auditcontracts.MarkSideEffect(ctx)
			}
			result, err = invokeReplyTool(runCtx, descriptor, argumentsInJSON, invoke)
		}
		if errors.Is(err, memory.ErrReadChanged) && outboundcontracts.DraftRevalidation(runCtx) {
			if auditErr := auditcontracts.FinishEvent(ctx, auditEvent, "failed", "memory_authorization_changed", nil); auditErr != nil {
				return "", errors.Join(err, auditErr)
			}
			return "", err
		}
		if errors.Is(err, outbound.ErrReplyInputsChanged) {
			if auditErr := auditcontracts.FinishEvent(ctx, auditEvent, "done", "reply_inputs_changed", nil); auditErr != nil {
				return "", auditErr
			}
			return "", err
		}
		if errors.Is(err, outbound.ErrReplyInputsPending) {
			if auditErr := auditcontracts.FinishEvent(ctx, auditEvent, "done", "reply_inputs_pending", nil); auditErr != nil {
				return "", auditErr
			}
			return "", err
		}
		if errors.Is(err, outbound.ErrContinuation) {
			_ = auditcontracts.FinishEvent(ctx, auditEvent, "done", outbound.GatePending, map[string]any{"status": outbound.GatePending})
			return "", outbound.ErrContinuation
		}
		span.SetAttributes(attribute.Int64("nagi.tool_duration_ms", time.Since(started).Milliseconds()))
		if err != nil {
			status := StatusError
			var classified interface{ ToolStatus() string }
			if errors.As(err, &classified) && classified.ToolStatus() == StatusDenied {
				status = StatusDenied
			}
			if errors.Is(err, context.DeadlineExceeded) {
				status = StatusTimeout
			}
			if !observability.ContentSuppressed(ctx) {
				span.RecordError(err)
			}
			message := fmt.Sprintf("error: tool %s failed", descriptor.ID)
			var safe interface{ UserMessage() string }
			if errors.As(err, &safe) {
				message = "error: " + safe.UserMessage()
			}
			// Content and cross-conversation gates carry a machine-readable code so
			// the run can attribute the refusal instead of a generic tool error.
			// 内容与跨会话门携带可机读原因，运行侧能归因而非只看到通用工具错误。
			var coded interface{ ErrorCode() string }
			if errors.As(err, &coded) && coded.ErrorCode() != "" {
				return complete(status, 0, message, coded.ErrorCode())
			}
			return complete(status, 0, message)
		}
		limit := scope.MaxResultBytes
		if descriptor.Multimodal {
			limit = 16 << 20
		}
		if limit > 0 && len(result) > limit {
			return complete(StatusTooLarge, len(result),
				"error: tool result too large")
		}
		if descriptor.Multimodal {
			if _, err := finish(ctx, span, scope, descriptor, started, StatusOK, len(result), result); err != nil {
				return "", err
			}
			if auditErr := auditcontracts.FinishEvent(ctx, auditEvent, "succeeded", "", map[string]any{
				"status": StatusOK, "bytes": len(result), "media_result": true,
			}); auditErr != nil {
				if !descriptor.ReadOnly {
					return result, auditcontracts.UnsafeToRetry("tool.execute", auditErr)
				}
				return result, auditErr
			}
			return result, nil
		}
		return complete(StatusOK, len(result), result)
	}
}

// tracer returns the shared no-op-safe tracer of this package.
// tracer 返回本包共享的、无 SDK 时为 no-op 的 tracer。
func tracer() trace.Tracer {
	return otel.Tracer("github.com/HappyLadySauceM/Nagi/internal/plugins")
}

// toolArguments embeds valid JSON arguments as a document instead of an escaped
// string, so the trace shows the same structure the tool received.
// toolArguments 把合法 JSON 参数作为文档嵌入而不是转义字符串，
// 使 trace 展示的结构与工具收到的完全一致。
func toolArguments(raw string) any {
	if json.Valid([]byte(raw)) {
		return json.RawMessage(raw)
	}
	return raw
}

// finish records the terminal status, reports the run summary and returns the
// text shown to the model.
// finish 记录终态、上报运行摘要，并返回给模型看的文本。
func finish(ctx context.Context, span trace.Span, scope Scope, descriptor contracts.ToolDescriptor, started time.Time,
	status string, bytes int, text string, resultCodes ...string,
) (string, error) {
	if status == StatusError || status == StatusTimeout || status == StatusTooLarge {
		// RecordError alone does not set the OpenTelemetry status. Mark real
		// execution failures so Langfuse can filter them as errors; expected
		// authorization denials remain a normal, explainable outcome.
		// 仅 RecordError 不会修改 OpenTelemetry 状态。真实执行失败需要显式
		// 标记，才能在 Langfuse 中按错误筛选；预期的授权拒绝保持可解释结果。
		span.SetStatus(codes.Error, status)
	}
	span.SetAttributes(
		attribute.String("nagi.tool_status", status),
		attribute.Int("nagi.tool_bytes", bytes),
	)
	observability.RecordObservationSecure(ctx, span, "langfuse.observation.output", map[string]any{
		"status": status,
		"bytes":  bytes,
		"result": text,
	})
	if scope.Record != nil {
		code := ""
		if len(resultCodes) > 0 {
			code = resultCodes[0]
		}
		scope.Record(contracts.ToolRun{
			ErrorCode: code,
			ToolID:    descriptor.ID,
			Status:    status,
			Duration:  time.Since(started),
			Bytes:     bytes,
		})
	}
	return text, nil
}

type toolCallIDKey struct{}

// WithToolCallID binds the framework call identity without exposing framework types.
// WithToolCallID 绑定框架调用标识，不暴露框架类型。
func WithToolCallID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, toolCallIDKey{}, id)
}

// ToolCallID reads the current tool invocation identity.
// ToolCallID 读取当前工具调用标识。
func ToolCallID(ctx context.Context) string { id, _ := ctx.Value(toolCallIDKey{}).(string); return id }

// ExplicitSendSlot binds an ordinary send to its claim and framework call without storing the call ID.
// ExplicitSendSlot 以领取令牌和框架调用绑定普通发送，无需记录调用标识本身。
func ExplicitSendSlot(ctx context.Context, claim string) string {
	id := ToolCallID(ctx)
	if claim == "" || id == "" {
		return ""
	}
	return fmt.Sprintf("explicit:v1:%x", sha256.Sum256([]byte(claim+"\x00"+id)))
}

// Keep just the previous result. The shared call budget still counts repeated requests.
// 只保留上一次结果，相同请求仍计入本轮调用上限。
func reuseRead(read contracts.InvokeFunc, maxBytes int) contracts.InvokeFunc {
	var mu sync.Mutex
	var key, value string
	return func(ctx context.Context, args string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if value != "" && key == args {
			if err := memory.ValidateRunReads(ctx); err != nil {
				return "", err
			}
			return value, ctx.Err()
		}
		out, err := read(ctx, args)
		if err == nil && ctx.Err() == nil && (maxBytes <= 0 || len(out) <= maxBytes) {
			key, value = args, out
		}
		return out, err
	}
}
