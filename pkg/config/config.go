// Package config represents the parsed runtime configuration model.
// Package config 表示解析完成的运行时配置模型及其装载逻辑。
// 优先级：默认值 → YAML → 环境变量（NAGI_ 前缀）→ 显式覆盖（Flags）。
package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/HappyLadySauceM/Nagi/pkg/logging"
	"github.com/HappyLadySauceM/Nagi/pkg/qq"
)

// Duration 支持在 YAML 中书写 "10s" 字符串或纳秒整数。
type Duration time.Duration

// D 返回标准库时长。
func (d Duration) D() time.Duration { return time.Duration(d) }

// UnmarshalYAML 实现 yaml.v3 自定义解码。
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var text string
	if err := value.Decode(&text); err != nil {
		return fmt.Errorf("config: 无法解析时长 %q: %w", value.Value, err)
	}
	text = strings.TrimSpace(text)
	if parsed, err := time.ParseDuration(text); err == nil {
		*d = Duration(parsed)
		return nil
	}
	if nanos, err := strconv.ParseInt(text, 10, 64); err == nil {
		*d = Duration(nanos)
		return nil
	}
	return fmt.Errorf("config: 无法解析时长 %q", text)
}

// Reconnect 是断线重连退避参数。
type Reconnect struct {
	Initial Duration `yaml:"initial"`
	Max     Duration `yaml:"max"`
}

// OnebotEndpoint 描述一个 SnowLuma OneBot v11 实例端点。
// 每个 QQ 账号在 SnowLuma 中拥有独立的 OneBot 实例，因此端点与账号是多对一关系：
// 端点只声明如何连接，账号身份在连接后经 get_login_info 自动识别。
type OnebotEndpoint struct {
	URL string `yaml:"url"`
	// AccessToken 与 OneBot 实现保持一致；空表示不鉴权。
	AccessToken string `yaml:"access-token"`
	// ExpectQQ 是配置声明的预期 QQ 号；非零时与登录信息不一致即拒绝该连接。
	ExpectQQ int64 `yaml:"expect-qq"`
}

// Onebot 是 OneBot v11 连接配置域。
type Onebot struct {
	// Endpoints 是全部 OneBot 端点；每个 QQ 账号对应一个端点，账号身份连接后自动识别。
	Endpoints []OnebotEndpoint `yaml:"endpoints"`
	// CallTimeout 是动作调用的响应超时。
	CallTimeout Duration `yaml:"call-timeout"`
	// HeartbeatTimeout 是心跳看门狗窗口；窗口内没有入站帧即断开重连，<= 0 关闭。
	HeartbeatTimeout Duration  `yaml:"heartbeat-timeout"`
	Reconnect        Reconnect `yaml:"reconnect"`
}

// Server 是管理 HTTP API 配置域。
type Server struct {
	Listen  string `yaml:"listen"`
	Enabled bool   `yaml:"enabled"`
	// AdminToken 为管理 API 的 Bearer Token；为空时仅允许本机（回环）监听且不鉴权，
	// 非回环监听必须显式配置 Token，否则启动失败。
	// AdminToken is the management API bearer token; empty disables auth and is
	// only accepted for loopback listeners, otherwise startup fails.
	AdminToken string `yaml:"admin-token"`
	// Enable only behind a trusted, authenticated management ingress.
	// 仅在可信且已鉴权的管理入口后启用。
	TrustedDecisionAudit bool `yaml:"trusted-decision-audit"`
}

// Log 是日志配置域。
type Log struct {
	Level string `yaml:"level"`
}

// Echo 是内置示例上下文配置域。
type Echo struct {
	Enabled bool   `yaml:"enabled"`
	Prefix  string `yaml:"prefix"`
}

// Database 是 PostgreSQL 连接配置域；dsn 为空时数据库功能不启用。
// Database is the PostgreSQL config domain; an empty dsn disables database features.
type Database struct {
	// DSN 是连接字符串，直接写在配置文件中。
	// DSN is the connection string, written directly in the config file.
	DSN string `yaml:"dsn"`
	// MaxConns 是连接池上限。
	// MaxConns is the pool size limit.
	MaxConns int32 `yaml:"max-conns"`
}

// Worker 是决策任务工作器配置域。
// Worker is the decision-job worker config domain.
type Worker struct {
	// Concurrency 是跨会话的全局并发上限。
	// Concurrency is the global cross-conversation concurrency bound.
	Concurrency int `yaml:"concurrency"`
	// MaxPendingJobs 是内存中待处理任务上限；超出部分留在数据库。
	// MaxPendingJobs is the in-memory pending limit; excess stays in the database.
	MaxPendingJobs int `yaml:"max-pending-jobs"`
	// PollInterval 是任务轮询间隔。
	// PollInterval is the job polling interval.
	PollInterval Duration `yaml:"poll-interval"`
}

// Extraction 是长期记忆候选抽取配置域。
// Extraction configures asynchronous long-term-memory candidate extraction.
type Extraction struct {
	// Enabled 缺省关闭；显式开启后只处理同时获得 enabled/store_messages/
	// allow_memory_write 三个作用域授权的会话。
	// Enabled defaults off; when explicitly enabled only scopes with all three
	// grants (enabled, store_messages and allow_memory_write) are processed.
	Enabled bool `yaml:"enabled"`
	// Concurrency 是抽取批次独立于回复链路的全局并发上限。
	// Concurrency bounds extraction batches independently of reply generation.
	Concurrency int `yaml:"concurrency"`
	// BatchMaxMessages 是单批最多合并的入站消息条数。
	// BatchMaxMessages is the maximum number of inbound messages coalesced into one batch.
	BatchMaxMessages int `yaml:"batch-max-messages"`
	// BatchMaxRunes 是单批消息正文的总字符预算；单条超长消息仍可独立成批。
	// BatchMaxRunes bounds the total text budget of one batch; one oversized
	// message still forms a batch on its own.
	BatchMaxRunes int `yaml:"batch-max-runes"`
	// MaxWait 是消息建任务后等待合并的最长时间。
	// MaxWait is the longest time a message waits for batch coalescing.
	MaxWait Duration `yaml:"max-wait"`
	// PollInterval 是 worker 轮询间隔。
	// PollInterval is the worker polling interval.
	PollInterval Duration `yaml:"poll-interval"`
	// LeaseDuration 限制单次处理租约时长。
	// LeaseDuration bounds one processing lease.
	LeaseDuration Duration `yaml:"lease-duration"`
	// MaxAttempts 是包含首次尝试的总尝试次数。
	// MaxAttempts is the total attempts including the first try.
	MaxAttempts int `yaml:"max-attempts"`
	// RetryDelays 是各次重试前的等待时间；最后一项可重复使用。
	// RetryDelays are the delays between attempts; the last value is reused.
	RetryDelays []Duration `yaml:"retry-delays"`
}

// Validate checks the limits shared by file and runtime extraction settings.
// Validate 校验文件与在线抽取配置共用的参数范围。
func (e Extraction) Validate() error {
	if e.Concurrency < 1 || e.Concurrency > 16 {
		return fmt.Errorf("config: memory.extraction.concurrency 必须在 1-16 之间")
	}
	if e.BatchMaxMessages < 1 || e.BatchMaxMessages > 1000 {
		return fmt.Errorf("config: memory.extraction.batch-max-messages 必须在 1-1000 之间")
	}
	if e.BatchMaxRunes < 1 || e.BatchMaxRunes > 1000000 {
		return fmt.Errorf("config: memory.extraction.batch-max-runes 必须在 1-1000000 之间")
	}
	if e.MaxWait.D() < 0 || e.MaxWait.D() > 10*time.Minute {
		return fmt.Errorf("config: memory.extraction.max-wait 必须在 0-10m 之间")
	}
	if e.PollInterval.D() <= 0 || e.PollInterval.D() > time.Minute {
		return fmt.Errorf("config: memory.extraction.poll-interval 必须在 (0,1m] 之间")
	}
	if e.LeaseDuration.D() <= 0 || e.LeaseDuration.D() > 30*time.Minute {
		return fmt.Errorf("config: memory.extraction.lease-duration 必须在 (0,30m] 之间")
	}
	if e.MaxAttempts < 1 || e.MaxAttempts > 10 {
		return fmt.Errorf("config: memory.extraction.max-attempts 必须在 1-10 之间")
	}
	if len(e.RetryDelays) == 0 {
		return fmt.Errorf("config: memory.extraction.retry-delays 至少需要一项")
	}
	for _, delay := range e.RetryDelays {
		if delay.D() <= 0 {
			return fmt.Errorf("config: memory.extraction.retry-delays 必须为正数")
		}
	}
	return nil
}

// Memory is the long-term memory configuration section.
// Memory 是长期记忆配置分区。
type Memory struct {
	CrossGroupConsentWrite       bool              `yaml:"cross-group-consent-write"`
	CrossGroupConsentRead        bool              `yaml:"cross-group-consent-read"`
	Extraction                   Extraction        `yaml:"extraction"`
	Maintenance                  MemoryMaintenance `yaml:"maintenance"`
	RecallRewriteModelProfileID  string            `yaml:"recall-rewrite-model-profile-id,omitempty"`
	RecallRewriteMaxOutputTokens int               `yaml:"recall-rewrite-max-output-tokens,omitempty"`
	ResearchToken                string            `yaml:"-" json:"-"`
}

type MemoryMaintenance struct {
	ProfileCapacity   int      `yaml:"profile-capacity"`
	GroupCapacity     int      `yaml:"group-capacity"`
	ReviewInterval    Duration `yaml:"review-interval"`
	ArchiveRetention  Duration `yaml:"archive-retention"`
	ModelProfileID    string   `yaml:"model-profile-id"`
	Concurrency       int      `yaml:"concurrency"`
	StorageCharacters int      `yaml:"storage-characters"`
	StorageTokens     int      `yaml:"storage-tokens"`
	BotStorageTokens  int      `yaml:"bot-storage-tokens"`
	DailyTokens       int      `yaml:"daily-tokens"`
	BatchOutputTokens int      `yaml:"batch-output-tokens"`
}

func DefaultMemoryMaintenance() MemoryMaintenance {
	return MemoryMaintenance{
		ProfileCapacity: 48, GroupCapacity: 256,
		ReviewInterval: Duration(24 * time.Hour), ArchiveRetention: Duration(30 * 24 * time.Hour),
		Concurrency: 1, StorageCharacters: 120000, StorageTokens: 160000,
		BotStorageTokens: 2000000, DailyTokens: 200000, BatchOutputTokens: 4096,
	}
}

func (m MemoryMaintenance) Validate() error {
	if m.ProfileCapacity < 1 || m.ProfileCapacity > 1000 || m.GroupCapacity < 1 || m.GroupCapacity > 10000 {
		return fmt.Errorf("config: memory.maintenance capacities out of range")
	}
	if m.ReviewInterval.D() < time.Minute || m.ReviewInterval.D() > 30*24*time.Hour {
		return fmt.Errorf("config: memory.maintenance.review-interval must be between 1m and 720h")
	}
	if m.Concurrency < 1 || m.Concurrency > 8 || m.StorageCharacters < 1 || m.StorageTokens < 1 || m.BotStorageTokens < m.StorageTokens ||
		m.BatchOutputTokens < 100 || m.BatchOutputTokens > 8192 || m.DailyTokens < m.BatchOutputTokens || m.DailyTokens > 100000000 {
		return fmt.Errorf("config: memory.maintenance model or storage budget out of range")
	}
	if m.ArchiveRetention.D() < time.Hour || m.ArchiveRetention.D() > 365*24*time.Hour {
		return fmt.Errorf("config: memory.maintenance.archive-retention must be between 1h and 8760h")
	}
	return nil
}

// AI supplies the initial generation settings; credentials are imported into the model catalogue once.
// AI 提供初始生成配置；凭证仅导入模型目录一次。
type AI struct {
	Enabled           bool     `yaml:"enabled"`
	BaseURL           string   `yaml:"base-url"`
	APIKey            string   `yaml:"api-key"`
	Model             string   `yaml:"model"`
	GenerationTimeout Duration `yaml:"generation-timeout"`
	MaxOutputTokens   int      `yaml:"max-output-tokens"`
}

// Intent 是意图决策配置域。
// Intent is the intent decision config domain.
type Intent struct {
	Enabled               bool     `yaml:"enabled"`
	Provider              string   `yaml:"provider"`
	Endpoint              string   `yaml:"endpoint"`
	APIKey                string   `yaml:"api-key"`
	Model                 string   `yaml:"model"`
	Timeout               Duration `yaml:"timeout"`
	ContinuationThreshold float64  `yaml:"continuation-threshold"`
	InterjectionThreshold float64  `yaml:"interjection-threshold"`
	AddressedOtherMax     float64  `yaml:"addressed-other-max"`
}

// Role holds the bot identity shared by intent judgment and reply generation.
// Role 保存意图判断与回复生成共用的机器人身份。
type Role struct {
	BotName string `yaml:"bot-name"`
}

// Context holds the conversation history budget shared by intent and generation.
// Context 保存意图判断与生成共用的会话历史预算。
type Context struct {
	HistoryLimit int `yaml:"history-limit"`
}

// Agent 是 Agent 运行时的执行限制。
// Agent holds the runtime limits of one reply generation.
type Agent struct {
	// MaxSteps 限制 ReAct 循环轮数，防止工具调用死循环。
	// MaxSteps bounds the ReAct loop so tool calls cannot spin forever.
	MaxSteps int `yaml:"max-steps"`
	// MaxToolCalls 限制单次运行的累计工具调用次数。
	// MaxToolCalls bounds the tool calls of one run.
	MaxToolCalls int `yaml:"max-tool-calls"`
	// MaxRunDuration 是单次运行的总时长上限（含模型与工具调用）。
	// MaxRunDuration bounds one run including model and tool calls.
	MaxRunDuration Duration `yaml:"max-run-duration"`
	// Sending 限制单次运行可发送的出站消息。
	// Sending bounds the outbound messages of one run.
	Sending Sending `yaml:"sending"`
}

// Sending 是单次 Agent 运行的出站消息预算；字符数按 Unicode 字符计。
// 零值表示不限制，因此默认预算保持宽松。
// Sending is the outbound budget of one agent run; character counts are runes.
// Zero means unlimited, so the built-in budget stays permissive.
type Sending struct {
	// MaxMessagesPerRun 限制一次运行的消息条数；0 表示不限。
	// MaxMessagesPerRun bounds the message count of one run; 0 means unlimited.
	MaxMessagesPerRun int `yaml:"max-messages-per-run"`
	// MaxCharsPerMessage 限制单条消息的字符数；0 表示不限。
	// MaxCharsPerMessage bounds one message in runes; 0 means unlimited.
	MaxCharsPerMessage int `yaml:"max-chars-per-message"`
	// MaxTotalCharsPerRun 限制一次运行的字符总数；0 表示不限。
	// MaxTotalCharsPerRun bounds the summed rune count of one run; 0 means unlimited.
	MaxTotalCharsPerRun int `yaml:"max-total-chars-per-run"`
}

// Messages 是全局消息留存配置。
// Messages is the global message retention configuration.
type Messages struct {
	// RetentionDays 是消息在库中的保留天数；0 表示不清理。
	// RetentionDays keeps messages for this many days; 0 disables cleanup.
	RetentionDays int `yaml:"retention-days"`
}

// Tools 是工具调用的初始限制与权限默认值；提供方启动时全部注册，
// 是否可用只由会话的能力授权决定。
// Tools seeds the per-call limits and permission defaults; every provider is
// registered at startup and availability follows the per-scope grant.
type Tools struct {
	// PermissionDefaults 按权限标识覆盖描述符兜底；未列出的权限保持兜底规则
	// （只读允许、其余拒绝），作用域覆盖的优先级更高。
	// PermissionDefaults overrides the descriptor fallback per permission;
	// unlisted permissions keep the fallback rule (read-only allowed, others
	// denied), and scope overrides take precedence.
	PermissionDefaults map[string]bool `yaml:"permission-defaults"`
	// Timeout 限制单次工具调用，默认 5s。
	// Timeout bounds one tool call; defaults to 5s.
	Timeout Duration `yaml:"timeout"`
	// MaxResultBytes 限制回给模型的结果大小，超出即拒绝。
	// MaxResultBytes bounds the result size returned to the model.
	MaxResultBytes int `yaml:"max-result-bytes"`
}

// Observability 是 OpenTelemetry/Langfuse 观测配置域；地址与凭据直接写在配置文件中。
// Observability is the OpenTelemetry/Langfuse config domain; endpoint and credentials are plain values.
type Observability struct {
	// RelationShadowCapture opts one group into worker capture summaries.
	// RelationShadowCapture 仅允许一个群导出工作器采集摘要。
	RelationShadowCapture *RelationShadowCapture `yaml:"relation-shadow-capture,omitempty"`
	// Enabled 为 false 时不初始化任何导出器，业务零开销。
	// When Enabled is false no exporter is initialized; business runs at zero cost.
	Enabled bool `yaml:"enabled"`
	// BaseURL 是 Langfuse 服务地址。
	// BaseURL is the Langfuse base URL.
	BaseURL string `yaml:"base-url"`
	// PublicKey 与 SecretKey 是 Langfuse 项目凭据。
	// PublicKey and SecretKey are the Langfuse project credentials.
	PublicKey string `yaml:"public-key"`
	SecretKey string `yaml:"secret-key"`
	// IngestionVersion 为 "4" 时携带 Langfuse v4 ingestion header。
	// IngestionVersion "4" adds the Langfuse v4 ingestion header.
	IngestionVersion string `yaml:"ingestion-version"`
	// ExportRawContent 控制是否上传消息正文；默认开启，关闭后 span 结构保留、
	// 正文替换为脱敏标记。
	// ExportRawContent controls whether message bodies are exported; it is on by
	// default, and disabling it keeps the span shape while replacing content
	// with a redaction marker.
	ExportRawContent bool `yaml:"export-raw-content"`
	// UserIDSecret 是生成发送者与账号假名的 HMAC 密钥；为空时不导出用户维度。
	// UserIDSecret keys the HMAC pseudonyms of senders and accounts; empty omits
	// the user dimension from traces.
	UserIDSecret string `yaml:"user-id-secret"`
	// RawIdentifiers 为 true 时直接导出原始 QQ 号，便于对照真实用户调试；
	// 默认 false，使用 HMAC 假名。
	// RawIdentifiers exports raw QQ numbers for debugging; false keeps the
	// default HMAC pseudonyms.
	RawIdentifiers bool `yaml:"raw-identifiers"`
	// Environment 标记部署环境（如 local/prod），为空时不写资源属性。
	// Environment labels the deployment; empty omits the resource attribute.
	Environment string `yaml:"environment"`
	// MediaArchive retains authorized media in S3-compatible storage and signs
	// short-lived administrator replay URLs.
	// MediaArchive 在兼容 S3 的存储中保留已授权媒体，并签发短时管理员回放 URL。
	MediaArchive MediaArchive `yaml:"media-archive"`
}

type RelationShadowCapture struct {
	BotID   int64 `yaml:"bot-id"`
	GroupID int64 `yaml:"group-id"`
}

// MediaArchive configures the S3-compatible store used for audit media.
// MediaArchive 配置审计媒体使用的兼容 S3 存储。
type MediaArchive struct {
	Enabled        bool   `yaml:"enabled"`
	Endpoint       string `yaml:"endpoint"`
	PublicEndpoint string `yaml:"public-endpoint"`
	AccessKey      string `yaml:"access-key"`
	SecretKey      string `yaml:"secret-key"`
	Bucket         string `yaml:"bucket"`
	Prefix         string `yaml:"prefix"`
	RetentionDays  int    `yaml:"retention-days"`
	InboundMaxMiB  int64  `yaml:"inbound-max-mib"`
}

// Config 是解析完成的运行时配置模型。
type Config struct {
	Onebot        Onebot        `yaml:"onebot"`
	Server        Server        `yaml:"server"`
	Log           Log           `yaml:"log"`
	Echo          Echo          `yaml:"echo"`
	Database      Database      `yaml:"database"`
	Worker        Worker        `yaml:"worker"`
	AI            AI            `yaml:"ai"`
	Role          Role          `yaml:"role"`
	Context       Context       `yaml:"context"`
	Agent         Agent         `yaml:"agent"`
	Memory        Memory        `yaml:"memory"`
	Messages      Messages      `yaml:"messages"`
	Tools         Tools         `yaml:"tools"`
	Intent        Intent        `yaml:"intent"`
	Observability Observability `yaml:"observability"`
}

// defaults 返回内置默认值。
func defaults() Config {
	return Config{
		Onebot: Onebot{
			Endpoints:        []OnebotEndpoint{{URL: "ws://127.0.0.1:3001"}},
			CallTimeout:      Duration(10 * time.Second),
			HeartbeatTimeout: Duration(60 * time.Second),
			Reconnect:        Reconnect{Initial: Duration(time.Second), Max: Duration(30 * time.Second)},
		},
		Server: Server{Listen: "127.0.0.1:5080", Enabled: true},
		Log:    Log{Level: "info"},
		Echo:   Echo{Enabled: true, Prefix: "/echo"},
		Database: Database{
			MaxConns: 10,
		},
		Worker: Worker{
			Concurrency:    4,
			MaxPendingJobs: 1000,
			PollInterval:   Duration(200 * time.Millisecond),
		},
		AI: AI{
			GenerationTimeout: Duration(25 * time.Second),
			MaxOutputTokens:   400,
		},
		Agent: Agent{
			MaxSteps:       6,
			MaxToolCalls:   5,
			MaxRunDuration: Duration(30 * time.Second),
			Sending: Sending{
				// Zero means unlimited; only the single-message cap is bounded by
				// the QQ text limit so one bubble can never be rejected on arrival.
				// 0 表示不限；只有单条上限取 QQ 文本上限，避免单条消息被客户端拒收。
				MaxMessagesPerRun:   0,
				MaxCharsPerMessage:  qq.MaxTextRunes,
				MaxTotalCharsPerRun: 0,
			},
		},
		Memory: Memory{Maintenance: DefaultMemoryMaintenance(), Extraction: Extraction{
			Enabled:          false,
			Concurrency:      1,
			BatchMaxMessages: 10,
			BatchMaxRunes:    4000,
			MaxWait:          Duration(5 * time.Second),
			PollInterval:     Duration(time.Second),
			LeaseDuration:    Duration(2 * time.Minute),
			MaxAttempts:      3,
			RetryDelays:      []Duration{Duration(30 * time.Second), Duration(2 * time.Minute)},
		}},
		Messages: Messages{
			RetentionDays: 30,
		},
		Tools: Tools{
			Timeout:        Duration(5 * time.Second),
			MaxResultBytes: 8192,
			// The reply tool is the product's core capability, so it is granted
			// by default; per-scope grants can still revoke it.
			// 连续回复是核心能力，默认授予；仍可按会话撤销。
			PermissionDefaults: map[string]bool{"qq.reply.current": true},
		},
		Observability: Observability{
			ExportRawContent: true,
			MediaArchive: MediaArchive{
				Prefix:        "nagi/",
				RetentionDays: 30,
				InboundMaxMiB: 512,
			},
		},
		Role:    Role{},
		Context: Context{HistoryLimit: 30},
		Intent: Intent{
			Provider:              "jev",
			Endpoint:              "https://api.typesafe.ai/v1/systemone",
			Model:                 "jev-latest",
			Timeout:               Duration(3 * time.Second),
			ContinuationThreshold: 0.80,
			InterjectionThreshold: 0.95,
			AddressedOtherMax:     0.60,
		},
	}
}

// Overrides 是命令行 Flags 的显式覆盖，优先级最高。
type Overrides struct {
	Listen   string
	LogLevel string
}

// Options 是装载配置的输入。
type Options struct {
	File      string
	Overrides Overrides
	// LookupEnv 用于测试注入；为空时使用 os.LookupEnv。
	LookupEnv func(string) (string, bool)
}

// Load 按优先级装配配置并校验。
func Load(opts Options) (*Config, error) {
	lookup := opts.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	cfg := defaults()
	var legacy legacyIntentSettings
	if opts.File != "" {
		data, err := os.ReadFile(opts.File)
		if err != nil {
			return nil, fmt.Errorf("config: 读取配置文件 %s 失败: %w", opts.File, err)
		}
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("config: 解析配置文件 %s 失败: %w", opts.File, err)
		}
		if err := yaml.Unmarshal(data, &legacy); err != nil {
			return nil, fmt.Errorf("config: 解析旧版配置字段 %s 失败: %w", opts.File, err)
		}
	}
	applyConfigCompatibility(&cfg, legacy)
	applyEnv(&cfg, lookup)
	applyOverrides(&cfg, opts.Overrides)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// legacyIntentSettings reads only the removed intent fields from old YAML so
// existing deployments keep their bot name and history budget after migration.
// legacyIntentSettings 只读取旧 YAML 中已移除的 intent 字段，使现有部署迁移后
// 仍保留机器人名称与历史预算。
type legacyIntentSettings struct {
	Intent struct {
		BotName      string `yaml:"bot-name"`
		HistoryLimit int    `yaml:"history-limit"`
	} `yaml:"intent"`
	Context struct {
		// Pointer distinguishes an absent context section from an explicit 0.
		// 指针用于区分未配置 context 与显式配置 0。
		HistoryLimit *int `yaml:"history-limit"`
	} `yaml:"context"`
}

// applyConfigCompatibility migrates legacy intent fields and applies the
// context history default after YAML decoding.
// applyConfigCompatibility 在 YAML 解码后迁移旧 intent 字段并补齐上下文历史默认值。
func applyConfigCompatibility(cfg *Config, legacy legacyIntentSettings) {
	if strings.TrimSpace(cfg.Role.BotName) == "" && strings.TrimSpace(legacy.Intent.BotName) != "" {
		cfg.Role.BotName = strings.TrimSpace(legacy.Intent.BotName)
	}
	if legacy.Context.HistoryLimit == nil && legacy.Intent.HistoryLimit > 0 {
		cfg.Context.HistoryLimit = legacy.Intent.HistoryLimit
	}
}

func applyEnv(cfg *Config, lookup func(string) (string, bool)) {
	if v, ok := lookup("NAGI_SERVER_LISTEN"); ok && strings.TrimSpace(v) != "" {
		cfg.Server.Listen = strings.TrimSpace(v)
	}
	if v, ok := lookup("NAGI_LOG_LEVEL"); ok && strings.TrimSpace(v) != "" {
		cfg.Log.Level = strings.TrimSpace(v)
	}
	// 数据库连接串由部署注入，避免把密码写进镜像或 ConfigMap。
	// Database DSN is injected by the deployment so passwords never live in the image.
	if v, ok := lookup("NAGI_DATABASE_DSN"); ok && strings.TrimSpace(v) != "" {
		cfg.Database.DSN = strings.TrimSpace(v)
	}
	// The pseudonym key is a runtime secret; the environment variable wins over
	// the config file so deployments never have to store it on disk.
	// 假名密钥属于运行时密钥；环境变量优先于配置文件，部署时无需落盘。
	if v, ok := lookup("NAGI_OBSERVABILITY_USER_ID_SECRET"); ok && strings.TrimSpace(v) != "" {
		cfg.Observability.UserIDSecret = strings.TrimSpace(v)
	}
	// Raw identifiers are a per-deployment debugging switch; an unparsable value
	// leaves the file setting untouched instead of silently relaxing privacy.
	// 原始标识属于按部署切换的调试开关；无法解析时保留文件配置，
	// 不因拼写错误悄悄放宽隐私设置。
	if v, ok := lookup("NAGI_OBSERVABILITY_RAW_IDENTIFIERS"); ok && strings.TrimSpace(v) != "" {
		if enabled, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			cfg.Observability.RawIdentifiers = enabled
		}
	}
	if v, ok := lookup("NAGI_MEMORY_RESEARCH_TOKEN"); ok {
		cfg.Memory.ResearchToken = strings.TrimSpace(v)
	}
	if v, ok := lookup("NAGI_MEMORY_EXTRACTION_ENABLED"); ok && strings.TrimSpace(v) != "" {
		if enabled, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			cfg.Memory.Extraction.Enabled = enabled
		}
	}
	if v, ok := lookup("NAGI_MEDIA_ARCHIVE_ENDPOINT"); ok && strings.TrimSpace(v) != "" {
		cfg.Observability.MediaArchive.Endpoint = strings.TrimSpace(v)
	}
	if v, ok := lookup("NAGI_MEDIA_ARCHIVE_PUBLIC_ENDPOINT"); ok && strings.TrimSpace(v) != "" {
		cfg.Observability.MediaArchive.PublicEndpoint = strings.TrimSpace(v)
	}
	if v, ok := lookup("NAGI_MEDIA_ARCHIVE_ACCESS_KEY"); ok && strings.TrimSpace(v) != "" {
		cfg.Observability.MediaArchive.AccessKey = strings.TrimSpace(v)
	}
	if v, ok := lookup("NAGI_MEDIA_ARCHIVE_SECRET_KEY"); ok && strings.TrimSpace(v) != "" {
		cfg.Observability.MediaArchive.SecretKey = strings.TrimSpace(v)
	}
}

func applyOverrides(cfg *Config, o Overrides) {
	if o.Listen != "" {
		cfg.Server.Listen = o.Listen
	}
	if o.LogLevel != "" {
		cfg.Log.Level = o.LogLevel
	}
}

// Validate 校验配置，并规范化 OneBot URL 的协议头（http/https 视作 ws/wss）。
func (c *Config) Validate() error {
	if err := c.Onebot.normalizeEndpoints(); err != nil {
		return err
	}

	if c.Onebot.CallTimeout.D() <= 0 {
		return fmt.Errorf("config: onebot.call-timeout 必须为正数")
	}
	if c.Onebot.Reconnect.Initial.D() <= 0 {
		return fmt.Errorf("config: onebot.reconnect.initial 必须为正数")
	}
	if c.Onebot.Reconnect.Max.D() < c.Onebot.Reconnect.Initial.D() {
		return fmt.Errorf("config: onebot.reconnect.max 不得小于 initial")
	}

	if c.Server.Enabled {
		host, port, err := net.SplitHostPort(c.Server.Listen)
		if err != nil {
			return fmt.Errorf("config: server.listen 无效: %w", err)
		}
		if host == "" {
			return fmt.Errorf("config: server.listen 需要显式主机地址；默认仅监听本机应使用 127.0.0.1")
		}
		portNum, err := strconv.Atoi(port)
		if err != nil || portNum <= 0 || portNum > 65535 {
			return fmt.Errorf("config: server.listen 端口无效: %s", port)
		}
		if strings.TrimSpace(c.Server.AdminToken) == "" && !isLoopbackHost(host) {
			return fmt.Errorf("config: server.listen 非本机监听（%s）时必须配置 server.admin-token", host)
		}
	}

	if _, err := logging.ParseLevel(c.Log.Level); err != nil {
		return err
	}
	if c.Echo.Enabled && strings.TrimSpace(c.Echo.Prefix) == "" {
		return fmt.Errorf("config: echo.enabled 时 echo.prefix 不能为空")
	}
	if c.Server.TrustedDecisionAudit && strings.TrimSpace(c.Server.AdminToken) == "" {
		return fmt.Errorf("config: server.trusted-decision-audit requires admin-token")
	}
	if c.Database.MaxConns <= 0 || c.Database.MaxConns > 12 {
		return fmt.Errorf("config: database.max-conns 必须介于 1 和 12 之间")
	}
	if c.Worker.Concurrency <= 0 {
		return fmt.Errorf("config: worker.concurrency 必须为正数")
	}
	if c.Worker.MaxPendingJobs <= 0 {
		return fmt.Errorf("config: worker.max-pending-jobs 必须为正数")
	}
	if c.Worker.PollInterval.D() <= 0 {
		return fmt.Errorf("config: worker.poll-interval 必须为正数")
	}
	if c.Memory.ResearchToken != "" &&
		(len(c.Memory.ResearchToken) < 32 || strings.TrimSpace(c.Server.AdminToken) == "" || c.Server.AdminToken == c.Memory.ResearchToken) {
		return fmt.Errorf("config: memory research requires distinct research and administrator credentials")
	}
	if err := c.Memory.Extraction.Validate(); err != nil {
		return err
	}
	if limit := c.Memory.RecallRewriteMaxOutputTokens; limit != 0 && (limit < 128 || limit > 2048) {
		return fmt.Errorf("config: memory.recall-rewrite-max-output-tokens must be between 128 and 2048")
	}
	if err := c.Memory.Maintenance.Validate(); err != nil {
		return err
	}
	if c.AI.Enabled {
		// AI replies are dispatched by the intent worker, so generation alone
		// never sends anything. Fail early instead of silently degrading.
		// AI 回复由意图决策流水线触发；只开启生成不会发出任何消息，故直接报错而非静默降级。
		if !c.Intent.Enabled {
			return fmt.Errorf("config: ai.enabled 必须同时设置 intent.enabled=true，否则消息只入库不会回复")
		}
		if strings.TrimSpace(c.AI.BaseURL) == "" {
			return fmt.Errorf("config: ai.enabled 时 ai.base-url 不能为空")
		}
		if strings.TrimSpace(c.AI.Model) == "" {
			return fmt.Errorf("config: ai.enabled 时 ai.model 不能为空")
		}
		if c.AI.GenerationTimeout.D() <= 0 || c.AI.MaxOutputTokens <= 0 {
			return fmt.Errorf("config: ai 超时与输出上限必须为正数")
		}
	}
	if c.Agent.MaxSteps <= 0 {
		return fmt.Errorf("config: agent.max-steps 必须为正数")
	}
	if c.Agent.MaxToolCalls <= 0 {
		return fmt.Errorf("config: agent.max-tool-calls 必须为正数")
	}
	if c.Agent.MaxRunDuration.D() <= 0 {
		return fmt.Errorf("config: agent.max-run-duration 必须为正数")
	}
	// Sending limits accept zero as "unlimited"; only negative or absurd values
	// are configuration errors.
	// 发送上限允许 0 表示不限；只有负值或明显越界才视为配置错误。
	if c.Agent.Sending.MaxMessagesPerRun < 0 || c.Agent.Sending.MaxMessagesPerRun > 100 {
		return fmt.Errorf("config: agent.sending.max-messages-per-run 必须在 0-100 之间（0 为不限）")
	}
	if c.Agent.Sending.MaxCharsPerMessage < 0 || c.Agent.Sending.MaxCharsPerMessage > 100000 {
		return fmt.Errorf("config: agent.sending.max-chars-per-message 必须在 0-100000 之间（0 为不限）")
	}
	if c.Agent.Sending.MaxTotalCharsPerRun < 0 || c.Agent.Sending.MaxTotalCharsPerRun > 1000000 {
		return fmt.Errorf("config: agent.sending.max-total-chars-per-run 必须在 0-1000000 之间（0 为不限）")
	}
	if c.Agent.Sending.MaxTotalCharsPerRun > 0 && c.Agent.Sending.MaxCharsPerMessage > c.Agent.Sending.MaxTotalCharsPerRun {
		return fmt.Errorf("config: agent.sending.max-chars-per-message 不得大于 max-total-chars-per-run")
	}
	if c.Messages.RetentionDays < 0 || c.Messages.RetentionDays > 3650 {
		return fmt.Errorf("config: messages.retention-days 必须在 0-3650 之间（0 为不清理）")
	}
	if c.Tools.Timeout.D() <= 0 || c.Tools.MaxResultBytes <= 0 {
		return fmt.Errorf("config: tools.timeout 与 tools.max-result-bytes 必须为正数")
	}
	if c.Context.HistoryLimit < 1 || c.Context.HistoryLimit > 200 {
		return fmt.Errorf("config: context.history-limit 必须在 1-200 之间")
	}
	if c.Intent.Enabled {
		if c.Intent.Provider != "jev" && c.Intent.Provider != "openai" {
			return fmt.Errorf("config: intent.provider must be jev or openai")
		}
		if strings.TrimSpace(c.Intent.Endpoint) == "" || strings.TrimSpace(c.Intent.Model) == "" {
			return fmt.Errorf("config: intent.enabled 时 endpoint 与 model 不能为空")
		}
		if c.Intent.Timeout.D() <= 0 {
			return fmt.Errorf("config: intent.timeout 必须为正数")
		}
		if c.Intent.ContinuationThreshold <= 0 || c.Intent.ContinuationThreshold > 1 ||
			c.Intent.InterjectionThreshold <= 0 || c.Intent.InterjectionThreshold > 1 ||
			c.Intent.AddressedOtherMax <= 0 || c.Intent.AddressedOtherMax > 1 {
			return fmt.Errorf("config: intent 阈值必须在 (0,1] 区间")
		}
	}
	archive := c.Observability.MediaArchive
	if archive.Enabled {
		if archive.InboundMaxMiB < 1 || archive.InboundMaxMiB > 2048 {
			return fmt.Errorf("config: observability.media-archive.inbound-max-mib must be between 1 and 2048")
		}
		if archive.RetentionDays < 1 || archive.RetentionDays > 3650 {
			return fmt.Errorf("config: observability.media-archive.retention-days 必须在 1-3650 之间")
		}
		if strings.TrimSpace(c.Database.DSN) == "" {
			return fmt.Errorf("config: 启用 observability.media-archive 时必须配置 database.dsn")
		}
		if strings.TrimSpace(archive.Endpoint) == "" || strings.TrimSpace(archive.AccessKey) == "" ||
			strings.TrimSpace(archive.SecretKey) == "" || strings.TrimSpace(archive.Bucket) == "" ||
			strings.TrimSpace(archive.PublicEndpoint) == "" {
			return fmt.Errorf("config: 启用 observability.media-archive 时必须配置 endpoint、public-endpoint、access-key、secret-key 与 bucket")
		}
		u, err := url.Parse(archive.Endpoint)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("config: observability.media-archive.endpoint 必须是 http(s) URL")
		}
		public, err := url.Parse(archive.PublicEndpoint)
		if err != nil || public.Host == "" || (public.Scheme != "http" && public.Scheme != "https") {
			return fmt.Errorf("config: observability.media-archive.public-endpoint 必须是 http(s) URL")
		}
	}
	return nil
}

// normalizeEndpoints 校验端点列表：至少一个端点，统一 ws/wss 协议头，
// 拒绝重复端点与非法 expect-qq。
// normalizeEndpoints validates the endpoint list: at least one endpoint,
// normalized ws/wss scheme, no duplicates and a non-negative expect-qq.
func (o *Onebot) normalizeEndpoints() error {
	if len(o.Endpoints) == 0 {
		return fmt.Errorf("config: onebot.endpoints 至少需要配置一个 SnowLuma OneBot 端点")
	}
	seen := make(map[string]struct{}, len(o.Endpoints))
	for i := range o.Endpoints {
		endpoint := &o.Endpoints[i]
		normalized, err := normalizeWSURL(endpoint.URL)
		if err != nil {
			return fmt.Errorf("config: onebot.endpoints[%d].url 无效: %w", i, err)
		}
		endpoint.URL = normalized
		if _, ok := seen[normalized]; ok {
			return fmt.Errorf("config: onebot.endpoints[%d] 与已有端点重复: %s", i, normalized)
		}
		seen[normalized] = struct{}{}
		if endpoint.ExpectQQ < 0 {
			return fmt.Errorf("config: onebot.endpoints[%d].expect-qq 不能为负数", i)
		}
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func normalizeWSURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("不能为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "ws", "wss":
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return "", fmt.Errorf("协议 %q 不受支持，请使用 ws:// 或 wss://", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("缺少主机地址")
	}
	return u.String(), nil
}

// compile-time 保证 slog 被用于校验而非其他用途
var _ = slog.LevelInfo
