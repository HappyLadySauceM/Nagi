// Package contracts defines the business boundary between the reply pipeline
// and the agent runtime; implementations live in infrastructure so this package
// never imports a specific agent framework.
// contracts 定义回复流水线与 Agent 运行时之间的业务边界；实现放在
// infrastructure，本包不导入任何具体 Agent 框架。
package contracts

import (
	"context"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	"time"
)

// Message is one chat turn handed to the runtime, including the system prompt.
// Message 是交给运行时的一轮对话，包含系统提示。
type Message struct {
	CurrentInbound bool `json:"-"`
	Parts          []media.Part
	Role           string
	Content        string
}

// Request is one reply generation request scoped to a single message.
// Request 是一次回复生成请求，作用域绑定单条消息。
type Request struct {
	PlainReply bool
	// UsePlainReplyEffort is independent of streaming and requires an eligible reply plan.
	// UsePlainReplyEffort 需由回复计划明确允许，不能仅凭流式输出开启。
	UsePlainReplyEffort bool
	DisableTools        bool
	// OnText observes incremental assistant prose synchronously during a plain reply.
	// OnText 在普通回复期间同步接收增量正文。
	OnText func(string) error
	// OnDraft observes only isolated assistant text, never tool messages.
	// OnDraft 只观察可独立识别的助手正文，不接收工具消息。
	OnDraft           func(string)
	CapabilitiesKnown bool
	ModelImages       bool
	ModelTools        bool
	HistorySearchOnly bool
	ResourceToolsOnly bool
	PublicSearchQuery string `json:"-"`
	AllowHistoryRead  bool
	AllowMemoryRead   bool
	AllowMemoryWrite  bool
	ClaimToken        string
	BotID             int64
	ConversationID    string
	Kind              string
	TargetID          int64
	SenderID          int64
	MessageID         int64
	JobID             int64
	// Messages already contains the system prompt, authorized history and the
	// current message; the runtime must not add business context of its own.
	// Messages 已包含系统提示、授权历史与当前消息；运行时不自行补充业务上下文。
	Messages []Message
	// PermissionOverrides carries the scope policy overrides of tool
	// permissions; the tool resolver merges them with the configured baseline.
	// PermissionOverrides 携带作用域策略中的工具权限覆盖；
	// 工具解析器把它与配置基线合并。
	PermissionOverrides             map[string]bool
	Proactive                       bool
	ProactiveDiscovery              bool
	PolicyVersion, ProactiveVersion int64
	// MaxOutputTokens, MaxSteps and Timeout bound one run; zero falls back to
	// the configured defaults.
	// MaxOutputTokens、MaxSteps 与 Timeout 限定单次运行；零值使用配置默认。
	MaxOutputTokens int
	ContextTokens   int
	MaxSteps        int
	Timeout         time.Duration
	// OnToolRun receives one completed tool run; nil disables reporting.
	// OnToolRun 接收一次已完成的工具运行；nil 表示不上报。
	OnToolRun func(ToolRun)
	// FinishAfterTools reports whether the run has delivered its reply after a tool batch.
	// FinishAfterTools 在一批工具执行后判断本轮是否已投递回复。
	FinishAfterTools func(context.Context) (bool, error)
}

// ToolRun summarizes one tool execution for tracing and logs.
// ToolRun 汇总一次工具执行，供追踪与日志使用。
type ToolRun struct {
	ErrorCode string
	ToolID    string
	Status    string
	Duration  time.Duration
	Bytes     int
}

// Result is the generated reply plus the metadata worth persisting or tracing.
// Result 是生成的回复以及值得持久化或追踪的元数据。
type Result struct {
	ContextRequested, ContextWindow, InputBudget, PeakInput int
	MeterMethod                                             string
	FirstTextAt                                             time.Time
	Text                                                    string
	Model                                                   string
	InputUsage                                              int64
	OutputUsage                                             int64
	UsageKnown                                              bool
	ToolRuns                                                []ToolRun
	// ToolsExposed is how many tools the model could choose from in this run.
	// ToolsExposed 是本次运行中模型可选择的工具数量。
	ToolsExposed int
	// FinishedByTools means a tool batch ended the run after delivering or possibly delivering its reply.
	// FinishedByTools 表示一批工具已投递或可能已投递回复，因而结束运行。
	FinishedByTools bool
}

// Runtime generates one reply; implementations must honor ctx cancellation and
// return a terminal error rather than a partial reply.
// Runtime 生成一条回复；实现必须尊重 ctx 取消，并返回终态错误而不是半截回复。
type Runtime interface {
	Run(ctx context.Context, req Request) (Result, error)
}

// ProactiveSource maps a read tool to its separate group opt-in.
// ProactiveSource 将只读工具映射到当前群须单独开启的主动取材权限。
func ProactiveSource(id string) string {
	switch id {
	case "web.search":
		return id
	case "history.search":
		return "history"
	case "memory.search":
		return "group_memory"
	}
	return ""
}
