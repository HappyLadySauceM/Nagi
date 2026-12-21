// Intent pipeline and worker wiring adapters for the composition root.
// 组合根的意图流水线与工作器装配适配器。
package assembly

import (
	"context"
	"errors"
	"fmt"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	mediainfra "github.com/HappyLadySauceM/Nagi/internal/media/infrastructure"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
	"log/slog"
	"maps"
	"strings"
	"sync/atomic"
	"time"

	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components/tool"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	svc "github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agentapp "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	agentcontracts "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	einoinfra "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/eino"
	replytool "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/replytool"
	"github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/webpage"
	auditcontracts "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	conversationapp "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	directoryapp "github.com/HappyLadySauceM/Nagi/internal/directory/application"
	directorycontracts "github.com/HappyLadySauceM/Nagi/internal/directory/contracts"
	directoryinfra "github.com/HappyLadySauceM/Nagi/internal/directory/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/intent/shadowcapture"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	memoryinfra "github.com/HappyLadySauceM/Nagi/internal/memory/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	pluginsapp "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	pluginscontracts "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	einoTools "github.com/HappyLadySauceM/Nagi/internal/plugins/infrastructure/eino"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

// historyReader adapts the conversation service to the intent history port.
// historyReader 将会话服务适配为意图历史端口。
type historyReader struct {
	svc *conversationapp.Service
}

// RecentIntentMessages converts stored messages into intent messages; bot
// outgoing messages are marked so reply-to-bot and cooldown rules work.
// RecentIntentMessages 将存储消息转换为意图消息；出站消息标记为机器人，
// 供引用判定与冷却规则使用。
func (h historyReader) RecentIntentMessages(ctx context.Context, conversationID string, limit int) ([]intentdomain.Message, error) {
	msgs, err := h.svc.RecentMessages(ctx, conversationID, limit)
	return intentHistory(msgs, err)
}

func (h historyReader) RecentGroupIntentMessages(ctx context.Context, task intentdomain.Task, window time.Duration, limit int) ([]intentdomain.Message, error) {
	if task.Message.RowID > 0 {
		return intentHistory(h.svc.GroupQuotesBefore(ctx, task.BotID, task.TargetID, task.ConversationID, task.Message.RowID))
	}
	return intentHistory(h.svc.RecentGroupMessagesBefore(ctx, task.BotID, task.ConversationID, task.Message.RowID, task.Message.CreatedAt, window, limit))
}

func intentHistory(msgs []conversationdomain.Message, err error) ([]intentdomain.Message, error) {
	if err != nil {
		return nil, err
	}
	out := make([]intentdomain.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.Direction == conversationdomain.Outgoing && m.SentStatus == "failed" {
			continue
		}
		out = append(out, intentdomain.Message{
			RowID:     m.ID,
			Segments:  m.Segments,
			MessageID: m.PlatformMessageID,
			SenderID:  m.SenderID,
			IsBot:     m.BotID > 0 && m.SenderID == m.BotID,
			Text:      m.Text,
			CreatedAt: m.CreatedAt,
		})
	}
	return out, nil
}

// intentProcessor adapts the intent decider to the conversation JobProcessor port.
// intentProcessor 将意图决策器适配为会话的 JobProcessor 端口。
type intentProcessor struct {
	decider          *intentapp.Decider
	models           models.Snapshotter
	settings         *settingsapp.Provider
	consentProcessor func(context.Context, conversationdomain.Job) error
}

type runTimeoutKey struct{}

type runSettingsKey struct{}

func executionSettings(ctx context.Context, provider *settingsapp.Provider) settingsdomain.Settings {
	if snapshot, ok := ctx.Value(runSettingsKey{}).(settingsdomain.Settings); ok {
		return snapshot
	}
	return provider.Settings()
}

// Process converts the job into an intent task and runs the decision pipeline.
// Process 将任务转换为意图任务并执行决策流水线。
func (p intentProcessor) Process(ctx context.Context, job conversationdomain.Job) error {
	if job.ConsentProposalID != "" {
		if p.consentProcessor == nil {
			return errors.New("consent worker unavailable")
		}
		return p.consentProcessor(ctx, job)
	}
	timeout := 180 * time.Second
	if fixed, ok := ctx.Value(runTimeoutKey{}).(time.Duration); ok {
		if fixed > 0 && fixed < timeout {
			timeout = fixed
		}
	} else if p.settings != nil {
		if configured := time.Duration(p.settings.Settings().Agent.MaxRunDurationSeconds) * time.Second; configured > 0 && configured < timeout {
			timeout = configured
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if p.models != nil {
		ctx = p.models.ModelSnapshot(ctx)
	}
	if p.settings != nil {
		live := executionSettings(ctx, p.settings)
		cfg := intentRuntime(live)
		ctx = intentapp.WithRuntimeConfig(ctx, cfg)
	}
	ctx = mediainfra.WithCurrentImageReuse(ctx, job.BotID, job.ConversationID)
	return p.decider.ProcessTask(ctx, intentdomain.Task{
		JobID:          job.ID,
		ClaimToken:     job.ClaimToken,
		BotID:          job.BotID,
		Kind:           string(job.Kind),
		TargetID:       job.TargetID,
		ConversationID: job.ConversationID,
		Message: intentdomain.Message{
			RowID:     job.Message.ID,
			MessageID: job.Message.PlatformMessageID,
			SenderID:  job.Message.SenderID,
			Text:      job.Message.Text,
			CreatedAt: job.Message.CreatedAt,
		},
		Segments: job.Message.Segments,
	})
}

// activityReader adapts the conversation service to the intent activity port.
// activityReader 将会话服务适配为意图的活动元数据端口。
type activityReader struct {
	svc *conversationapp.Service
}

// BotReplyMeta forwards the metadata query without message bodies.
// BotReplyMeta 转发不含正文的元数据查询。
func (a activityReader) BotReplyMeta(ctx context.Context, conversationID string) (time.Time, int, error) {
	return a.svc.BotReplyMeta(ctx, conversationID)
}

// ConversationIDForScope locates an existing conversation without creating one.
// ConversationIDForScope 查找已有会话，不创建新会话。
func (a activityReader) ConversationIDForScope(ctx context.Context, botID int64, kind string, targetID int64) (string, error) {
	conversation, found, err := a.svc.GetConversation(ctx, botID, conversationdomain.Kind(kind), targetID)
	if err != nil {
		return "", err
	}
	if !found {
		return "", nil
	}
	return conversation.ID, nil
}

// buildToolsResolver returns the per-run tool snapshot filtered by the live
// settings, the conversation kind and the granted permissions. The registry is
// static after startup, so the snapshot is a cheap copy; the settings provider
// is read on every run, which is what makes console toggles effective without
// a restart.
// buildToolsResolver 返回单次运行的工具快照，按会话类型与已授予权限过滤。
// 注册表在启动后是静态的，快照只是廉价复制；配置提供者每次运行都会读取，
// 控制台的开关因此无需重启即可生效。
func buildToolsResolver(settings *settingsapp.Provider, registry *pluginsapp.Registry,
	fresh ...*scopeapp.Service,
) func(context.Context, agentcontracts.Request) []tool.BaseTool {
	return func(ctx context.Context, req agentcontracts.Request) []tool.BaseTool {
		live := settings.Settings()
		visible := registry.Snapshot()
		if len(visible) == 0 {
			return nil
		}
		// The granted set comes from the scope policy, never from the snapshot
		// itself: deriving it from the tools would make the guard self-approving.
		// 授予集合来自作用域策略，绝不来自工具快照本身：
		// 由工具推导会让守卫变成自证。
		granted := pluginsapp.ResolvePermissions(visible, live.Tools.PermissionDefaults, req.PermissionOverrides)
		// Suppression happens in the guard when a credential tool actually runs;
		// the granted set alone must not silence the conversation.
		// 脱敏由守卫在实际执行凭证工具时触发；仅凭授予集合不应静音会话。
		var replyStopped atomic.Bool
		scope := pluginsapp.Scope{
			ResourceToolsOnly: req.ResourceToolsOnly, MessageID: req.MessageID, AllowHistoryRead: req.AllowHistoryRead, AllowMemoryRead: req.AllowMemoryRead, AllowMemoryWrite: req.AllowMemoryWrite,
			BotID:          req.BotID,
			JobID:          req.JobID,
			ClaimToken:     req.ClaimToken,
			ConversationID: req.ConversationID,
			Kind:           req.Kind,
			TargetID:       req.TargetID,
			SenderID:       req.SenderID,
			Permissions:    granted,
			Record: func(run pluginscontracts.ToolRun) {
				// Failed sending tools stop further sends in this run.
				// 发送工具失败后停止本轮后续发送。
				if (run.ToolID == replytool.ToolID || run.ToolID == "qq.send_voice_current") && run.Status != pluginsapp.StatusOK {
					replyStopped.Store(true)
				}
				if req.OnToolRun == nil {
					return
				}
				req.OnToolRun(agentcontracts.ToolRun{
					ErrorCode: run.ErrorCode,
					ToolID:    run.ToolID,
					Status:    run.Status,
					Duration:  run.Duration,
					Bytes:     run.Bytes,
				})
			},
			Timeout:        time.Duration(live.Tools.TimeoutSeconds) * time.Second,
			MaxResultBytes: live.Tools.MaxResultBytes,
		}
		{
			scope.AuthorizeHistory = func(ctx context.Context) error {
				if len(fresh) == 0 || fresh[0] == nil {
					return fmt.Errorf("history authorization unavailable")
				}
				current, err := fresh[0].Resolve(ctx, req.BotID, scopedomain.ScopeType(req.Kind), req.TargetID)
				if err != nil {
					return err
				}
				if !current.Enabled || !current.AllowHistoryRead {
					return fmt.Errorf("history authorization revoked")
				}
				return nil
			}
			scope.Reauthorize = func(ctx context.Context, descriptor pluginscontracts.ToolDescriptor) error {
				if (descriptor.ReplyCurrent || descriptor.ID == replytool.ToolID || descriptor.Permission == replytool.Permission) && replyStopped.Load() {
					return fmt.Errorf("reply run already stopped")
				}
				// Settings are re-read here too, so revoking a permission takes
				// effect inside a running turn.
				// 这里同样重新读取配置：撤销权限对进行中的回合立即生效。
				latest := settings.Settings()
				if req.Proactive && intentcontracts.CheckReplyPlan(ctx) != nil {
					return fmt.Errorf("proactive request superseded")
				}
				if req.Proactive && (len(fresh) == 0 || fresh[0] == nil) {
					return fmt.Errorf("proactive authorization unavailable")
				}
				if len(fresh) == 0 || fresh[0] == nil {
					return nil
				}
				current, err := fresh[0].Resolve(ctx, req.BotID, scopedomain.ScopeType(req.Kind), req.TargetID)
				if err != nil {
					return err
				}
				if req.Proactive && (current.Version != req.PolicyVersion || current.ProactiveVersion != req.ProactiveVersion || !current.AllowsProactiveRead(req.TargetID, agentcontracts.ProactiveSource(descriptor.ID))) {
					return fmt.Errorf("proactive authorization revoked")
				}
				if !current.Enabled || current.ReplyMode == scopedomain.ModeObserveOnly {
					return fmt.Errorf("scope authorization revoked")
				}
				grants := pluginsapp.ResolvePermissions(visible, latest.Tools.PermissionDefaults, current.ToolPermissions)
				if (descriptor.ID == pluginscontracts.MemoryDetailToolID || descriptor.ID == pluginscontracts.MemorySearchToolID) && !current.AllowMemoryRead {
					return fmt.Errorf("memory read authorization revoked")
				}
				if descriptor.ID == pluginscontracts.HistorySearchToolID && (!current.AllowHistoryRead || !current.StoreMessages) {
					return fmt.Errorf("history search authorization revoked")
				}
				if descriptor.ID == pluginscontracts.MemorySourceToolID && (!current.AllowMemoryRead || !current.AllowHistoryRead) {
					return fmt.Errorf("memory source authorization revoked")
				}
				if !pluginsapp.Allowed(descriptor, grants) {
					return fmt.Errorf("tool authorization revoked")
				}
				return nil
			}
		}
		// The budget is per run and shared by every tool the model may call.
		// 调用预算按单次运行计算，并由模型可调用的全部工具共享。
		var calls atomic.Int64
		var internalRead atomic.Bool
		var proactiveReads atomic.Uint32
		budget := int64(live.Agent.MaxToolCalls)
		pair := req.ProactiveDiscovery && req.PermissionOverrides["proactive.history"] && req.PermissionOverrides["proactive.group_memory"] && req.AllowHistoryRead && req.AllowMemoryRead
		if req.Proactive && !pair || req.PublicSearchQuery != "" {
			budget = 1
		}
		if req.ResourceToolsOnly && (budget <= 0 || budget > 2) {
			budget = 2
		}
		wrapped := make([]pluginscontracts.RegisteredTool, 0, len(visible))
		for _, registered := range visible {
			if req.PublicSearchQuery != "" && (!req.ResourceToolsOnly || registered.Descriptor.ID != "web.search") {
				continue
			}
			if req.Proactive {
				id := registered.Descriptor.ID
				source := agentcontracts.ProactiveSource(id)
				if !req.ResourceToolsOnly || source == "" || !req.PermissionOverrides["proactive."+source] || !req.ProactiveDiscovery && id != "web.search" {
					continue
				}
				if id == pluginscontracts.MemorySearchToolID {
					registered.Descriptor.Description = "仅查询本群公开约定。subject 只允许 conversation。"
				}
			}
			if req.ResourceToolsOnly {
				if registered.Descriptor.ID == pluginscontracts.HistorySearchToolID {
					registered.Descriptor.Parameters = maps.Clone(registered.Descriptor.Parameters)
					delete(registered.Descriptor.Parameters, "sender_id")
					if req.Proactive {
						delete(registered.Descriptor.Parameters, "with_context")
					}
				}
				d := registered.Descriptor
				if !d.ReadOnly || d.EffectiveRiskLevel() != pluginscontracts.RiskRead || d.SideEffect || d.ReplyCurrent || d.Sensitive {
					continue
				}
				switch d.ID {
				case "web.search", "system.current_time", pluginscontracts.HistorySearchToolID, pluginscontracts.MemorySearchToolID:
				default:
					continue
				}
			}
			if req.HistorySearchOnly && registered.Descriptor.ID != pluginscontracts.HistorySearchToolID {
				continue
			}
			if memorycontracts.CrossGroupReadUsed(ctx) && !pluginsapp.ConsentReplyTool(registered.Descriptor.ID) {
				continue
			}
			// A tool that does not apply to the conversation kind never reaches
			// the model, so it cannot even request it; the execution-time check
			// inside the tool stays as the second line of defence.
			// 不适用于当前会话类型的工具不会到达模型，模型连请求它的机会都没有；
			// 工具内部的执行期校验仍作为第二道防线。
			if registered.Descriptor.Multimodal && req.CapabilitiesKnown && !req.ModelImages {
				continue
			}
			if !registered.Descriptor.AppliesTo(req.Kind) {
				continue
			}
			// Revoked tools never reach the model, so it cannot even request them.
			// 已撤销的工具不会到达模型，模型连请求它的机会都没有。
			if (registered.Descriptor.ID == pluginscontracts.MemoryDetailToolID || registered.Descriptor.ID == pluginscontracts.MemorySearchToolID) && !req.AllowMemoryRead {
				continue
			}
			if registered.Descriptor.ID == pluginscontracts.HistorySearchToolID && !req.AllowHistoryRead {
				continue
			}
			if registered.Descriptor.ID == pluginscontracts.MemorySourceToolID && (!req.AllowMemoryRead || !req.AllowHistoryRead) {
				continue
			}
			if !pluginsapp.Allowed(registered.Descriptor, granted) {
				continue
			}
			guarded := pluginsapp.Guard(scope, registered.Descriptor, registered.Invoke)
			registered.Invoke = func(ctx context.Context, argumentsInJSON string) (string, error) {
				// Never forward retrieved group or personal data into a subsequent public query.
				// 取用内部资料后禁止继续外部搜索，避免模型把检索结果带出会话。
				if req.ResourceToolsOnly {
					switch registered.Descriptor.ID {
					case pluginscontracts.HistorySearchToolID, pluginscontracts.MemorySearchToolID:
						internalRead.Store(true)
					case "web.search":
						if internalRead.Load() {
							if scope.Record != nil {
								scope.Record(pluginscontracts.ToolRun{ToolID: registered.Descriptor.ID, Status: pluginsapp.StatusDenied, ErrorCode: "internal_read"})
							}
							return "error: 已请求内部资料，本轮不能再联网搜索", nil
						}
					}
				}
				callNumber := calls.Add(1)
				duplicate := false
				if req.Proactive {
					// Web is exclusive. Each internal source owns one slot.
					// 公开搜索独占预算，两类内部来源各占一位。
					mask := uint32(3)
					switch registered.Descriptor.ID {
					case pluginscontracts.HistorySearchToolID:
						mask = 1
					case pluginscontracts.MemorySearchToolID:
						mask = 2
					}
					duplicate = proactiveReads.Or(mask)&mask != 0
				}
				if duplicate || budget > 0 && callNumber > budget {
					if scope.Record != nil {
						scope.Record(pluginscontracts.ToolRun{ToolID: registered.Descriptor.ID, Status: pluginsapp.StatusDenied, ErrorCode: "tool_call_budget"})
					}
					return "error: 工具调用次数已达上限，请直接回答", nil
				}
				if req.Proactive {
					ctx = pluginscontracts.WithProactiveLookup(ctx)
				}
				return guarded(ctx, argumentsInJSON)
			}
			wrapped = append(wrapped, registered)
		}
		if len(wrapped) == 0 {
			return nil
		}
		return einoTools.ToBaseTools(wrapped)
	}
}

// buildLangfuseCallback wires the Eino callback whenever telemetry is enabled.
// Model and tool spans are part of the trace even when content export is off:
// in that case the callback redacts values instead of disappearing.
// buildLangfuseCallback 在遥测开启时接入 Eino 回调。
// 即使正文导出关闭，模型与工具 span 仍属于 trace：此时回调脱敏取值，
// 而不是整体消失。
func buildLangfuseCallback(cfg observability.Config, logger *slog.Logger, provider *sdktrace.TracerProvider) *einoinfra.LangfuseHandler {
	handler, err := einoinfra.NewLangfuseHandler(context.Background(), provider, einoinfra.LangfuseConfig{
		BaseURL:       cfg.BaseURL,
		PublicKey:     cfg.PublicKey,
		SecretKey:     cfg.SecretKey,
		RedactContent: !cfg.ExportRawContent,
	})
	if err != nil {
		logger.Warn("eino langfuse callback disabled")
		return nil
	}
	return handler
}

// buildReplyExecutor wires the Eino-backed reply executor. The runtime is built
// lazily from the live settings so enabling generation or switching the model in
// the console needs no restart. Long-term memory reads through the separate
// allow_memory_read scope grant; it never reuses allow_history_read.
// buildReplyExecutor 装配 Eino 驱动的回复执行器。运行时按实时配置惰性构建，
// 控制台开启生成或切换模型因此无需重启。长期记忆通过独立的
// allow_memory_read 作用域授权读取，绝不复用 allow_history_read。
func buildReplyExecutor(drafts *agentapp.Drafts, cfg *config.Config, logger *slog.Logger, pool *db.Pool,
	settings *settingsapp.Provider,
	catalog *settingsapp.Service,
	promptService *intentapp.PromptService,
	mediaService media.MessageReader,
	attachments *conversationinfra.Repo,
	memberIdentities func(context.Context, int64, int64, []int64) (map[int64]directorycontracts.MemberIdentity, error),
	contactNickname func(context.Context, int64, int64) (string, error),
	scope *scopeapp.Service, conv *conversationapp.Service, memory memorycontracts.Reader, senders agentapp.SenderResolver,
	handler callbacks.Handler, sensitiveHandler callbacks.Handler, ledger *outboundapp.Coordinator,
	limits func(ctx context.Context, botID int64, kind string, targetID int64) outbounddomain.Limits,
	tools func(ctx context.Context, req agentcontracts.Request) []tool.BaseTool,
) (intentcontracts.ReplyExecutor, error) {
	if pool == nil || scope == nil || conv == nil || ledger == nil {
		return nil, nil
	}
	var handlers []callbacks.Handler
	if handler != nil {
		// Register per run so the callback never becomes global state.
		// 按 Run 注册，避免回调变成全局状态。
		handlers = []callbacks.Handler{handler}
	}
	live := settings.Settings()
	runtime := newModelRuntime(settings, catalog, tools, handlers, logger)
	if cfg.Memory.CrossGroupConsentRead {
		authority, err := memoryinfra.NewRepo(pool)
		if err != nil {
			return nil, err
		}
		runtime.consentGeneration = authority.ValidateConsentGeneration
	}
	if sensitiveHandler != nil {
		runtime.sensitiveHandlers = []callbacks.Handler{sensitiveHandler}
	}
	topicRepo, err := memoryinfra.NewRepo(pool)
	if err != nil {
		return nil, err
	}
	return agentapp.NewReplier(agentapp.Options{
		ReadPage: webpage.Read,
		Topics:   &memoryinfra.TopicSelector{Repo: topicRepo, Models: catalog, Limits: func(c context.Context) contextbudget.Config { return executionSettings(c, settings).Context }},
		Drafts:   drafts,
		Budget: func(ctx context.Context, task intentdomain.Task) agentapp.ReplyLimits {
			config := executionSettings(ctx, settings).Context
			resolved, err := catalog.ResolveModel(ctx, "generation", task.BotID, task.Kind, task.TargetID)
			if err != nil {
				return agentapp.ReplyLimits{}
			}
			p := resolved.Profile
			meter := contextbudget.For(p.Model)
			available, _ := config.Reply(p.ContextWindow, p.MaxOutputTokens)
			available -= meter.Count(task.Message.Text)
			return agentapp.ReplyLimits{Config: config, Meter: meter, Available: available}
		},
		CanSend: func(overrides map[string]bool) bool {
			if allowed, exists := overrides[replytool.Permission]; exists {
				return allowed
			}
			if allowed, exists := settings.Settings().Tools.PermissionDefaults[replytool.Permission]; exists {
				return allowed
			}
			return true
		},
		Media: mediaService, HistoryImages: attachments.HistoryImages, GroupMemberIdentities: memberIdentities, PrivatePeerName: contactNickname, Memory: memory, Runtime: runtime,
		Scopes:   scope,
		Senders:  senders,
		Recorder: conv,
		Outbound: ledger,
		Sending: outbounddomain.Limits{
			MaxMessages:        live.Agent.Sending.MaxMessagesPerRun,
			MaxCharsPerMessage: live.Agent.Sending.MaxCharsPerMessage,
			MaxTotalChars:      live.Agent.Sending.MaxTotalCharsPerRun,
		},
		SendingLimits: limits,
		Prompts:       promptService,
		BotName:       live.Role.BotName,
		MaxTokens:     live.AI.MaxOutputTokens,
		BotNameProvider: func(ctx context.Context) string {
			return executionSettings(ctx, settings).Role.BotName
		},
		MaxTokensProvider: func(ctx context.Context) int {
			return executionSettings(ctx, settings).AI.MaxOutputTokens
		},
		Logger: logger,
	})
}

// buildPromptService builds the shared prompt service. Runtime resolution never
// waits on Langfuse; tracing stays on the observability exporter.
// buildPromptService 构建共享 Prompt 服务。运行时解析不等待 Langfuse；追踪仍走观测导出。
func buildPromptService(_ *config.Config, logger *slog.Logger, pool *db.Pool, settings *settingsapp.Provider) (*intentapp.PromptService, error) {
	repo, err := intentinfra.NewPromptsRepo(pool)
	if err != nil {
		return nil, err
	}
	promptService := intentapp.NewPromptService(repo, logger, intentinfra.PromptCodec{})
	if settings != nil {
		// Read custom variables per resolve so console edits apply live.
		// 每次解析都读取自定义变量，控制台的改动因此实时生效。
		promptService.SetCustomVariables(func() map[string]string {
			return settings.Settings().Role.PromptVariableMap()
		})
	}
	return promptService, nil
}

// groupNicknameFor resolves the bot's nickname in one group conversation:
// the synced group card first, then the configured call name, the account
// nickname, and finally the role bot name.
// groupNicknameFor 解析机器人在某个群会话中的群昵称：优先目录里同步的
// 群名片，其次按账号配置的呼叫名、账号昵称，最后是角色机器人名。
func groupNicknameFor(ctx context.Context, directory *directoryapp.Service, accounts *svc.Accounts, settings *settingsapp.Provider, botID int64, targetType string, targetID int64) string {
	if targetType != string(scopedomain.ScopeGroup) || targetID <= 0 {
		return ""
	}
	if directory != nil {
		if card, err := directory.BotGroupCard(ctx, botID, targetID); err == nil && strings.TrimSpace(card) != "" {
			return strings.TrimSpace(card)
		}
	}
	role := settings.Settings().Role
	if configured := strings.TrimSpace(role.CallNames[botID]); configured != "" {
		return configured
	}
	if nick := accounts.BotNickname(botID); nick != "" {
		return nick
	}
	return role.BotName
}

func accountCallName(role settingsdomain.Role, accounts *svc.Accounts, botID int64) (name, source string) {
	if configured := role.CallNames[botID]; configured != "" {
		return configured, "account_config"
	}
	if account, single := accounts.Default(); single && account.OwnsBotID(botID) && role.BotName != "" {
		return role.BotName, "role"
	}
	return "", ""
}

// buildWorker wires the decision pipeline and the bounded worker. The worker is
// created whenever the database exists: with intent disabled it still consumes
// jobs (skipping the decision), so the console can switch the pipeline on later
// without a restart and without a backlog.
// buildWorker 装配决策流水线与有界工作器。只要数据库存在就创建工作器：
// 流水线关闭时它仍消费任务（跳过决策），
// 控制台因此可以在不重启、不积压的情况下随后启用。
func buildWorker(cfg *config.Config, logger *slog.Logger, pool *db.Pool,
	settings *settingsapp.Provider,
	catalog *settingsapp.Service,
	mediaService media.Transcriber,
	promptService *intentapp.PromptService,
	groupNickname func(ctx context.Context, botID int64, targetType string, targetID int64) string,
	scope *scopeapp.Service, conv *conversationapp.Service, accounts *svc.Accounts, executor intentcontracts.ReplyExecutor,
	identity *observability.Identities, audit auditcontracts.AIRecorder, consentProcessor func(context.Context, conversationdomain.Job) error, resume func(context.Context) (bool, error),
) (*conversationinfra.Worker, *intentinfra.DecisionsRepo, intentcontracts.SimulationEvaluator, *intentapp.PromptService, *intentapp.ReplayService, error) {
	if pool == nil || scope == nil || conv == nil {
		return nil, nil, nil, nil, nil, nil
	}
	if !settings.Settings().Intent.Enabled {
		logger.Info("intent pipeline starts disabled; stored messages are consumed without a decision",
			"hint", "enable the pipeline in 系统配置 to start replying")
	}

	semantic := newSemanticRouter(settings, catalog, logger)
	semantic.currentImageReader, _ = mediaService.(media.MessageReader)
	facts, err := memoryinfra.NewRepo(pool)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	directory, err := directoryinfra.NewRepo(pool)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	semantic.background = intentapp.IntentBackground{Topics: &memoryinfra.TopicSelector{Repo: facts, Models: catalog, Limits: func(c context.Context) contextbudget.Config { return executionSettings(c, settings).Context }}, Roles: promptService, Facts: facts, Grants: catalog, Scopes: scope, Profiles: facts, Core: facts,
		MemberIdentities: directory.GroupMemberIdentities, ContactNickname: directory.ContactNickname}
	semantic.imageBackground = imageBackground(catalog, semantic.background)
	decisionsRepo, err := intentinfra.NewDecisionsRepo(pool)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	decisionsRepo.SetReplyMemoryValidator(facts)
	semantic.relationSource = decisionsRepo.ReadGroupParticipationSource
	semantic.participationReplaySource = decisionsRepo.WithParticipationReplaySource
	semantic.imageSource = decisionsRepo.WithIntentImageSource
	semantic.pendingReplyInputOrigin = decisionsRepo.PendingReplyInputOrigin
	workers := cfg.Worker.Concurrency
	if executor != nil {
		if workers <= 0 {
			workers = 4
		}
		executor = &replyCapacity{next: executor, slots: make(chan struct{}, workers), optional: make(chan struct{}, max(1, workers-1))}
		workers += min(2, workers)
		executor = intentapp.ReplyInputMerger{Next: executor, Store: decisionsRepo, WithSearchReuse: pluginsapp.WithReplySearchReuse}
	}
	if promptService == nil {
		return nil, nil, nil, nil, nil, fmt.Errorf("assembly: prompt service required")
	}
	live := settings.Settings()
	transcripts, err := conversationinfra.NewRepo(pool)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	silencesRepo, err := intentinfra.NewSilencesRepo(pool)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	decider, err := intentapp.NewDecider(intentapp.Options{
		Media: mediaService, Transcripts: transcripts, Semantic: semantic,
		History: historyReader{svc: conv},
		TopicHistory: func(ctx context.Context, task intentdomain.Task, evidence []int64) ([]intentdomain.Message, error) {
			resolved, err := catalog.ResolveModel(ctx, "generation", task.BotID, task.Kind, task.TargetID)
			if err != nil {
				return nil, err
			}
			profile := resolved.Profile
			config := executionSettings(ctx, settings).Context
			budget, _ := config.Reply(profile.ContextWindow, profile.MaxOutputTokens)
			meter := contextbudget.For(profile.Model)
			budget -= meter.Count(task.Message.Text)
			read, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			q := conversationinfra.ContextQuery{Bot: task.BotID, Target: task.TargetID, Speaker: task.Message.SenderID, Trigger: task.Message.RowID, At: task.Message.CreatedAt, Conversation: task.ConversationID, Kind: task.Kind, Evidence: evidence, Budget: budget, Meter: meter}
			rows, err := transcripts.ReplyContext(read, q, config, profile, task.ReplyPlan.PolicyVersion)
			if err != nil {
				return nil, err
			}
			task.ReplyPlan.DigestID, task.ReplyPlan.DigestText, task.ReplyPlan.DigestRevision, task.ReplyPlan.DigestTokens = rows.Digest.ID, rows.Digest.Summary, rows.Digest.Revision, rows.Digest.Cost
			return intentHistory(rows.Messages, nil)
		},
		Activity: activityReader{svc: conv},
		Scopes:   scope,
		Recorder: decisionsRepo,
		Executor: executor,
		QueueLearning: func(ctx context.Context, request memorycontracts.LearningRequest) error {
			snapshot := settings.Current()
			if !settingsapp.EffectiveExtraction(snapshot.Settings, cfg.Memory.Extraction).Enabled {
				return nil
			}
			request.SettingsRevision = snapshot.Version
			_, err := facts.QueueCurrentLearning(ctx, request)
			return err
		},
		Silences:     silencesRepo,
		Engine:       engineConfig(live),
		IntentTokens: live.Context.IntentTokens,
		Provider:     live.Intent.Provider,
		Model:        live.Intent.Model,
		CallName: func(ctx context.Context, botID int64) (string, string) {
			return accountCallName(executionSettings(ctx, settings).Role, accounts, botID)
		},
		BotNickname:   accounts.BotNickname,
		GroupNickname: groupNickname,
		// The console changes these without a restart, so the decider reads
		// them per task instead of freezing the startup values.
		// 控制台可不停机修改这些值，因此决策器按任务读取，而不是固化启动值。
		Dynamic: func() intentapp.RuntimeConfig {
			return intentRuntime(settings.Settings())
		},
		Logger: logger,
	})
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	replayRepo, err := intentinfra.NewReplayEvaluationsRepo(pool)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	replayService := intentapp.NewReplayService(decider, decisionsRepo, decisionsRepo, replayRepo)
	repo, err := conversationinfra.NewRepo(pool)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	worker, err := conversationinfra.NewWorker(repo, intentProcessor{decider: decider, models: catalog, settings: settings, consentProcessor: consentProcessor}, conversationinfra.WorkerOptions{
		InterruptDecisionRuns: func(ctx context.Context) error {
			return errors.Join(decisionsRepo.InterruptExpiredDecisionRuns(ctx), decisionsRepo.RecoverInteractions(ctx))
		},
		Concurrency:    workers,
		MaxPending:     cfg.Worker.MaxPendingJobs,
		PollInterval:   cfg.Worker.PollInterval.D(),
		Identity:       identity,
		Audit:          audit,
		ResumeDelivery: resume,
		OnJobCommitted: relationShadowObserver(cfg.Observability.RelationShadowCapture, settings,
			func(ctx context.Context, source intentinfra.RelationShadowSource) (intentapp.RelationShadowInput, error) {
				return shadowcapture.Capture(ctx, decisionsRepo, source)
			}),
		AfterJobDone: func(ctx context.Context, job conversationdomain.Job) error {
			if job.ConsentProposalID != "" {
				return nil
			}
			ids, err := repo.ConfirmedJobOutboundIDs(ctx, job)
			if err != nil {
				return err
			}
			var projectionErr error
			for _, id := range ids {
				if _, err := decisionsRepo.ProjectConfirmedInteraction(ctx, id); err != nil {
					projectionErr = errors.Join(projectionErr, fmt.Errorf("project outbound %s: %w", id, err))
				}
			}
			return projectionErr
		},
		PrepareRun: func(ctx context.Context) (context.Context, int64) {
			snapshot := settings.Current()
			current := snapshot.Settings
			ctx = context.WithValue(ctx, runSettingsKey{}, current)
			ctx = settingsapp.WithModelCatalog(ctx, current.Models)
			ctx = context.WithValue(ctx, runTimeoutKey{}, time.Duration(current.Agent.MaxRunDurationSeconds)*time.Second)
			return ctx, snapshot.Version
		},
	}, logger)
	return worker, decisionsRepo, decider, promptService, replayService, err
}

func intentRuntime(s settingsdomain.Settings) intentapp.RuntimeConfig {
	return intentapp.RuntimeConfig{GroupParticipation: true, Enabled: s.Intent.Enabled, AIEnabled: s.AI.Enabled, IntentTokens: s.Context.IntentTokens, Provider: s.Intent.Provider, Model: s.Intent.Model, Engine: engineConfig(s)}
}

func engineConfig(settingsdomain.Settings) intentdomain.EngineConfig {
	return intentdomain.EngineConfig{AllowProactive: true}
}
