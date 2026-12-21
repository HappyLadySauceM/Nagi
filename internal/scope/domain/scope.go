// Package domain defines scope types, reply modes and the effective policy model.
// scope/domain 定义作用域类型、回复模式与生效策略模型。
package domain

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/HappyLadySauceM/Nagi/pkg/qq"
)

// ScopeType is the kind of conversation a policy applies to.
// ScopeType 是策略作用的会话类型。
type ScopeType string

// Supported scope types.
// 支持的作用域类型。
const (
	ScopeGroup   ScopeType = "group"
	ScopePrivate ScopeType = "private"
)

// Valid reports whether the scope type is supported.
// Valid 报告作用域类型是否受支持。
func (t ScopeType) Valid() bool { return t == ScopeGroup || t == ScopePrivate }

// ReplyMode is the reply participation mode of one scope.
// ReplyMode 是单个作用域的回复参与模式。
type ReplyMode string

// Supported reply modes.
// 支持的回复模式。
const (
	ModeMentionOnly ReplyMode = "mention_only"
	ModeIntentBased ReplyMode = "intent_based"
	ModeObserveOnly ReplyMode = "observe_only"
)

// Valid reports whether the reply mode is supported.
// Valid 报告回复模式是否受支持。
func (m ReplyMode) Valid() bool {
	switch m {
	case ModeMentionOnly, ModeIntentBased, ModeObserveOnly:
		return true
	}
	return false
}

// ErrTemplateConflict reports a stale expected template version.
// ErrTemplateConflict 表示预期模板版本已过期。
var ErrTemplateConflict = errors.New("scope: template version conflict")

// ErrVideoModelRequired reports that video inspection lacks a verified vision and tool model.
// ErrVideoModelRequired 表示查看视频缺少已验证图像输入与工具调用能力的生成模型。
var ErrVideoModelRequired = errors.New("开启查看视频需要选择并测试同时支持图片输入和工具调用的生成模型")

// ErrBotNotGroupAdmin reports a group policy granting an admin capability while
// the bot itself is not an owner/admin in that group.
// ErrBotNotGroupAdmin 表示群策略授予了管理员能力，但机器人自身不是该群群主或管理员。
var ErrBotNotGroupAdmin = errors.New("scope: bot is not group admin")

// ErrBotGroupRoleUnavailable reports that the bot's role could not be resolved,
// distinct from a confirmed non-admin role.
// ErrBotGroupRoleUnavailable 表示无法解析机器人群角色，与已确认的非管理员角色区分。
var ErrBotGroupRoleUnavailable = errors.New("scope: bot group role unavailable")

// Policy is one scope policy row. A zero sending limit means unlimited.
// Policy 是一条作用域策略；发送上限的零值表示不限。
type Policy struct {
	ExpectedTemplateVersion *int64
	ScopeType               ScopeType
	ScopeID                 int64
	Source                  string
	TemplateVersion         int64
	Version                 int64

	Enabled          bool
	ReplyMode        ReplyMode
	StoreMessages    bool
	AllowMemoryWrite bool
	AllowMemoryRead  bool
	AllowHistoryRead bool
	AllowProactive   bool
	ProactiveVersion int64

	MinReplyIntervalMS int
	MaxRepliesPerHour  int

	// ToolPermissions holds explicit overrides of tool permission grants for
	// this scope. A missing key means "use the configured default", so changing
	// the default baseline never rewrites stored rows.
	// ToolPermissions 保存该作用域的工具权限显式覆盖。缺少键表示"使用配置默认"，
	// 因此调整默认基线不会重写已存行。
	ToolPermissions map[string]bool
	// PermissionDefaults and EffectiveToolPermissions are calculated response
	// fields. They are never persisted: ToolPermissions remains the only stored
	// override map, so changing a system baseline does not rewrite scopes.
	// PermissionDefaults 与 EffectiveToolPermissions 是计算后的响应字段，
	// 不参与持久化；ToolPermissions 始终是唯一的已存覆盖项。
	PermissionDefaults       map[string]bool
	EffectiveToolPermissions map[string]bool
	MaxMessagesPerRun        int
	MaxCharsPerMessage       int
	MaxTotalCharsPerRun      int
	MessageIntervalMS        int
}

// PermissionGranted reports the effective result when it is available. Tests
// and database-less wiring can still construct a policy with only explicit
// overrides, for which a missing key remains denied.
// PermissionGranted 优先读取已计算的生效权限。测试或未装配运行时解析器时，
// 仅含显式覆盖的策略仍保持“缺失即拒绝”。
func (p Policy) PermissionGranted(permission string) bool {
	if p.EffectiveToolPermissions != nil {
		return p.EffectiveToolPermissions[permission]
	}
	return p.ToolPermissions[permission]
}

// Default returns the default policy of a scope. Message storage is on by
// default, and every sending limit is unlimited except the single-message cap,
// which follows the QQ text limit.
// Default 返回作用域的默认策略。消息存储默认开启；除单条上限取 QQ 文本上限外，
// 其余发送上限默认不限制。
func Default(t ScopeType, scopeID int64) Policy {
	return Policy{
		ScopeType:     t,
		ScopeID:       scopeID,
		ReplyMode:     ModeMentionOnly,
		StoreMessages: true, AllowMemoryRead: true, AllowMemoryWrite: true, AllowHistoryRead: true,
		MinReplyIntervalMS: 10000,
		MaxRepliesPerHour:  0,
		MaxMessagesPerRun:  0, MaxCharsPerMessage: qq.MaxTextRunes, MaxTotalCharsPerRun: 0, MessageIntervalMS: 700,
	}
}

// WithDefaults fills legacy policies that carry no reply mode. Zero is a real
// value now (unlimited), so sending limits are never overwritten here.
// WithDefaults 仅补齐缺少回复模式的旧策略。零值现在是有效取值（表示不限），
// 因此不会在此覆盖发送上限。
func (p Policy) WithDefaults() Policy {
	if p.ScopeType != ScopeGroup || p.ScopeID <= 0 || p.Source == "default" {
		p.AllowProactive, p.ProactiveVersion = false, 0
	}
	if !p.ReplyMode.Valid() {
		p.ReplyMode = ModeMentionOnly
	}
	return p
}

// Validate checks scope type, reply mode and numeric bounds.
// Validate 校验作用域类型、回复模式与数值边界。
func (p Policy) Validate() error {
	if !p.ScopeType.Valid() {
		return fmt.Errorf("scope: invalid scope type %q", p.ScopeType)
	}
	if p.ScopeID < 0 {
		return fmt.Errorf("scope: scope id must not be negative")
	}
	if !p.ReplyMode.Valid() {
		return fmt.Errorf("scope: invalid reply mode %q", p.ReplyMode)
	}
	if p.ScopeType != ScopeGroup || p.ScopeID == 0 {
		for _, key := range ProactivePermissions() {
			if p.ToolPermissions[key] {
				return fmt.Errorf("scope: proactive reads require a specific group")
			}
		}
	}
	if p.AllowProactive && (p.ScopeType != ScopeGroup || p.ScopeID == 0) {
		return fmt.Errorf("scope: proactive participation requires a specific group")
	}
	if p.MinReplyIntervalMS < 0 || p.MaxRepliesPerHour < 0 {
		return fmt.Errorf("scope: policy numbers must not be negative")
	}
	if p.MaxMessagesPerRun < 0 || p.MaxCharsPerMessage < 0 || p.MaxTotalCharsPerRun < 0 || p.MessageIntervalMS < 0 || p.MessageIntervalMS > 60000 {
		return fmt.Errorf("scope: invalid sending limits")
	}
	if p.MaxTotalCharsPerRun > 0 && p.MaxCharsPerMessage > p.MaxTotalCharsPerRun {
		return fmt.Errorf("scope: message limit exceeds run limit")
	}
	if err := validateToolPermissions(p.ToolPermissions); err != nil {
		return err
	}
	return nil
}

// maxToolPermissions bounds one policy override map; the set of permissions is
// small, so a larger map only signals bad input.
// maxToolPermissions 限制单个策略的覆盖项数量；权限集合本身很小，
// 超出上限只说明输入异常。
const maxToolPermissions = 128

// maxPermissionKeyLen bounds one permission identifier.
// maxPermissionKeyLen 限制单个权限标识的长度。
const maxPermissionKeyLen = 64

// permissionKeyPattern accepts namespaced permission identifiers such as
// qq.group.read. Stored keys are matched against registered tools; this only
// rejects malformed input so the domain stays free of plugin dependencies.
// permissionKeyPattern 接受 qq.group.read 这类带命名空间的权限标识。
// 已存键会与注册工具比对；这里只拒绝畸形输入，使领域层不依赖插件包。
var permissionKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

// validateToolPermissions checks the override key shape and count.
// validateToolPermissions 校验覆盖键的形状与数量。
func validateToolPermissions(overrides map[string]bool) error {
	if len(overrides) > maxToolPermissions {
		return fmt.Errorf("scope: too many tool permission overrides (%d)", len(overrides))
	}
	for key := range overrides {
		if len(key) > maxPermissionKeyLen || !permissionKeyPattern.MatchString(key) {
			return fmt.Errorf("scope: invalid tool permission %q", key)
		}
	}
	return nil
}

// AllowsProactiveRead checks the explicit group grant in addition to the underlying read permission.
// AllowsProactiveRead 在原有读取权限之外核对具体群的显式主动授权。
func (p Policy) AllowsProactiveRead(target int64, capability string) bool {
	if !p.AllowsProactiveReply(target) || !p.ToolPermissions["proactive."+capability] {
		return false
	}
	switch capability {
	case "web.search":
		return p.PermissionGranted(capability)
	case "history", "media":
		return true
	case "group_memory", "personal_memory":
		return p.AllowMemoryRead
	}
	return false
}

// ProactivePermissions enumerates group-only pipeline overrides, all disabled by default.
// ProactivePermissions 列出具体群可设置的主动读取权限，默认全部关闭。
func ProactivePermissions() []string {
	return []string{"proactive.web.search", "proactive.media", "proactive.history", "proactive.group_memory", "proactive.personal_memory"}
}

// AllowsProactiveReply checks current group ownership and participation prerequisites.
// AllowsProactiveReply 核对群策略归属和主动回复所需的权限。
func (p Policy) AllowsProactiveReply(target int64) bool {
	return p.ScopeType == ScopeGroup && p.ScopeID == target && target > 0 && p.Source != "default" &&
		p.Enabled && p.AllowProactive && p.ReplyMode == ModeIntentBased && p.StoreMessages &&
		p.AllowHistoryRead && p.PermissionGranted("qq.reply.current")
}
