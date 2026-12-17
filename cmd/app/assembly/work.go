// Package assembly is the composition root binding ports to adapters.
// Package assembly 是组合根：将端口与具体适配器显式绑定，不含业务规则。
package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	agentapp "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	mediainfra "github.com/HappyLadySauceM/Nagi/internal/media/infrastructure"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	modelinfra "github.com/HappyLadySauceM/Nagi/internal/models/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	mcpaccessapp "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/application"
	mcpaccessrepo "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"

	"github.com/cloudwego/eino/components/tool"

	svc "github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agentcontracts "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	replytool "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/replytool"
	auditcontracts "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	auditinfra "github.com/HappyLadySauceM/Nagi/internal/audit/infrastructure"
	botapp "github.com/HappyLadySauceM/Nagi/internal/bot/application"
	botcontracts "github.com/HappyLadySauceM/Nagi/internal/bot/contracts"
	conversationapp "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	directoryapp "github.com/HappyLadySauceM/Nagi/internal/directory/application"
	directoryinfra "github.com/HappyLadySauceM/Nagi/internal/directory/infrastructure"
	echoapp "github.com/HappyLadySauceM/Nagi/internal/echo/application"
	echoinfra "github.com/HappyLadySauceM/Nagi/internal/echo/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	memoryinfra "github.com/HappyLadySauceM/Nagi/internal/memory/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	observabilityinfra "github.com/HappyLadySauceM/Nagi/internal/observability/infrastructure"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	obcontracts "github.com/HappyLadySauceM/Nagi/internal/onebot/contracts"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	obinfra "github.com/HappyLadySauceM/Nagi/internal/onebot/infrastructure"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outboundcontracts "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	pluginsapp "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	pluginscontracts "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/plugins/infrastructure/builtin"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scopecontracts "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

// handshakeTimeout bounds each dial attempt.
// handshakeTimeout 限定单次拨号时限。
const handshakeTimeout = 10 * time.Second

// AccountRuntime holds one connection's transport, client and dispatcher.
// AccountRuntime 持有单条连接的传输、客户端与分发器。
type AccountRuntime struct {
	Endpoint   string
	ExpectedQQ int64
	Transport  *obinfra.Transport
	Client     *obapp.ClientService
	Dispatcher *botapp.Dispatcher
	// Connection is the registry entry used to reject a mismatched identity.
	// Connection 是注册表条目，用于拒绝身份不匹配的连接。
	Connection *svc.AccountConnection
}

// Runtime holds the assembled runtime components.
// Runtime 持有已装配的运行时组件。
type Runtime struct {
	// Accounts is one runtime per configured endpoint.
	// Accounts 是每个已配置端点对应的运行时。
	Accounts []*AccountRuntime
	// Registry routes account-scoped operations by bot id.
	// Registry 按 bot id 路由账号级操作。
	Registry *svc.Accounts
	Handlers []botcontracts.Handler

	// Directory, Scope, Conversation, Memory and Audit are nil when pool is nil
	// (no database configured); Worker is nil until intent is enabled.
	// pool 为 nil（未配置数据库）时 Directory、Scope、Conversation、Memory 与 Audit 为 nil；
	// intent 未启用时 Worker 为 nil。
	Directory            *directoryapp.Service
	Scope                *scopeapp.Service
	Conversation         *conversationapp.Service
	Memory               *memoryapp.Service
	Audit                auditcontracts.Recorder
	MCPAccess            *mcpaccessapp.Service
	InboundPreviewSource intentcontracts.InboundPreviewSource
	InboundPreview       intentcontracts.InboundPreview
	// AIAudit stores mandatory worker-run facts separately from best-effort
	// management audit entries.
	// AIAudit 独立保存必须落库的 worker 运行事实，不与尽力而为的管理审计混用。
	AIAudit auditcontracts.AIStore
	// MediaArchive stores audit media and runs retention cleanup.
	// MediaArchive 负责审计媒体存储与保留期清理。
	MediaArchive   *auditinfra.MediaArchive
	InboundArchive *mediainfra.InboundArchive
	Worker         *conversationinfra.Worker
	Drafts         *agentapp.Drafts
	// Decisions reads recorded intent decisions; nil until intent is enabled.
	// Decisions 读取已记录的意图决策；intent 未启用时为 nil。
	Decisions       intentcontracts.DecisionReader
	IntentSimulator intentcontracts.SimulationEvaluator
	Prompts         *intentapp.PromptService
	IntentReplayer  *intentapp.ReplayService
	// Outbound lists delivery records for the run detail API.
	// Outbound 为运行详情 API 列出投递记录。
	Outbound *outboundinfra.Repo
	// SendingPolicies stores per-scope outbound switches.
	// SendingPolicies 存储按作用域的出站开关。
	SendingPolicies *outboundinfra.PoliciesRepo
	// Stats may be nil when pool is nil.
	// pool 为 nil 时 Stats 可为 nil。
	Stats svc.StatsProvider
	// ShutdownLangfuse flushes the Eino callback; nil when it is not wired.
	// ShutdownLangfuse 刷新 Eino 回调；未接入时为 nil。
	ShutdownLangfuse func(context.Context) error
	Telemetry        *observability.Telemetry
	// CloseTools releases registered tool providers; nil when none are wired.
	// CloseTools 释放已注册的工具提供方；未接入时为 nil。
	CloseTools func(context.Context) error
	// Tools is the startup tool registry; nil when AI generation is disabled.
	// Tools 是启动时的工具注册表；AI 生成关闭时为 nil。
	Tools *pluginsapp.Registry
	// Settings is the runtime-editable configuration service; nil without a
	// database because edits must be persisted.
	// Settings 是运行时可编辑配置服务；未配置数据库时为 nil，因为改动必须持久化。
	Settings *settingsapp.Service
	// SettingsProvider is the live snapshot every run reads.
	// SettingsProvider 是每次运行读取的实时快照。
	SettingsProvider *settingsapp.Provider
	// ExtractionWorker runs asynchronous memory candidate extraction when configured.
	// ExtractionWorker 在已配置数据库时运行异步记忆候选提取。
	DigestWorker      *conversationinfra.DigestWorker
	ExtractionWorker  *memoryapp.ExtractionWorker
	MemoryMaintenance *memoryapp.MaintenanceWorker
}

// Assemble wires one connection per configured endpoint, registers the shared
// business handlers on each dispatcher and, when a database pool is provided,
// builds the directory, scope, conversation and memory services.
// Assemble 为每个已配置端点装配一条连接，把共享处理器注册到每个分发器，
// 并在提供数据库连接池时装配目录、作用域、会话与记忆服务。
func Assemble(ctx context.Context, cfg *config.Config, logger *slog.Logger, pool *db.Pool) (_ *Runtime, err error) {
	registry := svc.NewAccounts()
	accounts := make([]*AccountRuntime, 0, len(cfg.Onebot.Endpoints))
	for _, endpoint := range cfg.Onebot.Endpoints {
		connLogger := logger.With("endpoint", endpoint.URL)
		transport := obinfra.NewTransport(obinfra.Options{
			URL:              endpoint.URL,
			AccessToken:      endpoint.AccessToken,
			HandshakeTimeout: handshakeTimeout,
			ReconnectInitial: cfg.Onebot.Reconnect.Initial.D(),
			ReconnectMax:     cfg.Onebot.Reconnect.Max.D(),
			HeartbeatTimeout: cfg.Onebot.HeartbeatTimeout.D(),
		}, connLogger)
		client := obapp.NewClientService(transport, cfg.Onebot.CallTimeout.D(), connLogger)
		transport.Attach(client, client)
		connection := svc.NewAccountConnection(endpoint.URL, endpoint.ExpectQQ, client)
		connection.BindDial(transport.SetDialing, transport.Dialing)
		if err := registry.Add(connection); err != nil {
			return nil, err
		}
		accounts = append(accounts, &AccountRuntime{
			Endpoint:   endpoint.URL,
			ExpectedQQ: endpoint.ExpectQQ,
			Transport:  transport,
			Client:     client,
			Connection: connection,
		})
	}

	rt := &Runtime{Accounts: accounts, Registry: registry}
	handlers, err := buildBuiltins(cfg, registry)
	if err != nil {
		return nil, err
	}

	var relay *tracingRelay
	startTracing := func(settings *settingsapp.Service) error {
		if relay == nil {
			relay = newTracingRelay(cfg.Observability, settings, logger)
			rt.ShutdownLangfuse = relay.shutdownCallbacks
			rt.Telemetry = &observability.Telemetry{Shutdown: relay.shutdownTelemetry}
		}
		return relay.Sync(ctx)
	}
	defer func() {
		if err != nil && rt.Telemetry != nil {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if rt.ShutdownLangfuse != nil {
				_ = rt.ShutdownLangfuse(shutdownCtx)
			}
			_ = rt.Telemetry.Shutdown(shutdownCtx)
		}
	}()

	identities := observability.NewIdentities(cfg.Observability.UserIDSecret, cfg.Observability.RawIdentifiers)

	var memoryRepo *memoryinfra.Repo
	if pool != nil {
		if rt.Directory, err = buildDirectory(registry, pool, logger); err != nil {
			return nil, err
		}
		if rt.Scope, err = buildScope(pool); err != nil {
			return nil, err
		}
		if rt.Conversation, err = buildConversation(pool, logger, cfg.Observability.MediaArchive.Enabled, cfg.Memory.CrossGroupConsentWrite); err != nil {
			return nil, err
		}
		if memoryRepo, err = memoryinfra.NewRepo(pool, cfg.Memory.Maintenance); err != nil {
			return nil, err
		}
		memoryRepo.EnableMemoryUsage()
		if rt.Memory, err = buildMemory(memoryRepo, rt.Scope, cfg.Memory.CrossGroupConsentRead); err != nil {
			return nil, err
		}
		var mcpClients *mcpaccessrepo.Repository
		mcpClients, err = mcpaccessrepo.NewRepository(pool.Client)
		if err != nil {
			return nil, err
		}
		if rt.MCPAccess, err = mcpaccessapp.New(mcpClients, cfg.Server.AdminToken, cfg.Memory.ResearchToken); err != nil {
			return nil, err
		}
		if rt.Audit, err = auditinfra.NewRecorder(pool); err != nil {
			return nil, err
		}
		if rt.AIAudit, err = auditinfra.NewAIRecorder(pool); err != nil {
			return nil, err
		}
		if rt.Stats, err = observabilityinfra.NewStatsRepo(pool); err != nil {
			return nil, err
		}
		// The ingress only persists messages for scopes the administrator
		// explicitly enabled, so it is safe to register whenever the database
		// is configured; default-deny keeps everything off until then.
		// 入站处理器仅为管理员显式开启的作用域持久化消息，因此配置了数据库
		// 即可注册；默认拒绝保证在授权前一切关闭。
		ingress, ingressErr := conversationinfra.NewIngress(rt.Conversation, rt.Scope, identities, logger)
		if ingressErr != nil {
			return nil, ingressErr
		}
		if cfg.Observability.MediaArchive.Enabled {
			ingress.EnableFileNotices()
		}
		ingress.SetResearchIngress(rt.Memory, cfg.Memory.ResearchToken != "")
		handlers = append(handlers, ingress)
		// Membership notices keep group_members current without polling OneBot.
		// 成员变更通知让群成员目录保持最新，无需轮询 OneBot。
		membership, membershipErr := directoryinfra.NewMembershipHandler(rt.Directory, logger)
		if membershipErr != nil {
			return nil, membershipErr
		}
		handlers = append(handlers, membership)
		outboundRepo, outboundErr := outboundinfra.NewRepo(pool)
		if outboundErr != nil {
			return nil, outboundErr
		}
		outboundRepo.SetGatePermissions(func() []pluginscontracts.RegisteredTool { return rt.Tools.Snapshot() })
		ledger, ledgerErr := outboundapp.NewCoordinator(outboundRepo)
		if ledgerErr != nil {
			return nil, ledgerErr
		}
		rt.Outbound = outboundRepo
		policiesRepo, policyErr := outboundinfra.NewPoliciesRepo(pool)
		if policyErr != nil {
			return nil, policyErr
		}
		rt.SendingPolicies = policiesRepo
		cacheRoot, cacheErr := os.UserCacheDir()
		if cacheErr != nil {
			return nil, cacheErr
		}
		mediaService := mediainfra.NewService(nil, mediaAccounts{accounts: registry}, filepath.Join(cacheRoot, "nagi", "media"))
		mediaService.Audio = modelinfra.ArkAudio{}
		if cfg.Observability.MediaArchive.Enabled {
			queue, ok := rt.AIAudit.(auditcontracts.ArtifactQueue)
			if !ok {
				return nil, fmt.Errorf("ai audit media queue is unavailable")
			}
			archive, archiveErr := auditinfra.NewMediaArchive(queue, auditinfra.MediaArchiveOptions{
				Endpoint: cfg.Observability.MediaArchive.Endpoint, AccessKey: cfg.Observability.MediaArchive.AccessKey,
				PublicEndpoint: cfg.Observability.MediaArchive.PublicEndpoint,
				SecretKey:      cfg.Observability.MediaArchive.SecretKey, Bucket: cfg.Observability.MediaArchive.Bucket,
				Prefix:    cfg.Observability.MediaArchive.Prefix,
				Retention: time.Duration(cfg.Observability.MediaArchive.RetentionDays) * 24 * time.Hour,
				Logger:    logger,
			})
			if archiveErr != nil {
				return nil, archiveErr
			}
			rt.MediaArchive = archive
			mediaService.Archiver = archive
			rt.InboundArchive, archiveErr = mediainfra.NewInboundArchive(pool, mediaService, rt.Scope, mediainfra.InboundArchiveOptions{
				Endpoint: cfg.Observability.MediaArchive.Endpoint, Bucket: cfg.Observability.MediaArchive.Bucket,
				AccessKey: cfg.Observability.MediaArchive.AccessKey, SecretKey: cfg.Observability.MediaArchive.SecretKey,
				Prefix: cfg.Observability.MediaArchive.Prefix, MaxBytes: cfg.Observability.MediaArchive.InboundMaxMiB << 20,
			}, logger)
			if archiveErr != nil {
				return nil, archiveErr
			}
		}
		attachmentRepo, attachmentErr := conversationinfra.NewRepo(pool)
		if attachmentErr != nil {
			return nil, attachmentErr
		}
		var toolsResolver func(context.Context, agentcontracts.Request) []tool.BaseTool
		toolRegistry := pluginsapp.NewRegistry()
		providers := []pluginscontracts.ToolProvider{
			builtin.NewTimeProvider(),
			builtin.NewWebSearchProvider(func() ([]string, string, string, error) {
				return rt.Settings.WebSearchConfig()
			}),
			builtin.NewHistoryProvider(conversationapp.NewHistorySearch(attachmentRepo, rt.Scope,
				func() int { return rt.SettingsProvider.Settings().Messages.RetentionDays })),
			builtin.NewMemoryProvider(rt.Memory, conversationSourceAdapter{svc: rt.Conversation}),
			&mediainfra.VideoProvider{Service: mediaService, Attachments: attachmentRepo},
			builtin.WithoutPublicDuplicates(builtin.NewQQProvider(groupInfoResolver{accounts: rt.Registry})),
			builtin.WithoutPublicDuplicates(builtin.NewQQMemberProvider(groupInfoResolver{accounts: rt.Registry})),
			builtin.WithoutPublicDuplicates(builtin.NewQQAdminProvider(groupInfoResolver{accounts: rt.Registry})),
			builtin.WithoutPublicDuplicates(builtin.NewQQProfileProvider(groupInfoResolver{accounts: rt.Registry})),
		}

		publicAccount := func(botID int64) (obcontracts.PublicAPI, bool) {
			conn, ok := rt.Registry.Lookup(botID)
			if !ok {
				return nil, false
			}
			return conn.Client, true
		}
		publicOptions := replytool.Options{Ledger: ledger}
		publicOptions.Authorize = func(ctx context.Context, run pluginsapp.Scope) (outbounddomain.Limits, error) {
			current, err := rt.Scope.Resolve(ctx, run.BotID, scopedomain.ScopeType(run.Kind), run.TargetID)
			if err != nil {
				return outbounddomain.Limits{}, err
			}
			mode := outboundcontracts.DecisionReplyMode(ctx)
			if !current.Enabled || !current.StoreMessages || current.ReplyMode == scopedomain.ModeObserveOnly ||
				mode != "" && mode != string(current.ReplyMode) || run.AllowHistoryRead && !current.AllowHistoryRead {
				return outbounddomain.Limits{}, fmt.Errorf("source scope disabled")
			}
			permissions := pluginsapp.ResolvePermissions(rt.Tools.Snapshot(), rt.SettingsProvider.Settings().Tools.PermissionDefaults, current.ToolPermissions)
			if !permissions[replytool.Permission] {
				return outbounddomain.Limits{}, pluginsapp.Denied("发送消息未授权")
			}
			limits, err := sendingLimitsFor(ctx, policiesRepo, rt.SettingsProvider.Settings(), run.BotID, run.Kind, run.TargetID)
			limits.StopAfterFailure = true
			limits.MaxPerHour = current.MaxRepliesPerHour
			return limits, err
		}
		// A cross-conversation action must respect the target's own state; a
		// disabled or observe-only conversation never asked to be touched.
		// 跨会话动作必须遵守目标会话自身状态：停用或仅观察的会话不应被操作。
		authorizeTarget := func(ctx context.Context, kind string, targetID int64) error {
			scope, ok := pluginsapp.ScopeFrom(ctx)
			if !ok {
				return fmt.Errorf("missing scope")
			}
			policy, err := rt.Scope.Resolve(ctx, scope.BotID, scopedomain.ScopeType(kind), targetID)
			if err != nil {
				return err
			}
			if !policy.Enabled || policy.ReplyMode == scopedomain.ModeObserveOnly {
				return pluginsapp.Denied("目标会话未启用")
			}
			return nil
		}
		publicOptions.AuthorizeTarget = authorizeTarget
		providers = append(providers, builtin.NewPublicProvider(builtin.PublicOptions{Account: publicAccount, StoredMessage: attachmentRepo.StoredPublicMessage, AuthorizeTarget: authorizeTarget, GroupRole: func(ctx context.Context, botID, groupID int64) (string, error) {
			if rt.Directory == nil {
				return "", nil
			}
			return rt.Directory.BotGroupRole(ctx, botID, groupID)
		}, Send: func(ctx context.Context, c obdomain.PublicCommand) (pluginscontracts.SendReceipt, error) {
			scope, ok := pluginsapp.ScopeFrom(ctx)
			if !ok {
				return pluginscontracts.SendReceipt{}, fmt.Errorf("missing scope")
			}
			api, ok := publicAccount(scope.BotID)
			if !ok {
				return pluginscontracts.SendReceipt{}, fmt.Errorf("account unavailable")
			}
			return replytool.SendPublic(ctx, publicOptions, c, api.ExecutePublic)
		}}))
		voiceOptions := publicOptions
		voiceOptions.Senders = replySenders{accounts: registry}
		voiceOptions.Recorder = rt.Conversation
		voiceOptions.Speech = mediaService
		providers = append(providers, replytool.NewVoiceProvider(voiceOptions))
		for _, providerImpl := range providers {
			if registerErr := toolRegistry.Register(context.Background(), providerImpl); registerErr != nil {
				_ = toolRegistry.Close(context.Background())
				return nil, registerErr
			}
		}
		rt.Tools = toolRegistry
		rt.CloseTools = toolRegistry.Close
		// Settings are assembled right after the registry: the provider list and
		// the permission set come from what actually registered.
		// 配置在注册表之后装配：提供方列表与权限集合都来自真正注册成功的结果。
		settingsService, settingsProvider, settingsErr := buildSettings(cfg, logger, pool, toolRegistry)
		if settingsErr != nil {
			return nil, settingsErr
		}
		rt.Scope.SetModels(settingsService)
		rt.Scope.SetPermissionResolver(func(overrides map[string]bool) scopeapp.PermissionState {
			live := settingsProvider.Settings()
			visible := toolRegistry.Snapshot()
			return scopeapp.PermissionState{
				Defaults:  pluginsapp.ResolvePermissions(visible, live.Tools.PermissionDefaults, nil),
				Effective: pluginsapp.ResolvePermissions(visible, live.Tools.PermissionDefaults, overrides),
			}
		})
		if rt.Directory != nil {
			rt.Scope.SetGroupRoleResolver(rt.Directory.BotGroupRole)
		}
		rt.Scope.SetGroupRoleRequirement(func(permission string) string {
			return pluginsapp.RequiredGroupRole(toolRegistry.Snapshot(), permission)
		})
		rt.Settings = settingsService
		rt.SettingsProvider = settingsProvider
		rt.DigestWorker = &conversationinfra.DigestWorker{Repo: attachmentRepo, Settings: func() contextbudget.Config { return settingsProvider.Settings().Context }, Resolve: settingsService.ResolveLiveModel, Generate: modelinfra.GenerateDigest, Logger: logger}
		ingress.SetNameCallMatcher(func(botID int64, message string) bool {
			name, _ := accountCallName(settingsProvider.Settings().Role, rt.Registry, botID)
			match, _ := intentdomain.NameCall(message, map[string]string{"call_name": name, "qq_nickname": rt.Registry.BotNickname(botID)})
			return match
		})
		if err := startTracing(settingsService); err != nil {
			return nil, err
		}
		callbacks, sensitiveCallbacks := relay.callbacks()
		promptService, promptErr := buildPromptService(cfg, logger, pool, settingsProvider)
		if promptErr != nil {
			return nil, promptErr
		}
		groupNickname := func(ctx context.Context, botID int64, targetType string, targetID int64) string {
			return groupNicknameFor(ctx, rt.Directory, rt.Registry, settingsProvider, botID, targetType, targetID)
		}
		if promptService != nil {
			promptService.SetGroupNicknameResolver(groupNickname)
		}
		rt.InboundPreviewSource, rt.InboundPreview = buildInboundPreview(pool, rt, promptService, memoryRepo)
		rewriter := memoryinfra.NewModelRecallRewriter(settingsService, promptService, func() string {
			return settingsProvider.Settings().Role.BotName
		})
		rewriter.Configure(cfg.Memory.RecallRewriteModelProfileID, cfg.Memory.RecallRewriteMaxOutputTokens)
		rt.Memory.SetRecallRewriter(rewriter)
		rt.Memory.SetLearningEnabled(func() bool {
			return settingsapp.EffectiveExtraction(settingsProvider.Settings(), cfg.Memory.Extraction).Enabled
		})
		maintenanceModel := memoryinfra.NewModelMaintenance(settingsService, memoryRepo.ValidateMaintenanceBatch)
		maintenanceModel.Configure(cfg.Memory.Maintenance, memoryRepo.ReserveDreamTokens, memoryRepo.RecordDreamUsage)
		rt.MemoryMaintenance = memoryapp.NewMaintenanceWorker(memoryRepo, maintenanceModel, logger, cfg.Memory.Maintenance.Concurrency)
		learningLimits := func() contextbudget.Config { return settingsProvider.Settings().Context }
		indexModel := memoryinfra.NewModelExtractor(settingsService).WithLimits(learningLimits)
		extractionWorker, extractionWorkerErr := memoryapp.NewExtractionWorker(
			memoryRepo,
			memoryinfra.NewModelExtractor(settingsService, promptService).WithImages(mediaService, attachmentRepo.HistoryImages).WithLimits(learningLimits),
			rt.Scope,
			memoryapp.ExtractionWorkerOptions{
				IndexRecall: func(ctx context.Context, enabled func() bool) error {
					return memoryRepo.IndexRecall(ctx, indexModel, enabled)
				},
				Runtime: func() memoryapp.ExtractionWorkerOptions {
					snapshot := settingsProvider.Current()
					live := snapshot.Settings
					extraction := settingsapp.EffectiveExtraction(live, cfg.Memory.Extraction)
					delays := make([]time.Duration, 0, len(extraction.RetryDelays))
					for _, delay := range extraction.RetryDelays {
						delays = append(delays, delay.D())
					}
					tokens, wait := live.Context.LearningTokens, 30
					if live.Extraction != nil {
						wait = live.Extraction.WaitMinutes
					}
					return memoryapp.ExtractionWorkerOptions{
						SettingsRevision: snapshot.Version,
						Enabled:          func() bool { return live.AI.Enabled && extraction.Enabled },
						Concurrency:      extraction.Concurrency, TokenBudget: tokens,
						MaxWait:      time.Duration(wait) * time.Minute,
						PollInterval: extraction.PollInterval.D(), MaxAttempts: extraction.MaxAttempts,
						RetryDelays: delays, Lease: extraction.LeaseDuration.D(),
						BotName: func() string { return live.Role.BotName },
					}
				},
				Portrait: memoryinfra.NewPortraitGenerator(func(ctx context.Context, usage string, bot int64, kind string, id int64) (models.Resolved, error) {
					live := settingsProvider.Settings()
					if !live.AI.Enabled || !settingsapp.EffectiveExtraction(live, cfg.Memory.Extraction).Enabled {
						return models.Resolved{}, fmt.Errorf("memory learning disabled")
					}
					return settingsService.ResolveLiveModel(ctx, usage, bot, kind, id)
				}, learningLimits),
				PromptResolver: memoryinfra.NewExtractionPromptResolver(promptService),
			},
			logger,
		)
		if extractionWorkerErr != nil {
			return nil, extractionWorkerErr
		}
		rt.ExtractionWorker = extractionWorker
		logger.Info("tools registered",
			"count", len(toolRegistry.Snapshot()),
			"providers", len(toolRegistry.Manifests()))
		mediaService.Models = settingsService
		toolsResolver = buildToolsResolver(settingsProvider, toolRegistry, rt.Scope)
		rt.Drafts = &agentapp.Drafts{}
		executor, executorErr := buildReplyExecutor(rt.Drafts, cfg, logger, pool, settingsProvider, settingsService, promptService, mediaService, attachmentRepo, rt.Directory.GroupMemberIdentities, rt.Directory.ContactNickname, rt.Scope, rt.Conversation, rt.Memory, registry, callbacks, sensitiveCallbacks, ledger,
			func(ctx context.Context, botID int64, kind string, targetID int64) outbounddomain.Limits {
				limits, err := sendingLimitsFor(ctx, policiesRepo, settingsProvider.Settings(), botID, kind, targetID)
				if err != nil {
					// A lookup failure must not widen the budget: fall back to a
					// single short message instead of an empty (unlimited) set.
					// 查询失败不得放宽预算：退回单条短消息，而不是空的（无限制）集合。
					return outbounddomain.Limits{MaxMessages: 1, MaxCharsPerMessage: 500, MaxTotalChars: 500}
				}
				return limits
			}, toolsResolver)
		if executorErr != nil {
			return nil, executorErr
		}
		consentRepo, consentErr := memoryinfra.NewRepo(pool)
		if consentErr != nil {
			return nil, consentErr
		}
		outboundRepo.SetDeliveryReadValidator(consentRepo)
		outboundRepo.SetConsentGate(memoryinfra.ConsentSendGate{Enabled: cfg.Memory.CrossGroupConsentWrite, ReadEnabled: cfg.Memory.CrossGroupConsentRead})
		consentProcessor := consentPromptProcessor(cfg.Memory.CrossGroupConsentWrite, consentRepo, registry, rt.Scope, ledger, policiesRepo, settingsProvider)
		resume := func(ctx context.Context) (bool, error) {
			return outboundRepo.ResumeNext(ctx, func(ctx context.Context, record outbounddomain.Record) (id int64, err error) {
				defer func() {
					if errors.Is(err, obapp.ErrNotConnected) || errors.Is(err, obapp.ErrClosed) {
						err = outbounddomain.ErrDispatchNotWritten
					}
				}()
				sender, ok := (replySenders{accounts: registry}).ReceiptSender(record.BotID)
				if !ok {
					return 0, outbounddomain.ErrDispatchNotWritten
				}
				var payload struct {
					Segments json.RawMessage `json:"segments"`
				}
				if err := json.Unmarshal([]byte(record.Payload), &payload); err != nil {
					return 0, err
				}
				segments, err := obdomain.SegmentsFromWire(payload.Segments)
				if err != nil {
					return 0, err
				}
				if obdomain.ActionName(record.Action) == obdomain.ActionSendMessage {
					api, ok := publicAccount(record.BotID)
					if !ok {
						return 0, outbounddomain.ErrDispatchNotWritten
					}
					command := obdomain.PublicCommand{Name: obdomain.ActionSendMessage, Segments: segments}
					if record.TargetKind == "group" {
						command.MessageType = obdomain.TypeGroup
						command.GroupID = obdomain.GroupID(record.TargetID)
					} else {
						command.MessageType = obdomain.TypePrivate
						command.UserID = obdomain.UserID(record.TargetID)
					}
					result, err := api.ExecutePublic(ctx, command)
					if result.Async {
						return 0, err
					}
					return result.MessageID, err
				}
				if record.TargetKind == "group" {
					return sender.SendGroupMessageReceipt(ctx, obdomain.GroupID(record.TargetID), segments...)
				}
				return sender.SendPrivateMessageReceipt(ctx, obdomain.UserID(record.TargetID), segments...)
			}, func(record outbounddomain.Record) bool {
				conn, ok := registry.Lookup(record.BotID)
				return ok && conn.Connected()
			})
		}
		worker, decisions, simulator, prompts, replayer, workerErr := buildWorker(cfg, logger, pool, settingsProvider, settingsService, mediaService, promptService, groupNickname, rt.Scope, rt.Conversation, rt.Registry, executor, identities, rt.AIAudit, consentProcessor, resume)
		if workerErr != nil {
			return nil, workerErr
		}
		if decisions != nil {
			outboundRepo.SetInteractionLifecycle(decisions.CheckInteractionDelivery, func(ctx context.Context, id string) {
				if _, err := decisions.ProjectConfirmedInteraction(ctx, id); err != nil {
					logger.Warn("project confirmed interaction failed", "outbound_id", id, "error", err)
				}
			})
		}
		rt.Worker = worker
		rt.Decisions = decisions
		rt.IntentSimulator = simulator
		rt.Prompts = prompts
		rt.IntentReplayer = replayer
	}

	// Without a database there is still a snapshot so every consumer can read
	// settings unconditionally; it only carries the config-file baseline.
	// 没有数据库时仍提供快照，各消费方因此可以无条件读取配置；
	// 此时它只承载配置文件基线。
	if rt.SettingsProvider == nil {
		settingsService, provider, settingsErr := buildSettings(cfg, logger, nil, nil)
		if settingsErr != nil {
			return nil, settingsErr
		}
		rt.SettingsProvider = provider
		if err := startTracing(settingsService); err != nil {
			return nil, err
		}
	}

	// Every connection shares the same handler set; the dispatcher supplies the
	// account identity so handlers never infer it from global state.
	// 所有连接共享同一套处理器；账号身份由分发器提供，处理器不推断全局状态。
	var authorizer scopecontracts.Authorizer
	if rt.Scope != nil {
		authorizer = rt.Scope
	}
	for _, account := range accounts {
		account.Dispatcher = botapp.NewDispatcher(account.Client, account.Client, authorizer, logger)
		for _, handler := range handlers {
			if err := account.Dispatcher.Register(handler); err != nil {
				return nil, fmt.Errorf("register handler %s on %s: %w", handler.Name(), account.Endpoint, err)
			}
		}
	}
	rt.Handlers = handlers
	if relay != nil {
		if rt.Settings != nil {
			signals := make(chan struct{}, 1)
			rt.Settings.OnChange(func() {
				select {
				case signals <- struct{}{}:
				default:
				}
			})
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case <-signals:
						if ctx.Err() != nil {
							return
						}
						if err := relay.Sync(ctx); err != nil {
							logger.Warn("langfuse reload failed", "error", err)
						}
					}
				}
			}()
		}
		relay.markStartup(ctx)
	}
	return rt, nil
}

// buildConversation binds the pgx repository to the conversation service.
// buildConversation 将 pgx 仓库绑定到会话服务。
func buildConversation(pool *db.Pool, logger *slog.Logger, archiveEnabled, consentEnabled bool) (*conversationapp.Service, error) {
	scopeRepo, err := scopeinfra.NewRepo(pool)
	if err != nil {
		return nil, err
	}
	memoryRepo, err := memoryinfra.NewRepo(pool)
	if err != nil {
		return nil, err
	}
	opts := []conversationinfra.RepoOption{
		conversationinfra.WithMemoryAuthorizationStamper(scopeRepo),
		conversationinfra.WithConsentIngress(memoryRepo, consentEnabled),
		conversationinfra.WithSourceRecallMemory(memoryRepo),
	}
	if archiveEnabled {
		opts = append(opts, conversationinfra.WithInboundAttachments(30*24*time.Hour))
	}
	repo, err := conversationinfra.NewRepo(pool, opts...)
	if err != nil {
		return nil, err
	}
	return conversationapp.NewService(repo, logger)
}

// buildMemory binds the pgx repository to the memory service.
// buildMemory 将 pgx 仓库绑定到记忆服务。
func buildMemory(repo *memoryinfra.Repo, scopeService *scopeapp.Service, crossGroupConsent ...bool) (*memoryapp.Service, error) {
	service, err := memoryapp.NewService(repo)
	if err != nil {
		return nil, err
	}
	if len(crossGroupConsent) > 0 {
		service.SetCrossGroupConsentRead(crossGroupConsent[0])
	}
	if scopeService != nil {
		service.SetMemoryAuthorizer(scopeService)
		service.SetReadPolicies(scopeService)
	}
	return service, nil
}

// buildDirectory binds the pgx repository and the account registry to the
// directory service, so every query is scoped to one account.
// buildDirectory 将 pgx 仓库与账号注册表绑定到目录服务，使每次查询都属于单个账号。
func buildDirectory(accounts *svc.Accounts, pool *db.Pool, logger *slog.Logger) (*directoryapp.Service, error) {
	repo, err := directoryinfra.NewRepo(pool)
	if err != nil {
		return nil, err
	}
	return directoryapp.NewService(repo, accounts, logger)
}

// buildScope binds the pgx repository to the scope service.
// buildScope 将 pgx 仓库绑定到作用域服务。
func buildScope(pool *db.Pool) (*scopeapp.Service, error) {
	repo, err := scopeinfra.NewRepo(pool)
	if err != nil {
		return nil, err
	}
	return scopeapp.NewService(repo)
}

// buildBuiltins mounts built-in sample contexts; new contexts follow this path.
// buildBuiltins 挂载内置示例上下文；新增业务上下文遵循相同路径。
func buildBuiltins(cfg *config.Config, accounts *svc.Accounts) ([]botcontracts.Handler, error) {
	var handlers []botcontracts.Handler
	if cfg.Echo.Enabled {
		service, err := echoapp.NewService(accounts, cfg.Echo.Prefix)
		if err != nil {
			return nil, fmt.Errorf("assemble echo context: %w", err)
		}
		handlers = append(handlers, echoinfra.NewHandler(service, cfg.Echo.Prefix))
	}
	return handlers, nil
}

// conversationSourceAdapter exposes only exact stored message text to the
// built-in memory source tool.
// conversationSourceAdapter 只向内置记忆来源工具暴露确切已存消息文本。
type conversationSourceAdapter struct{ svc *conversationapp.Service }

func (a conversationSourceAdapter) MessageSource(ctx context.Context, botID, messageID int64) (string, string, bool, error) {
	if a.svc == nil {
		return "", "", false, nil
	}
	message, found, err := a.svc.MessageSource(ctx, botID, messageID)
	return message.ConversationID, message.Text, found, err
}

// groupInfoResolver adapts the account registry to the tool's narrow port.
// groupInfoResolver 把账号注册表适配为工具所需的窄接口。
type groupInfoResolver struct {
	accounts *svc.Accounts
}

// GroupInfoReader resolves the query client of one account.
// GroupInfoReader 解析单个账号的查询客户端。
func (r groupInfoResolver) GroupInfoReader(botID int64) (builtin.GroupInfoReader, bool) {
	reader, ok := r.accounts.InfoReader(botID)
	if !ok {
		return nil, false
	}
	return reader, true
}

// GroupMemberReader resolves the member reader of one account; the same
// InfoReader backs both group and member queries.
// GroupMemberReader 解析单个账号的成员读取器；群信息与成员查询共用同一个 InfoReader。
func (r groupInfoResolver) GroupMemberReader(botID int64) (builtin.MemberInfoReader, bool) {
	reader, ok := r.accounts.InfoReader(botID)
	if !ok {
		return nil, false
	}
	return reader, true
}

// GroupBanner resolves the moderation surface of one account.
// GroupBanner 解析单个账号的管理能力。
func (r groupInfoResolver) GroupBanner(botID int64) (builtin.GroupBanner, bool) {
	admin, ok := r.accounts.GroupAdmin(botID)
	if !ok {
		return nil, false
	}
	return admin, true
}

// GroupProfiler resolves the profile moderation surface of one account.
// GroupProfiler 解析单个账号的名片与移出能力。
func (r groupInfoResolver) GroupProfiler(botID int64) (builtin.GroupProfiler, bool) {
	admin, ok := r.accounts.GroupAdmin(botID)
	if !ok {
		return nil, false
	}
	return admin, true
}

// replySenders adapts the account registry to the reply tool's narrow sender port.
// replySenders 把账号注册表适配为回复工具的窄发送端口。
type replySenders struct{ accounts *svc.Accounts }

// ReceiptSender returns the sender of one account; never another account's.
// ReceiptSender 返回某账号的发送能力，绝不借用其它账号。
func (s replySenders) ReceiptSender(botID int64) (replytool.Sender, bool) {
	sender, ok := s.accounts.ReceiptSender(botID)
	if !ok {
		return nil, false
	}
	return sender, true
}

// sendingLimitsFor resolves the outbound budget of one send: the per-scope
// policy wins, the live settings provide the fallback. Reading the settings
// here is what makes console edits apply to the next send.
// sendingLimitsFor 解析单次发送的出站预算：按作用域策略优先，
// 实时配置提供兜底。在此读取配置，控制台的改动因此对下一次发送生效。
func sendingLimitsFor(ctx context.Context, policies *outboundinfra.PoliciesRepo,
	live settingsdomain.Settings, botID int64, kind string, targetID int64,
) (outbounddomain.Limits, error) {
	if policies != nil {
		policy, exists, err := policies.Get(ctx, botID, kind, targetID)
		if err != nil {
			return outbounddomain.Limits{}, err
		}
		if exists {
			limits := policy.Limits()
			limits.StopAfterFailure = true
			return limits, nil
		}
	}
	return outbounddomain.Limits{
		MinIntervalMS:      outboundinfra.DefaultMessageIntervalMS,
		MaxMessages:        live.Agent.Sending.MaxMessagesPerRun,
		MaxCharsPerMessage: live.Agent.Sending.MaxCharsPerMessage,
		MaxTotalChars:      live.Agent.Sending.MaxTotalCharsPerRun,
	}, nil
}
