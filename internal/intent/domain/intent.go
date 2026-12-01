// Package domain defines the intent decision model: scenes, classification,
// mandatory rules, scoring and final decisions per the group-chat response
// design.
// intent/domain 定义意图决策模型：场景、分类、强制规则、评分与最终决策，
// 对齐群聊发言设计文档。
package domain

import (
	"encoding/json"
	"strings"
	"time"

	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

// Decision is the final speech decision. defer means WAIT: the job is
// rescheduled for a bounded re-evaluation.
// Decision 是最终发言决策。defer 表示 WAIT：任务被重排队做有界重评估。
type Decision string

// Supported decisions.
// 受支持的决策。
const (
	DecisionReply  Decision = "reply"
	DecisionSilent Decision = "silent"
	DecisionDefer  Decision = "defer"
)

// Message is one normalized history or current message.
// Message 是一条归一化的历史或当前消息。
type Message struct {
	RowID     int64 `json:",omitempty"`
	Segments  []obdomain.Segment
	MessageID int64
	SenderID  int64
	IsBot     bool
	Text      string
	CreatedAt time.Time
}

// Task is one decision task derived from an inbound message job.
// Task 是从入站消息任务派生的决策任务。
type Task struct {
	ClaimToken     string
	JobID          int64
	BotID          int64
	Kind           string
	TargetID       int64
	ConversationID string
	Message        Message
	Segments       []obdomain.Segment
}

// BotActivity holds storage-derived bot reply metadata used by rate rules.
// It carries counts and timestamps only, never message bodies, so it is safe to
// read regardless of chat-history authorization.
// BotActivity 持有存储层统计的机器人发言元数据，供频率规则使用。
// 只包含计数与时间戳，不含消息正文，因此与聊天历史授权无关。
type BotActivity struct {
	Known           bool
	LastReplyAt     time.Time
	RepliesLastHour int
}

// RequestContext mirrors the open wait request coordinated for this scope.
// RequestContext 镜像该作用域当前未决的等待请求。
type RequestContext struct {
	ID               string
	OriginJobID      int64
	Reevaluations    int
	WaitStartedAt    time.Time
	MergedMessageIDs []int64
}

// Input is the full decision input assembled by the pipeline.
// Input 是流水线组装的完整决策输入。
type Input struct {
	Task         Task
	BotName      string
	CallIdentity *CallIdentity
	// Recent is chronological authorized history including bot replies.
	// Recent 是按时间正序的授权历史，包含机器人回复。
	Recent []Message
	// Request is the open wait request of this scope; nil when none exists.
	// Request 是该作用域的未决等待请求；不存在时为 nil。
	Request              *RequestContext
	GroupContext         *GroupContext
	HistoryWindowSkipped bool
	Background           SemanticBackground
	FrozenBackground     *BackgroundEvidence
	FixedBackground      bool
	// Activity holds DB-derived bot reply metadata; it takes precedence over
	// Recent so rate limits cannot be bypassed by disabling history reads.
	// Activity 持有数据库统计的机器人发言元数据；优先于 Recent，
	// 保证频控不会因关闭历史读取而被绕过。
	Activity BotActivity
	Policy   scopedomain.Policy
	// Provider/Model snapshot the semantic destination of this decision so
	// decision rows attribute every classification to its model.
	// Provider/Model 快照本次决策的语义目的地，使决策行能把每次分类
	// 归属到对应模型。
	Provider string
	Model    string
	// Engine carries the scoring and scheduling configuration of this decision.
	// Engine 携带本次决策的评分与调度配置。
	Engine EngineConfig
	Now    time.Time
	// Prompt is the immutable prompt snapshot selected before the semantic call.
	// Prompt 是语义调用前选定的不可变 Prompt 快照。
	Prompt Prompt
}

// HistoryBeforeCurrent returns authorized history preceding the current message and its timestamp.
// HistoryBeforeCurrent 返回当前消息之前的授权历史和当前消息时间。
func (in Input) HistoryBeforeCurrent() ([]Message, time.Time) {
	current := in.Task.Message
	for i, message := range in.Recent {
		if current.RowID > 0 && message.RowID == current.RowID || current.RowID == 0 && current.MessageID != 0 && message.MessageID == current.MessageID {
			at := current.CreatedAt
			if at.IsZero() {
				at = message.CreatedAt
			}
			return in.Recent[:i], at
		}
	}
	if !current.CreatedAt.IsZero() {
		for i, message := range in.Recent {
			if message.CreatedAt.After(current.CreatedAt) || message.CreatedAt.Equal(current.CreatedAt) && (current.RowID == 0 || message.RowID == 0 || message.RowID >= current.RowID) {
				return in.Recent[:i], current.CreatedAt
			}
		}
	}
	return in.Recent, current.CreatedAt
}

// MentionsBot reports whether an at segment targets the bot itself.
// MentionsBot 报告是否有 at 段指向机器人自身。
func (in Input) MentionsBot() bool {
	bot := itoa(in.Task.BotID)
	for _, s := range in.Task.Segments {
		if s.Type == obdomain.SegAt && s.Data["qq"] == bot {
			return true
		}
	}
	return false
}

// RepliesToBot reports whether the reply segment references one of the bot's messages.
// RepliesToBot 报告引用段是否指向机器人发送的消息。
func (in Input) RepliesToBot() bool {
	var replyID string
	for _, s := range in.Task.Segments {
		if s.Type == obdomain.SegReply {
			replyID = s.Data["id"]
		}
	}
	if replyID == "" {
		return false
	}
	for _, m := range in.Recent {
		if m.IsBot && itoa(m.MessageID) == replyID {
			return true
		}
	}
	return false
}

// BotLastSpoke returns seconds since the bot last sent a message in this
// conversation; -1 when it never spoke. Storage-derived activity wins over
// authorized history so the rate gate cannot be bypassed.
// BotLastSpoke 返回机器人在会话中最近发言距今的秒数；从未发言返回 -1。
// 存储统计优先于授权历史，保证频率闸门不可绕过。
func (in Input) BotLastSpoke() int64 {
	if in.Activity.Known {
		if in.Activity.LastReplyAt.IsZero() {
			return -1
		}
		return int64(in.Now.Sub(in.Activity.LastReplyAt).Seconds())
	}
	for i := len(in.Recent) - 1; i >= 0; i-- {
		if in.Recent[i].IsBot {
			return int64(in.Now.Sub(in.Recent[i].CreatedAt).Seconds())
		}
	}
	return -1
}

// BotRepliesLastHour counts bot outgoing messages in the last hour.
// BotRepliesLastHour 统计最近一小时内机器人的发言数。
func (in Input) BotRepliesLastHour() int {
	if in.Activity.Known {
		return in.Activity.RepliesLastHour
	}
	count := 0
	for _, m := range in.Recent {
		if m.IsBot && in.Now.Sub(m.CreatedAt) <= time.Hour {
			count++
		}
	}
	return count
}

// CallIdentity holds the two name sources frozen for the receiving account.
// CallIdentity 保存接收账号的两种名称及其来源快照。
type CallIdentity struct {
	BotID            int64
	CallName         string
	CallNameSource   string
	QQNickname       string
	QQNicknameSource string
	// Aliases are extra configured summons (e.g. the group card nickname),
	// comma-separated in the console and frozen per decision.
	// Aliases 是额外的配置称呼（如群名片昵称），控制台用逗号分隔，
	// 随决策一起冻结。
	Aliases []string
}

// CallNames returns the names visible to the model for this account, once each.
// CallNames 返回模型可用的本账号称呼，每个名字只出现一次。
func (in Input) CallNames() map[string]string {
	names := make(map[string]string, 2)
	id := in.CallIdentity
	if id == nil || id.BotID != in.Task.BotID {
		return names
	}
	if id.CallName != "" {
		names["call_name"] = id.CallName
	}
	if id.QQNickname != "" && id.QQNickname != id.CallName {
		names["qq_nickname"] = id.QQNickname
	}
	if len(id.Aliases) > 0 {
		names["aliases"] = strings.Join(id.Aliases, ",")
	}
	return names
}

// AllCallNames returns every name that counts as a summon for this account:
// the call name, the QQ nickname, and the configured aliases, each once.
// AllCallNames 返回本账号所有算作召唤的称呼：呼叫名、QQ 昵称与配置的
// 别名，每个名字只出现一次。
func (in Input) AllCallNames() []string {
	id := in.CallIdentity
	if id == nil || id.BotID != in.Task.BotID {
		return nil
	}
	seen := make(map[string]bool, 3)
	names := make([]string, 0, 3)
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		names = append(names, name)
	}
	add(id.CallName)
	add(id.QQNickname)
	for _, alias := range id.Aliases {
		add(alias)
	}
	return names
}

// CallName returns the primary name used for prompt variables.
// CallName 返回提示词变量使用的主要称呼。
func (in Input) CallName() string {
	if in.CallIdentity == nil {
		return in.BotName
	}
	if in.CallIdentity.BotID != in.Task.BotID {
		return ""
	}
	if in.CallIdentity.CallName != "" {
		return in.CallIdentity.CallName
	}
	return in.CallIdentity.QQNickname
}

// CallNameVariable renders the prompt variable as JSON data in the dual-name contract.
// CallNameVariable 在双名契约中将提示词变量渲染成 JSON 数据。
func (in Input) CallNameVariable() string {
	name := in.CallName()
	if in.CallIdentity == nil || name == "" {
		return name
	}
	data, _ := json.Marshal(name)
	return string(data)
}

// Node phases recorded with every decision. The strings are stable because the
// administrative API and the console group steps by them.
// 决策步骤的阶段名。字符串保持稳定，管理 API 与控制台按它分组。
const (
	StepPreprocess = "preprocess"
	StepContext    = "context"
	StepClassify   = "classify"
	StepRules      = "rules"
	StepScore      = "score"
	StepFinal      = "final"
)

// Evidence is one short, human-readable fact supporting a node result.
// Evidence 是支撑节点结果的一条简短、可读事实。
type Evidence struct {
	Kind string
	Text string
}

// Step is one explainable node of a decision. NodeID, NodeVersion, Status,
// Branch, Summary, Evidence and DurationMS are the stable run contract used by
// the console; Detail carries the node-specific typed payload.
// Step 是决策中的一个可解释节点。NodeID、NodeVersion、Status、Branch、Summary、
// Evidence 与 DurationMS 是控制台使用的稳定运行契约；Detail 保存节点专属载荷。
type Step struct {
	Index       int
	Phase       string
	NodeID      string
	NodeVersion int
	Status      string
	Branch      string
	Summary     string
	ReasonCode  string
	Detail      map[string]any
	Evidence    []Evidence
	DurationMS  int64
}

// FinalDecision is the pipeline outcome recorded for evaluation.
// FinalDecision 是流水线输出，记录用于评估。
type FinalDecision struct {
	Decision   Decision
	ReasonCode string
	Provider   string
	Model      string
	// ScoreBreakdown is the explainable five-dimension result when scoring ran.
	// ScoreBreakdown 是评分运行时的可解释五维结果。
	ScoreBreakdown ScoreBreakdown `json:",omitempty"`
	// Scores keeps a flat key/value view for existing decision readers.
	// Scores 以扁平键值视图兼容既有决策读者。
	Scores        map[string]float64
	SceneID       string `json:",omitempty"`
	SceneClass    string `json:",omitempty"`
	Target        string `json:",omitempty"`
	HardRule      string `json:",omitempty"`
	ControlIntent string `json:",omitempty"`
	LatencyMS     int64
	WaitTimeMS    int64  `json:",omitempty"`
	RequestID     string `json:",omitempty"`
	RunID         string
	FlowVersion   string
	Steps         []Step
	ControlTask   string `json:",omitempty"`
	Snapshot      *DecisionSnapshot
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
