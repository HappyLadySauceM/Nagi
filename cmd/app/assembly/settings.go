// Settings wiring: the live snapshot service plus the lazy runtime proxies that
// rebuild model clients when the console changes them.
// 配置装配：实时快照服务，以及控制台改动后按需重建客户端的两层代理。
package assembly

import (
	"context"
	"errors"
	"fmt"
	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	mediainfra "github.com/HappyLadySauceM/Nagi/internal/media/infrastructure"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	modelinfra "github.com/HappyLadySauceM/Nagi/internal/models/infrastructure"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components/tool"

	agentcontracts "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	einoinfra "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/eino"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	pluginsapp "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingscontracts "github.com/HappyLadySauceM/Nagi/internal/settings/contracts"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

// errGenerationDisabled is defensive: the decider already skips replies when
// the model is off, so reaching it means the settings changed mid-run.
// errGenerationDisabled 属于防御性错误：关闭生成模型时决策器已跳过回复，
// 走到这里说明配置在一次运行中被关闭。
var errGenerationDisabled = errors.New("agent: generation model is disabled")

// buildSettings assembles the settings service and its live snapshot. Without
// a database the snapshot still carries the config-file baseline so every
// consumer can read it unconditionally.
// buildSettings 装配配置服务与实时快照。没有数据库时快照仍承载配置文件基线，
// 各消费方因此可以无条件读取。
func buildSettings(cfg *config.Config, logger *slog.Logger, pool *db.Pool,
	tools *pluginsapp.Registry,
) (*settingsapp.Service, *settingsapp.Provider, error) {
	providers := make([]string, 0)
	knownPermissions := make(map[string]bool)
	if tools != nil {
		for _, manifest := range tools.Manifests() {
			providers = append(providers, manifest.ID)
		}
		sort.Strings(providers)
		for _, registered := range tools.Snapshot() {
			for _, permission := range registered.Descriptor.AdditionalPermissions {
				knownPermissions[permission] = true
			}
			if permission := registered.Descriptor.Permission; permission != "" {
				knownPermissions[permission] = true
			}
		}
	}
	knownPermissions["media.voice.transcribe"] = true
	defaults := settingsapp.FromConfig(cfg)
	provider := settingsapp.NewProvider(settingsapp.Snapshot{Settings: defaults.Clone()})

	var repo settingsapp.Repository
	if pool != nil {
		repository, err := settingsinfra.NewRepo(pool)
		if err != nil {
			return nil, nil, err
		}
		repo = repository
	}
	vault, err := modelinfra.NewVault()
	if err != nil {
		return nil, nil, err
	}
	service, err := settingsapp.NewService(settingsapp.Options{
		ModelTester: modelTester{}, Cipher: vault, LegacyAIKey: cfg.AI.APIKey, LegacyIntentKey: cfg.Intent.APIKey,
		Repository:       repo,
		Provider:         provider,
		Defaults:         defaults,
		Providers:        providers,
		KnownPermissions: knownPermissions,
		Credentials: settingsapp.Credentials{
			AI:     cfg.AI.APIKey != "",
			Intent: cfg.Intent.APIKey != "",
		},
		Logger: logger,
	})
	if err != nil {
		return nil, nil, err
	}
	if err := service.Ensure(context.Background()); err != nil {
		return nil, nil, err
	}
	return service, provider, nil
}

// setupTracing resolves one configuration and installs it. A saved dashboard
// setting owns the destination even when disabled or unusable. The tracing
// relay calls the same resolution again after a later save.
// setupTracing 解析并安装一份追踪配置。控制台配置一旦保存即接管追踪，
// 即使已关闭或无法使用也是如此。追踪中继在之后的保存时再次使用同一解析。
func setupTracing(ctx context.Context, legacy config.Observability, settings *settingsapp.Service, logger *slog.Logger) (observability.Config, *observability.Telemetry, error) {
	cfg, enabled, err := resolveTracing(legacy, settings, logger)
	if err != nil || !enabled {
		return cfg, nil, err
	}
	telemetry, err := installTracing(ctx, cfg, legacy, logger)
	return cfg, telemetry, err
}

// resolveTracing chooses the dashboard snapshot when one is saved, otherwise
// the config file. enabled is false when tracing must not export.
// resolveTracing 在已保存控制台配置时使用该快照，否则使用配置文件。
// 不需要导出时 enabled 为 false。
func resolveTracing(legacy config.Observability, settings *settingsapp.Service, logger *slog.Logger) (observability.Config, bool, error) {
	cfg := observability.Config{BaseURL: legacy.BaseURL, PublicKey: legacy.PublicKey, SecretKey: legacy.SecretKey,
		IngestionVersion: legacy.IngestionVersion, ExportRawContent: legacy.ExportRawContent, Environment: legacy.Environment}
	saved, secretKey, err := settings.LangfuseConfig()
	if err != nil {
		logger.Warn("dashboard langfuse credentials unavailable; tracing disabled")
		return observability.Config{}, false, nil
	}
	if saved != nil {
		if !saved.Enabled {
			return observability.Config{}, false, nil
		}
		return observability.Config{BaseURL: saved.BaseURL, PublicKey: saved.PublicKey, SecretKey: secretKey,
			IngestionVersion: legacy.IngestionVersion, Dashboard: true,
			ExportRawContent: saved.ExportRawContent, MetadataOnly: !saved.ExportRawContent}, true, nil
	}
	if !legacy.Enabled {
		return observability.Config{}, false, nil
	}
	return cfg, true, nil
}

func installTracing(ctx context.Context, cfg observability.Config, legacy config.Observability, logger *slog.Logger) (*observability.Telemetry, error) {
	telemetry, err := observability.Setup(ctx, cfg, logger)
	if err != nil && cfg.Dashboard {
		logger.Warn("dashboard langfuse setup failed; tracing disabled")
		return nil, nil
	}
	if cfg.ExportRawContent && err == nil {
		logger.Warn("observability exports raw message content; restrict trace project access accordingly")
	}
	if !cfg.Dashboard && err == nil {
		switch {
		case legacy.RawIdentifiers:
			logger.Warn("observability exports raw QQ identifiers; restrict Langfuse access accordingly")
		default:
			if err := observability.ValidateSecret(legacy.UserIDSecret); err != nil {
				logger.Warn("observability identity disabled; traces carry no user dimension", "reason", err.Error(),
					"hint", "set observability.user-id-secret to `openssl rand -hex 32` or use NAGI_OBSERVABILITY_USER_ID_SECRET")
			}
		}
	}
	return telemetry, err
}

// modelRuntime rebuilds the Eino runtime when the model-related settings
// change, so switching the model or its endpoint needs no restart. Building is
// lazy: a process that never generates never constructs a client.
// modelRuntime 在模型相关配置变化时重建 Eino 运行时，
// 切换模型或端点因此无需重启。构建是惰性的：从不生成的进程不会创建客户端。
type modelRuntime struct {
	mu                sync.Mutex
	settings          *settingsapp.Provider
	consentGeneration func(context.Context, models.Profile, memorycontracts.GenerationDispatch) error
	models            models.Resolver
	tools             func(context.Context, agentcontracts.Request) []tool.BaseTool
	handlers          []callbacks.Handler
	sensitiveHandlers []callbacks.Handler
	logger            *slog.Logger
	runtimes          map[string]agentcontracts.Runtime
}

// newModelRuntime builds the proxy around one lazily created runtime.
// newModelRuntime 构建按需创建运行时的代理。
func newModelRuntime(settings *settingsapp.Provider, resolver models.Resolver,
	tools func(context.Context, agentcontracts.Request) []tool.BaseTool,
	handlers []callbacks.Handler, logger *slog.Logger,
) *modelRuntime {
	return &modelRuntime{settings: settings, models: resolver, tools: tools, handlers: handlers, logger: logger, runtimes: map[string]agentcontracts.Runtime{}}
}

// Run resolves the current model configuration, rebuilding once per change.
// Run 解析当前模型配置，每次变化只重建一次。
func (r *modelRuntime) Run(ctx context.Context, req agentcontracts.Request) (agentcontracts.Result, error) {
	if snapshots, ok := r.models.(models.Snapshotter); ok {
		ctx = snapshots.ModelSnapshot(ctx)
	}
	live := executionSettings(ctx, r.settings)
	resolved, err := r.models.ResolveModel(ctx, "generation", req.BotID, req.Kind, req.TargetID)
	if err != nil {
		return agentcontracts.Result{}, err
	}
	p := resolved.Profile
	ctx = memorycontracts.WithConsentDestination(ctx, func(call context.Context, dispatch memorycontracts.GenerationDispatch) error {
		if r.consentGeneration == nil {
			return memorycontracts.ErrReadChanged
		}
		return r.consentGeneration(call, p, dispatch)
	})
	live.AI.BaseURL = p.BaseURL
	live.AI.Model = p.Model
	live.AI.MaxOutputTokens = p.MaxOutputTokens
	live.AI.GenerationTimeoutSeconds = p.TimeoutSeconds
	req.MaxOutputTokens = p.MaxOutputTokens
	req.CapabilitiesKnown = true
	req.ModelImages = p.Images
	req.ModelTools = p.Tools
	r.mu.Lock()
	fingerprint := fmt.Sprintf("%s:%d:%s", p.ID, p.Version, modelFingerprint(live))
	runtime := r.runtimes[fingerprint]
	if runtime == nil {
		runtime, err = einoinfra.NewRuntime(ctx, einoinfra.Config{HTTPHeaders: p.HTTPHeaders, ProviderDefaultOutput: p.MaxOutputTokens == 0, BaseURL: p.BaseURL, APIKey: resolved.APIKey, Model: p.Model, Thinking: p.Thinking, ReasoningEffort: p.ReasoningEffort, PlainReplyReasoningEffort: p.PlainReplyReasoningEffort, ContextWindow: p.ContextWindow, MaxOutputTokens: p.MaxOutputTokens, Timeout: time.Duration(live.Agent.MaxRunDurationSeconds) * time.Second, HTTPTimeout: time.Duration(p.TimeoutSeconds) * time.Second, MaxSteps: live.Agent.MaxSteps, Tools: r.tools, Handlers: r.handlers, SensitiveHandlers: r.sensitiveHandlers})
		if err != nil {
			r.mu.Unlock()
			return agentcontracts.Result{}, err
		}
		for key := range r.runtimes {
			if strings.HasPrefix(key, p.ID+":") {
				delete(r.runtimes, key)
			}
		}
		if len(r.runtimes) >= 32 {
			clear(r.runtimes)
		}
		r.runtimes[fingerprint] = runtime
	}
	r.mu.Unlock()
	return runtime.Run(ctx, req)
}

// modelFingerprint covers every value baked into the Eino runtime.
// modelFingerprint 覆盖所有被固化进 Eino 运行时的取值。
func modelFingerprint(settings settingsdomain.Settings) string {
	return fmt.Sprintf("%s|%s|%d|%d|%d|%d",
		settings.AI.BaseURL, settings.AI.Model, settings.AI.MaxOutputTokens,
		settings.AI.GenerationTimeoutSeconds, settings.Agent.MaxRunDurationSeconds,
		settings.Agent.MaxSteps)
}

// semanticRouter chooses the systemone or openai client from the live settings and
// rebuilds it when the endpoint, model or timeout changes.
// semanticRouter 依据实时配置选择 systemone 或 openai 客户端，
// 端点、模型或超时变化时重建。
type semanticRouter struct {
	imageSource               func(context.Context, intentdomain.Input, func([]obdomain.Segment) error) error
	imageBackground           intentapp.IntentBackground
	participationReplaySource func(context.Context, intentdomain.Input, func([]obdomain.Segment) error) error
	pendingReplyInputOrigin   func(context.Context, intentdomain.Task) (intentcontracts.ReplyInputCandidate, error)
	relationSource            func(context.Context, intentinfra.RelationShadowSource, time.Duration, int) (intentdomain.Input, []intentcontracts.InteractionSnapshot, error)
	currentImageReader        media.MessageReader
	transport                 intentinfra.RequestTransport
	mu                        sync.Mutex
	settings                  *settingsapp.Provider
	models                    models.Resolver
	logger                    *slog.Logger
	current                   intentapp.SemanticDecider
	fingerprint               string
	background                intentapp.IntentBackground
}

func newSemanticRouter(settings *settingsapp.Provider, resolver models.Resolver, logger *slog.Logger) *semanticRouter {
	return &semanticRouter{settings: settings, models: resolver, logger: logger, transport: intentinfra.NewRequestTransport()}
}

func (r *semanticRouter) ReplayDestination(ctx context.Context) string {
	_, dest, err := r.resolveCurrent(ctx)
	if err != nil {
		return ""
	}
	return dest.Fingerprint
}

func (r *semanticRouter) CheckFrozenBackground(ctx context.Context, in intentdomain.Input) string {
	_, destination, err := r.resolve(ctx)
	if err != nil {
		return "background_destination_unavailable"
	}
	if reason := r.background.CheckRoute(ctx, destination); reason != "" {
		return reason
	}
	_, _, reason := r.background.Restore(ctx, in, destination, in.FrozenBackground)
	return reason
}

func (r *semanticRouter) Decide(ctx context.Context, in intentdomain.Input) (intentdomain.Classification, error) {
	if !in.Policy.AllowHistoryRead {
		in.Recent = nil
		if in.SemanticV3 && in.GroupContext != nil {
			in.GroupContext = &intentdomain.GroupContext{Current: in.GroupContext.Current}
		} else {
			in.GroupContext = nil
		}
	}
	decider, dest, err := r.resolve(ctx)
	if err != nil {
		if in.FixedBackground {
			return intentdomain.Classification{BackgroundFailure: "background_destination_unavailable"}, nil
		}
		return intentdomain.Classification{}, err
	}
	if in.GroupParticipation {
		return r.decideGroupParticipation(ctx, decider, in, dest)
	}
	projection, evidence, reason := r.background.Prepare(ctx, in, dest)
	if reason != "" {
		return intentdomain.Classification{BackgroundFailure: reason}, nil
	}
	in.Background = projection
	if in.FixedBackground {
		if reason := r.checkReplayImage(ctx, in, true); reason != "" {
			return intentdomain.Classification{BackgroundFailure: reason}, nil
		}
	} else {
		in.IntentImage, err = r.describeIntentImages(ctx, in)
		if err != nil {
			return intentdomain.Classification{IntentImage: in.IntentImage}, err
		}
	}
	ctx = r.withIntentImageDisclosure(ctx, in)
	if !in.FixedBackground && evidence == nil && in.GroupContext == nil {
		answer, err := decider.Decide(ctx, in)
		answer.IntentImage = in.IntentImage
		if answer.ExternalRequests > 0 {
			answer.BackgroundEvidence = evidence
		}
		return answer, err
	}
	answer, err := r.dispatch(ctx, decider, in, dest, evidence)
	answer.IntentImage = in.IntentImage
	return answer, err
}

func (r *semanticRouter) resolveCurrent(ctx context.Context) (intentapp.SemanticDecider, settingscontracts.IntentDestination, error) {
	loader, ok := r.models.(interface {
		ResolveCurrentIntent(context.Context) (models.Resolved, error)
	})
	if !ok {
		return r.resolve(ctx)
	}
	resolved, err := loader.ResolveCurrentIntent(ctx)
	if err != nil {
		return nil, settingscontracts.IntentDestination{}, err
	}
	return r.clientFor(ctx, resolved)
}

func (r *semanticRouter) resolve(ctx context.Context) (intentapp.SemanticDecider, settingscontracts.IntentDestination, error) {
	resolved, err := r.models.ResolveModel(ctx, "intent", 0, "", 0)
	if err != nil {
		return nil, settingscontracts.IntentDestination{}, err
	}
	return r.clientFor(ctx, resolved)
}

func (r *semanticRouter) clientFor(ctx context.Context, resolved models.Resolved) (intentapp.SemanticDecider, settingscontracts.IntentDestination, error) {
	p := resolved.Profile
	dest, err := settingsapp.IntentModelDestination(p)
	if err != nil {
		return nil, dest, err
	}
	botName := executionSettings(ctx, r.settings).Role.BotName
	fingerprint := fmt.Sprintf("%s:%d:%s:%s:%s:%s", p.ID, p.Version, p.Protocol, p.Model, dest.Endpoint, botName)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current != nil && r.fingerprint == fingerprint {
		return r.current, dest, nil
	}
	timeout := time.Duration(p.TimeoutSeconds) * time.Second
	cfg := intentinfra.SystemOneConfig{Transport: r.transport, HTTPHeaders: p.HTTPHeaders, MaxOutputTokens: p.MaxOutputTokens, Thinking: p.Thinking, ReasoningEffort: p.ReasoningEffort, ContextWindow: p.ContextWindow, Endpoint: dest.Endpoint, APIKey: resolved.APIKey, Model: p.Model, BotName: botName, Timeout: timeout}
	var decider intentapp.SemanticDecider
	if p.Protocol == "openai" {
		decider = &intentinfra.LocalClient{Config: cfg, Client: &http.Client{Timeout: timeout, Transport: r.transport}}
	} else {
		decider, err = intentinfra.NewSystemOneClient(cfg, r.logger)
		if err != nil {
			return nil, dest, err
		}
	}
	r.current = decider
	r.fingerprint = fingerprint
	return decider, dest, nil
}

// mediaAccounts binds media lookups to the account that received the message.
// mediaAccounts 将媒体查询绑定到接收消息的账号。
type mediaAccounts struct{ accounts *svc.Accounts }

func (a mediaAccounts) MediaReader(botID int64) (mediainfra.Reader, bool) {
	r, ok := a.accounts.InfoReader(botID)
	if !ok {
		return nil, false
	}
	return r, true
}
