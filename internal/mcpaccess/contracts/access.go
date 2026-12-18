package contracts

import (
	"context"
	"errors"
	"slices"
)

var (
	ErrUnauthorized = errors.New("MCP client unauthorized")
	ErrDenied       = errors.New("MCP permission denied")
	ErrUnavailable  = errors.New("MCP access unavailable")
)

const TokenPrefix = "nagi_mcp_"

type Permission string

const (
	SyntheticEvaluate Permission = "synthetic_evaluate"
	Regression        Permission = "regression"
	GenerateReply     Permission = "generate_reply"
	RealInbound       Permission = "real_inbound"
	MessageSearch     Permission = "message_search"
	RealHistory       Permission = "real_history"
	RealMemory        Permission = "real_memory"
	RealContextReply  Permission = "real_context_reply"
)

type Tool string

const (
	Capabilities     Tool = "nagi_capabilities"
	IntentEvaluate   Tool = "nagi_intent_evaluate"
	IntentRegression Tool = "nagi_intent_regression"
	ReplyPreview     Tool = "nagi_reply_preview"
	SearchMessages   Tool = "nagi_message_search"
	InboundList      Tool = "nagi_inbound_list"
	InboundEvaluate  Tool = "nagi_inbound_evaluate"
)

type Scope struct {
	BotID    int64  `json:"bot_id,string"`
	Kind     string `json:"kind"`
	TargetID int64  `json:"target_id,string"`
	SenderID int64  `json:"sender_id,string"`
}

type Principal struct {
	RecordContent bool
	ClientID      int64
	Version       int64
	Permissions   []Permission
	Scopes        []Scope
}

func (p Principal) Has(permission Permission) bool {
	return slices.Contains(p.Permissions, permission)
}

type Outcome string

const (
	Succeeded Outcome = "succeeded"
	Denied    Outcome = "denied"
	Failed    Outcome = "failed"
	Canceled  Outcome = "canceled"
	TimedOut  Outcome = "timed_out"
	Invalid   Outcome = "invalid"
)

type Usage struct {
	Requests     int64  `json:"requests"`
	InputTokens  *int64 `json:"input_tokens,omitempty"`
	OutputTokens *int64 `json:"output_tokens,omitempty"`
}

// Call guards one durably started tool invocation.
// Call 保护一次已持久化开始记录的工具调用。
type Call interface {
	RecordTurn(Dialogue)
	Check(context.Context, ...Permission) error
	Finish(context.Context, Outcome, Usage) error
	// Discard records a final authorization or cancellation failure after Finish.
	// Discard 记录 Finish 之后最终复核发现的授权失败或请求取消。
	Discard(context.Context, Outcome) error
}

// Access authenticates persisted credentials and authorizes each tool call.
// Access 验证持久化凭证，并逐次授权工具调用。
type Access interface {
	Authenticate(context.Context, string) (Principal, error)
	Begin(context.Context, Principal, Tool, *Scope, ...Permission) (Call, error)
}
