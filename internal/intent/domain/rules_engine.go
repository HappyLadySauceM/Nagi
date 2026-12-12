// Mandatory rules R01-R13 from the group-chat response design. Rules answer
// "may or must the agent speak": they hold priority over scoring, never call
// external services and carry control side effects separately from speech.
// 群聊发言设计的强制规则 R01-R13。规则回答「是否允许或必须发言」：
// 优先级高于评分，绝不调用外部服务，控制副作用独立于发言记录。
package domain

import (
	"strings"
	"unicode"

	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

// HardRule is the outcome of the mandatory-rule pass. Action is reply,
// silent, or defer for the bounded merge wait.
// HardRule 是强制规则闸门的结论。Action 取 reply、silent，
// 或表示有界合并等待的 defer。
type HardRule struct {
	RuleID     string
	Action     Decision
	ReasonCode string
	// TaskAction records the control side effect decided by the rule, so the
	// caller applies it even when the speech decision is silence.
	// TaskAction 记录规则决定的控制副作用；即使发言决策是沉默，调用方也要执行它。
	TaskAction string `json:",omitempty"`
}

// Control task actions recorded by mandatory rules.
// 强制规则记录的控制动作。
const (
	TaskActionCancelRequest = "cancel_request"
	TaskActionMute          = "mute"
	TaskActionUnmute        = "unmute"
)

// MetadataSignals carries the deterministic facts rules consult. They come
// from message metadata and storage only, never from the classifier.
// MetadataSignals 携带规则使用的确定性事实。它们只来自消息元数据与存储，
// 不来自分类器。
type MetadataSignals struct {
	// Duplicate marks an event the upstream dedup already rejected.
	// Duplicate 标记上游去重已判定重复的事件。
	Duplicate bool
	// SelfMessage marks a message sent by this bot account itself.
	// SelfMessage 标记由本机器人账号自己发出的消息。
	SelfMessage bool
	// Explicit marks trusted @ or reply metadata targeting this bot.
	// Explicit 标记可信的 @ 或引用元数据指向本机器人。
	Explicit bool
	// Silenced marks an active personal silence for this sender.
	// Silenced 标记该发送者存在生效的个人静默。
	Silenced       bool
	SilenceUnknown bool
	// NameCalled marks a text message that opens with a configured call name
	// (A02 直接称呼): a deterministic summon that must not depend on the
	// classifier.
	// NameCalled 标记文本消息以配置的呼叫名开头（A02 直接称呼）：
	// 这是确定性的召唤，不依赖分类器。
	NameCalled        bool
	NameReferenceOnly bool
	// PrivateQuestion marks a private message carrying question evidence
	// (question mark or 吗/么 suffix): ack/closing silencing must not apply.
	// PrivateQuestion 标记私聊消息带疑问证据（问号或吗/么后缀）：
	// 确认/告别静默不适用。
	PrivateQuestion bool
	// MergeCandidate marks a same-sender message arriving while its own wait
	// request is open; the pipeline folds it in after classification.
	// MergeCandidate 标记同发送者消息到达时其等待请求未决；
	// 流水线在分类之后将其并入。
	MergeCandidate bool
	// AwaitingMerge marks an open wait request whose origin job is this task.
	// AwaitingMerge 标记存在以本任务为来源的未决等待请求。
	Reevaluation bool
}

// HardRuleReason codes produced by the mandatory pass.
// 强制规则闸门产生的稳定原因码。
const (
	ReasonInvalidEvent        = "invalid_event"
	ReasonBotSender           = "bot_sender"
	ReasonPolicyDisabled      = "policy_disabled"
	ReasonObserveOnly         = "observe_only"
	ReasonStopRequested       = "stop_requested"
	ReasonNoOwnedRequest      = "no_owned_request"
	ReasonControlNotAddressed = "control_not_addressed"
	ReasonMuteRequested       = "mute_requested"
	ReasonUnmuteRequested     = "unmute_requested"
	ReasonSilenced            = "silenced"
	ReasonProactiveDisabled   = "proactive_disabled"
	ReasonNotAddressed        = "not_addressed"
	ReasonWaitMerge           = "wait_merge"
	ReasonExplicitMention     = "explicit_mention"
	ReasonDirectNameCall      = "direct_name_call"
	ReasonSceneDirected       = "scene_directed"
	ReasonThreadContinuation  = "thread_continuation"
)

// EvaluateHardRules applies the mandatory rules in priority order and returns
// the first hit. Policy gates run first even though the design table lists
// them outside R01-R13: a disabled or observing scope silences everything.
// EvaluateHardRules 按优先级应用强制规则并返回首个命中。
// 策略闸门最先执行：未启用或仅观察的作用域对一切沉默。
func EvaluateHardRules(in Input, cls Classification, meta MetadataSignals) HardRule {
	if !in.Policy.Enabled {
		return HardRule{RuleID: "R01", Action: DecisionSilent, ReasonCode: ReasonPolicyDisabled}
	}
	if in.Policy.ReplyMode == scopedomain.ModeObserveOnly {
		return HardRule{RuleID: "R01", Action: DecisionSilent, ReasonCode: ReasonObserveOnly}
	}
	// R01: duplicates and self messages never trigger a reply.
	// R01：重复事件和自身消息不触发回复。
	switch {
	case meta.Duplicate:
		return HardRule{RuleID: "R01", Action: DecisionSilent, ReasonCode: ReasonInvalidEvent}
	case meta.SelfMessage:
		return HardRule{RuleID: "R01", Action: DecisionSilent, ReasonCode: ReasonBotSender}
	}
	if cls.Available && (cls.Control == ControlStopTask || cls.Control == ControlMuteRequest || cls.Control == ControlUnmuteRequest) && !controlAddressed(in) {
		rule := "R04"
		if cls.Control == ControlStopTask {
			rule = "R03"
		}
		return HardRule{RuleID: rule, Action: DecisionSilent, ReasonCode: ReasonControlNotAddressed}
	}
	// R03: a stop command cancels pending output; speech stays silent.
	// R03：停止指令取消待发送输出；发言保持沉默。
	if cls.Available && cls.Control == ControlStopTask {
		if in.GroupParticipation && cls.GroupParticipation != nil && cls.GroupParticipation.PendingRequestBound {
			return HardRule{RuleID: "R03", Action: DecisionSilent, ReasonCode: ReasonStopRequested}
		}
		if in.Request == nil || in.Request.ID == "" || in.Request.OriginSenderID != in.Task.Message.SenderID {
			return HardRule{RuleID: "R03", Action: DecisionSilent, ReasonCode: ReasonNoOwnedRequest}
		}
		return HardRule{RuleID: "R03", Action: DecisionSilent, ReasonCode: ReasonStopRequested, TaskAction: TaskActionCancelRequest}
	}
	// R04: silence commands update the silence state without speaking.
	// R04：静默指令更新静默状态，不发言。
	if cls.Available && cls.Control == ControlMuteRequest {
		return HardRule{RuleID: "R04", Action: DecisionSilent, ReasonCode: ReasonMuteRequested, TaskAction: TaskActionMute}
	}
	if cls.Available && cls.Control == ControlUnmuteRequest {
		return HardRule{RuleID: "R04", Action: DecisionSilent, ReasonCode: ReasonUnmuteRequested, TaskAction: TaskActionUnmute}
	}
	if in.Task.Kind == "group" && in.GroupParticipation {
		return groupParticipation(in, cls, meta)
	}
	// R05: an active personal silence suppresses directed interaction with its
	// issuer while group-level observation keeps working.
	// R05：生效的个人静默抑制与签发者的定向互动；群级仅观察继续生效。
	directedMention := in.Task.Kind == "group" && addressesBotWithText(in)
	blocked := focusBlock(in, cls)
	if blocked != "" {
		return HardRule{RuleID: "R09", Action: DecisionSilent, ReasonCode: blocked}
	}
	if in.Task.Kind == "group" && cls.Available && cls.Target == TargetHuman && !meta.Explicit {
		return HardRule{RuleID: "R09", Action: DecisionSilent, ReasonCode: ReasonTargetOther}
	}
	focus := FocusContinuation(in, cls)
	if meta.Silenced && (meta.Explicit || cls.Direct() || directedMention || focus != "") {
		return HardRule{RuleID: "R05", Action: DecisionSilent, ReasonCode: ReasonSilenced}
	}
	// Fresh answers during a wait can resolve the origin before direct-address rules fire.
	// 等待期间的新增答复可能已经解决原请求，优先于定向回复规则。
	if in.Request != nil && in.Request.OriginJobID == in.Task.JobID && len(in.Request.Delta) > 0 && cls.Available && cls.AlreadyResolved >= 0.8 {
		return HardRule{RuleID: "R13", Action: DecisionSilent, ReasonCode: RequestReasonResolved}
	}
	if usesV3Participation(in, cls) {
		return v3Participation(in, cls, meta)
	}
	// R08 metadata fallback: a text message opening with a configured call
	// name is a deterministic summon (A02 直接称呼). It outranks a low-score
	// scene misjudgment, but still yields to silence and controls above.
	// R08 元数据兜底：以配置呼叫名开头的文本是确定性召唤（A02 直接称呼）。
	// 它优先于低分场景误判，但仍让位于上方的静默与控制规则。
	if in.Task.Kind == "group" && meta.NameReferenceOnly && !meta.Explicit {
		return HardRule{RuleID: "R08", Action: DecisionSilent, ReasonCode: "name_reference_only"}
	}
	if meta.NameCalled && !cls.Incomplete() {
		return HardRule{RuleID: "R08", Action: DecisionReply, ReasonCode: ReasonDirectNameCall}
	}
	if meta.NameCalled && cls.Available && cls.Incomplete() {
		return HardRule{RuleID: "R13", Action: DecisionDefer, ReasonCode: ReasonWaitMerge}
	}
	// R07/R12: proactive participation needs the scope's permission. Explicit
	// summonses are not proactive and stay eligible.
	// R07/R12：主动参与需要作用域授权。明确召唤不属于主动发言，仍可参与。
	if in.Task.Kind == "group" && !in.Engine.AllowProactive && !meta.Explicit && !meta.NameCalled &&
		cls.Available && cls.Proactive() && focus == "" {
		return HardRule{RuleID: "R12", Action: DecisionSilent, ReasonCode: ReasonProactiveDisabled}
	}
	// mention_only honors the scope contract without semantic help.
	// mention_only 遵循作用域契约，不借助语义判定。
	if in.Policy.ReplyMode == scopedomain.ModeMentionOnly {
		if !meta.Explicit {
			return HardRule{RuleID: "R07", Action: DecisionSilent, ReasonCode: ReasonNotAddressed}
		}
		if cls.Available && cls.Incomplete() {
			return HardRule{RuleID: "R13", Action: DecisionDefer, ReasonCode: ReasonWaitMerge}
		}
		return HardRule{RuleID: "R08", Action: DecisionReply, ReasonCode: ReasonExplicitMention}
	}
	if focus != "" && !meta.Explicit && !meta.NameCalled {
		if cls.Available && cls.Incomplete() {
			return HardRule{RuleID: "R13", Action: DecisionDefer, ReasonCode: ReasonWaitMerge}
		}
		return HardRule{RuleID: "R09", Action: DecisionReply, ReasonCode: focus}
	}
	if in.Focus != nil && cls.Available && cls.Class() == SceneClassB && !meta.Explicit && !meta.NameCalled {
		return HardRule{RuleID: "R09", Action: DecisionSilent, ReasonCode: ReasonNoResponseNeeded}
	}
	// R08/R09: scenes directed at this agent require a response; target
	// conflicts fall through to scoring so a wrong classification cannot
	// force a reply.
	// R08/R09：指向本 Agent 的场景必须回应；目标冲突时落入评分，
	// 避免错误分类强制回复。
	if cls.Available && cls.Direct() && cls.Target == TargetSelfAgent {
		if cls.Incomplete() {
			return HardRule{RuleID: "R13", Action: DecisionDefer, ReasonCode: ReasonWaitMerge}
		}
		if cls.Class() == SceneClassA {
			return HardRule{RuleID: "R08", Action: DecisionReply, ReasonCode: ReasonSceneDirected}
		}
		return HardRule{RuleID: "R09", Action: DecisionReply, ReasonCode: ReasonThreadContinuation}
	}
	// A QQ mention or an exact text address resolves a misclassified recipient.
	// 定向请求的目标误判时，用 QQ @ 或完整的文本称呼确认接收者。
	if directedMention && cls.Available &&
		(cls.Direct() || cls.PrimaryScene == "D01" || cls.PrimaryScene == "D04") {
		if cls.Incomplete() {
			return HardRule{RuleID: "R13", Action: DecisionDefer, ReasonCode: ReasonWaitMerge}
		}
		if cls.MessageState == MessageStateComplete {
			return HardRule{RuleID: "R08", Action: DecisionReply, ReasonCode: ReasonExplicitMention}
		}
	}
	// R13: no mandatory rule hit; the scoring engine decides.
	// R13：无强制规则命中，由评分引擎决定。
	return HardRule{RuleID: "R13", Action: DecisionSilent, ReasonCode: ""}
}

func controlAddressed(in Input) bool {
	if in.Task.Message.SenderID <= 0 || in.Task.BotID <= 0 || in.Task.TargetID <= 0 {
		return false
	}
	if in.Task.Kind == "private" {
		return in.Task.TargetID == in.Task.Message.SenderID
	}
	if in.Task.Kind != "group" {
		return false
	}
	addressed := false
	for _, segment := range in.Task.Segments {
		switch segment.Type {
		case obdomain.SegAt:
			if segment.Data["qq"] != itoa(in.Task.BotID) {
				return false
			}
			addressed = true
		case obdomain.SegReply:
			if !in.verifiedBotQuote(segment.Data["id"]) {
				return false
			}
			addressed = true
		}
	}
	return addressed
}

func addressesBotWithText(in Input) bool {
	bot := itoa(in.Task.BotID)
	self, text := false, false
	for _, segment := range in.Task.Segments {
		switch segment.Type {
		case obdomain.SegAt:
			if segment.Data["qq"] != bot {
				return false
			}
			self = true
		case obdomain.SegText:
			text = text || strings.TrimSpace(segment.Data["text"]) != ""
		}
	}
	if self {
		return text
	}
	message := strings.TrimSpace(in.Task.Message.Text)
	address, ok := strings.CutPrefix(message, "@")
	if !ok {
		address, ok = strings.CutPrefix(message, "＠")
		if !ok {
			return false
		}
	}
	address = strings.ToLower(address)
	separator := func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(":：,，", r)
	}
	for _, name := range in.CallNames() {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(address, name); ok && strings.IndexFunc(rest, separator) == 0 && strings.TrimLeftFunc(rest, separator) != "" {
			return true
		}
	}
	return false
}

// Direct reports whether the classified scene belongs to an addressed
// conversation (A/B classes).
// Direct 报告分类场景是否属于指向本 Agent 的对话（A/B 类）。
func (c Classification) Direct() bool {
	return SceneDirected(c.PrimaryScene)
}

// Proactive reports whether the classified scene describes proactive
// participation without a direct address (C/F classes).
// Proactive 报告分类场景是否属于无明确指向的主动参与（C/F 类）。
func (c Classification) Proactive() bool {
	return SceneProactive(c.PrimaryScene)
}

// Incomplete reports whether the classifier flagged the message as unfinished.
// Incomplete 报告分类器是否将消息标记为未表达完整。
func (c Classification) Incomplete() bool {
	return c.MessageState == MessageStateIncomplete
}

// Class returns the scene class of the primary scene, or "U" when unknown.
// Class 返回主场景的场景大类；未识别时返回 "U"。
func (c Classification) Class() SceneClass {
	if scene, ok := SceneByID(c.PrimaryScene); ok {
		return scene.Class
	}
	return "U"
}
