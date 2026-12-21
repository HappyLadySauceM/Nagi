// Package contracts defines the tool provider boundary; helpers live in
// application and framework adapters in infrastructure.
// contracts 定义工具提供方边界；应用逻辑在 application，
// 框架适配在 infrastructure。
package contracts

import (
	"context"
	"time"
)

// Manifest identifies one provider and groups the tools it exposes.
// Manifest 标识一个提供方并归组其暴露的工具。
type Manifest struct {
	ID          string
	Version     string
	Description string
}

// RiskLevel grades what a tool can do to the conversation it runs in.
// RiskLevel 划分工具对其所在会话的影响级别。
type RiskLevel string

// Supported risk levels; an omitted value is derived from ReadOnly.
// 支持的风险级别；省略时按 ReadOnly 推导。
const (
	RiskRead  RiskLevel = "read"
	RiskWrite RiskLevel = "write"
	RiskAdmin RiskLevel = "admin"
)

// Conversation kinds a tool may declare in ScopeKinds.
// 工具可在 ScopeKinds 中声明的会话类型。
const (
	ScopeKindPrivate = "private"
	ScopeKindGroup   = "group"
)

// Tool categories reserved for a later catalog API and frontend grouping.
// 预留给后续目录 API 与前端分组的工具分类。
const (
	CategoryGroup  = "group"
	CategorySystem = "system"
	CategoryReply  = "reply"
	CategoryMemory = "memory"
)

// Built-in memory tools use the live read, history, or learning grant.
// 内置记忆工具在运行时校验对应的读取、历史或学习授权。
const (
	MemoryDetailToolID = "memory.detail"
	MemorySourceToolID = "memory.source"
	MemorySearchToolID = "memory.search"
)

// HistorySearchToolID is the read-only tool for authorized chat history.
// HistorySearchToolID 是授权会话历史的只读工具。
const HistorySearchToolID = "history.search"

// PermissionPrerequisites lists capabilities needed whenever a permission is used.
// Conditional grants such as cross-conversation access are not prerequisites.
// PermissionPrerequisites 列出使用某项权限时必需的能力；跨会话等条件授权不属于前置能力。
func PermissionPrerequisites(permission string) []string {
	switch permission {
	case "media.voice.send":
		return []string{"qq.reply.current", "qq.content.media"}
	case "qq.content.media", "qq.content.links", "qq.content.at_all":
		return []string{"qq.reply.current"}
	case "media.video.authenticated":
		return []string{"media.video.read"}
	default:
		return []string{}
	}
}

// SendReceipt reports the local delivery sequence and confirmed platform result.
// SendReceipt 返回本地投递序号及平台结果。
type SendReceipt struct {
	Sequence  int
	Status    string
	Data      any
	MessageID int64
	Async     bool
}

// ToolDescriptor describes one tool without leaking framework types.
// ToolDescriptor 描述单个工具，不泄露框架类型。
type ToolDescriptor struct {
	Multimodal bool
	Media      bool
	// ID is the namespaced identifier, e.g. qq.get_group_info.
	// ID 是带命名空间的标识，例如 qq.get_group_info。
	ID           string
	Description  string
	Parameters   map[string]Parameter
	ReplyCurrent bool
	// Sensitive detaches raw callbacks for runs that expose the tool and
	// suppresses the transcript once the tool is actually authorized to run.
	// Sensitive 让暴露该工具的运行不挂载原始回调，并在工具实际获准执行后
	// 关闭正文追踪。
	Sensitive bool
	// DefaultAllowed overrides the read-only fallback when non-nil.
	// DefaultAllowed 非空时覆盖只读工具的兜底授权规则。
	DefaultAllowed *bool
	// AdditionalPermissions declares conditional target/content grants.
	// AdditionalPermissions 声明按实际目标与内容校验的条件权限。
	AdditionalPermissions []string
	// Category groups tools for a later catalog API and the frontend.
	// Category 为后续目录 API 与前端分组归类工具。
	Category string
	// ScopeKinds lists the conversation kinds the tool applies to; empty means
	// every kind, so descriptors that omit it keep their previous visibility.
	// ScopeKinds 列出工具适用的会话类型；为空表示全部类型，
	// 省略该字段的描述符保持原有可见性。
	ScopeKinds []string
	// RiskLevel grades what the tool can do; when empty it is derived from
	// ReadOnly.
	// RiskLevel 标注工具的影响级别；为空时按 ReadOnly 推导。
	RiskLevel RiskLevel
	// RequiresGroupRole declares the bot's minimum role in the target group
	// (admin or owner). Empty means no group-role precondition.
	// RequiresGroupRole 声明机器人在目标群所需的最低角色（admin 或 owner）；
	// 空值表示不需要群角色前置条件。
	RequiresGroupRole string
	// ReadOnly marks tools without side effects.
	// ReadOnly 标记无副作用的工具。
	ReadOnly   bool
	Permission string
	SideEffect bool
}

// AppliesTo reports whether the tool is usable in the given conversation kind.
// An empty ScopeKinds applies everywhere; a kind-restricted tool never matches
// an empty kind, so a run without a known kind cannot reach it.
// AppliesTo 报告工具是否适用于给定会话类型。ScopeKinds 为空时适用于全部类型；
// 限定类型的工具不会匹配空的会话类型，因此类型未知的运行无法触达它。
func (d ToolDescriptor) AppliesTo(kind string) bool {
	if len(d.ScopeKinds) == 0 {
		return true
	}
	for _, candidate := range d.ScopeKinds {
		if candidate == kind {
			return true
		}
	}
	return false
}

// EffectiveRiskLevel derives the level from ReadOnly when RiskLevel is empty:
// read-only tools are RiskRead, the rest are RiskWrite. A forgotten field can
// therefore never downgrade a side-effecting tool to read-only.
// EffectiveRiskLevel 在 RiskLevel 为空时按 ReadOnly 推导：只读工具为 RiskRead，
// 其余为 RiskWrite，漏填字段因此不会把有副作用的工具降级为只读。
func (d ToolDescriptor) EffectiveRiskLevel() RiskLevel {
	if d.RiskLevel != "" {
		return d.RiskLevel
	}
	if d.ReadOnly {
		return RiskRead
	}
	return RiskWrite
}

// InvokeFunc executes one tool call with JSON-encoded arguments.
// InvokeFunc 以 JSON 参数执行一次工具调用。
type InvokeFunc func(ctx context.Context, argumentsInJSON string) (string, error)

// RegisteredTool is one tool ready to be exposed to the model.
// RegisteredTool 是可供模型调用的单个工具。
type RegisteredTool struct {
	// ProviderID is the manifest id of the provider that supplied the tool; the
	// registry fills it so callers can group tools by provider.
	// ProviderID 是提供该工具的提供方清单 ID；由注册表填充，
	// 调用方可以据此按提供方归组。
	ProviderID string
	Descriptor ToolDescriptor
	Invoke     InvokeFunc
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

// RunRecorder receives the terminal state of every tool execution in one run.
// RunRecorder 接收单次运行中每次工具执行的终态。
type RunRecorder func(ToolRun)

// ToolProvider contributes tools at startup and owns their lifecycle.
// ToolProvider 在启动时提供工具，并负责其生命周期。
type ToolProvider interface {
	Manifest() Manifest
	Tools(ctx context.Context) ([]RegisteredTool, error)
	// Close releases provider resources; implementations must be idempotent.
	// Close 释放提供方资源；实现必须幂等。
	Close(ctx context.Context) error
}

// Parameter is a framework-independent tool input definition.
// Parameter 是与框架无关的工具参数定义。
type Parameter struct {
	Type        string
	Description string
	Required    bool
	Enum        []string
	Properties  map[string]Parameter
	Items       *Parameter
	OneOf       []Parameter
	// Types lists multiple accepted primitive types as a JSON Schema type
	// array; providers accept it more broadly than oneOf at the root of a
	// property.
	// Types 以 JSON Schema 类型数组声明多种可接受类型；
	// 相比属性根层的 oneOf，provider 的接受度更高。
	Types []string
}

type proactiveLookupKey struct{}

// WithProactiveLookup limits a speculative lookup to a single backend attempt.
// WithProactiveLookup 将主动检索限定到一次后端请求。
func WithProactiveLookup(ctx context.Context) context.Context {
	return context.WithValue(ctx, proactiveLookupKey{}, true)
}

// ProactiveLookup reports whether a lookup must abstain on empty results.
// ProactiveLookup 标明检索无结果时必须放弃本轮回复。
func ProactiveLookup(ctx context.Context) bool { return ctx.Value(proactiveLookupKey{}) == true }
