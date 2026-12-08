// Service coordinates persistence, validation and the live snapshot.
// Service 协调持久化、校验与实时快照。
package application

import (
	"context"
	"errors"
	"fmt"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
)

// ErrConflict reports that another writer saved a newer revision first.
// ErrConflict 表示另一个写入者已先保存了更新的修订。
var ErrConflict = errors.New("settings: revision conflict")

// Repository is the persistence port of the settings row.
// Repository 是配置行的持久化端口。
type Repository interface {
	Load(ctx context.Context) (settingsdomain.Revision, bool, error)
	Insert(ctx context.Context, settings settingsdomain.Settings, actor string) (settingsdomain.Revision, error)
	Update(ctx context.Context, settings settingsdomain.Settings, expected int64, actor string) (settingsdomain.Revision, bool, error)
	Version(ctx context.Context) (int64, bool, error)
}

// Credentials reports which secret-bearing sections are configured in the
// config file; the console only shows presence, never the values.
// Credentials 表示哪些含密钥的分区已在配置文件中就绪；
// 控制台只展示是否存在，绝不展示取值。
type Credentials struct {
	AI     bool
	Intent bool
}

// View is the console payload of one settings revision.
// View 是单个配置修订的控制台载荷。
type View struct {
	Settings    settingsdomain.Settings
	Defaults    settingsdomain.Settings
	Version     int64
	UpdatedAt   time.Time
	UpdatedBy   string
	Persisted   bool
	Credentials Credentials
	Providers   []string
}

// Options wires the service dependencies.
// Options 装配服务依赖。
type Options struct {
	ModelTester     models.Tester
	Cipher          models.Cipher
	LegacyAIKey     string
	LegacyIntentKey string
	Repository      Repository
	Provider        *Provider
	Defaults        settingsdomain.Settings
	// Providers lists the registered tool providers for read-only display.
	// Providers 列出已注册的工具提供方，仅用于只读展示。
	Providers        []string
	KnownPermissions map[string]bool
	Credentials      Credentials
	Logger           *slog.Logger
}

// Service exposes reads, writes and the reload loop of the settings row.
// Service 提供配置行的读取、写入与重载循环。
type Service struct {
	modelTester      models.Tester
	modelMu          sync.Mutex
	cipher           models.Cipher
	legacyAIKey      string
	legacyIntentKey  string
	repo             Repository
	provider         *Provider
	defaults         settingsdomain.Settings
	providers        []string
	knownPermissions map[string]bool
	credentials      Credentials
	logger           *slog.Logger
	// onChange is signaled after a snapshot replace. It must not call back into Service.
	// onChange 在快照替换后触发，不得再调用 Service。
	onChange func()
}

// NewService validates dependencies and builds the service.
// NewService 校验依赖并构建服务。
func NewService(opts Options) (*Service, error) {
	if opts.Provider == nil {
		return nil, fmt.Errorf("settings: provider required")
	}
	if opts.Logger == nil {
		return nil, fmt.Errorf("settings: logger required")
	}
	opts.Defaults = opts.Defaults.Clone()
	opts.Defaults.IntentMemoryGrants = nil
	opts.Defaults.Normalize()
	opts.Defaults.Langfuse = nil
	opts.Defaults.Tools.WebSearch.Secret = ""
	opts.Defaults.Tools.WebSearch.DeepSeekCredentialSet = false
	return &Service{
		modelTester: opts.ModelTester, cipher: opts.Cipher, legacyAIKey: opts.LegacyAIKey, legacyIntentKey: opts.LegacyIntentKey,
		repo:             opts.Repository,
		provider:         opts.Provider,
		defaults:         opts.Defaults,
		providers:        append([]string{}, opts.Providers...),
		knownPermissions: opts.KnownPermissions,
		credentials:      opts.Credentials,
		logger:           opts.Logger,
	}, nil
}

// Ensure loads the stored revision or seeds the row with the YAML baseline.
// Ensure 读取已存储的修订；缺失时用 YAML 基线写入初值。
func (s *Service) Ensure(ctx context.Context) error {
	if s.repo == nil {
		s.provider.Store(Snapshot{Settings: s.defaults.Clone(), Persisted: false})
		return nil
	}
	revision, found, err := s.repo.Load(ctx)
	if err != nil {
		return err
	}
	if !found {
		revision, err = s.repo.Insert(ctx, s.defaults.Clone(), "bootstrap")
		if err != nil {
			return err
		}
		s.logger.Info("system settings seeded from config", "version", revision.Version)
	}
	s.provider.Store(snapshotOf(revision))
	return s.EnsureModels(ctx)
}

// CurrentPermissionDefaults reads the committed defaults for audit authorization.
// CurrentPermissionDefaults 为审计授权读取主库已提交的权限默认值。
func (s *Service) CurrentPermissionDefaults(ctx context.Context) (map[string]bool, error) {
	if s.repo == nil {
		return nil, fmt.Errorf("settings: repository unavailable")
	}
	revision, found, err := s.repo.Load(ctx)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("settings: committed revision unavailable")
	}
	return revision.Settings.Tools.PermissionDefaults, nil
}

// View returns the current revision together with the defaults baseline.
// View 返回当前修订以及默认基线。
func (s *Service) View() View {
	current := s.provider.Current()
	credentials := s.credentials
	if current.Settings.Models.Initialized {
		credentials = Credentials{}
		for _, p := range current.Settings.Models.Profiles {
			if p.ID == current.Settings.Models.Defaults["generation"] {
				credentials.AI = p.Secret != ""
			}
			if p.ID == current.Settings.Models.Defaults["intent"] {
				credentials.Intent = p.Secret != ""
			}
		}
	}
	return View{
		Settings:    publicSettings(current.Settings),
		Defaults:    publicSettings(s.defaults),
		Version:     current.Version,
		UpdatedAt:   current.UpdatedAt,
		UpdatedBy:   current.UpdatedBy,
		Persisted:   current.Persisted,
		Credentials: credentials,
		Providers:   append([]string{}, s.providers...),
	}
}

// Update validates and persists a new revision, then swaps the live snapshot so
// the next conversation sees it without a restart.
// Update 校验并持久化新修订，随后替换实时快照，
// 下一次会话无需重启即可使用新配置。
func (s *Service) Update(ctx context.Context, incoming settingsdomain.Settings, expected int64, actor string) (View, error) {
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	current, err := s.settingsAtVersion(ctx, expected)
	if err != nil {
		return View{}, err
	}
	incoming.Extraction = current.Settings.Extraction
	return s.updateLocked(ctx, incoming, current.Settings, expected, actor, WebSearchCredentialEdit{}, LangfuseCredentialEdit{})
}

// WebSearchCredentialEdit changes the write-only DeepSeek API key.
// WebSearchCredentialEdit 修改只写的 DeepSeek API Key。
type WebSearchCredentialEdit struct {
	Credential *string
	Clear      bool
}

// Replace persists a whole-console save while preserving bindings and search
// and tracing settings omitted by older clients, plus separately managed sections.
// Replace 保存控制台的整份设置，保留旧客户端省略的呼叫名、搜索与追踪设置及独立接口管理的分区。
func (s *Service) Replace(ctx context.Context, incoming settingsdomain.Settings, expected int64, actor string, searchEdit WebSearchCredentialEdit, tracingEdit LangfuseCredentialEdit) (View, error) {
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	current, err := s.settingsAtVersion(ctx, expected)
	if err != nil {
		return View{}, err
	}
	incoming.ContinuationAdjudication = current.Settings.ContinuationAdjudication
	if incoming.SemanticV3Groups == nil {
		incoming.SemanticV3Groups = slices.Clone(current.Settings.SemanticV3Groups)
	}
	if incoming.Role.CallNames == nil {
		incoming.Role.CallNames = maps.Clone(current.Settings.Role.CallNames)
	}
	incoming.Extraction = current.Settings.Extraction
	return s.updateLocked(ctx, incoming, current.Settings, expected, actor, searchEdit, tracingEdit)
}

func (s *Service) Patch(ctx context.Context, expected int64, actor string, change func(*settingsdomain.Settings) error) (View, error) {
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	current, err := s.settingsAtVersion(ctx, expected)
	if err != nil {
		return View{}, err
	}
	next := current.Settings.Clone()
	if err := change(&next); err != nil {
		return View{}, err
	}
	return s.updateLocked(ctx, next, current.Settings, expected, actor, WebSearchCredentialEdit{}, LangfuseCredentialEdit{})
}

func (s *Service) updateLocked(ctx context.Context, incoming, current settingsdomain.Settings, expected int64, actor string, searchEdit WebSearchCredentialEdit, tracingEdit LangfuseCredentialEdit) (View, error) {
	incoming.IntentMemoryGrants = current.IntentMemoryGrants
	incoming.Models = current.Models.Clone()
	applyModelConnections(&incoming)
	if incoming.Tools.WebSearch == nil {
		incoming.Tools.WebSearch = current.Tools.WebSearch
	}
	incoming.Normalize()
	if err := s.replaceLangfuse(&incoming, current.Langfuse, tracingEdit); err != nil {
		return View{}, err
	}
	search := *incoming.Tools.WebSearch
	search.DeepSeekCredentialSet = false
	search.Secret = ""
	if current.Tools.WebSearch != nil {
		search.Secret = current.Tools.WebSearch.Secret
	}
	if err := s.editWebSearchCredential(&search, searchEdit); err != nil {
		return View{}, err
	}
	incoming.Tools.WebSearch = &search
	if err := incoming.Validate(s.knownPermissions); err != nil {
		return View{}, err
	}
	if config := incoming.ContinuationAdjudication; config != nil && config.Enabled && (current.ContinuationAdjudication == nil || *config != *current.ContinuationAdjudication) {
		if _, _, ok := ContinuationDestinations(incoming, *config); !ok {
			return View{}, &settingsdomain.ValidationError{Fields: map[string]string{
				"ContinuationAdjudication.Model": "需要匹配当前 SystemOne 模型以及已验证的 OpenAI 生成端点",
			}}
		}
	}
	if s.repo == nil {
		current := s.provider.Current()
		s.provider.Store(Snapshot{
			Settings:  incoming.Clone(),
			Version:   current.Version + 1,
			UpdatedAt: time.Now().UTC(),
			UpdatedBy: actor,
			Persisted: false,
		})
		s.changed()
		return s.View(), nil
	}
	revision, applied, err := s.repo.Update(ctx, incoming.Clone(), expected, actor)
	if err != nil {
		return View{}, err
	}
	if !applied {
		return View{}, ErrConflict
	}
	s.provider.Store(snapshotOf(revision))
	s.changed()
	s.logger.Info("system settings updated",
		"version", revision.Version, "actor", actor,
		"ai_enabled", revision.Settings.AI.Enabled,
		"intent_enabled", revision.Settings.Intent.Enabled,
		"tools_providers", len(s.providers))
	return s.View(), nil
}

func (s *Service) editWebSearchCredential(search *settingsdomain.WebSearch, edit WebSearchCredentialEdit) error {
	if edit.Credential == nil {
		if edit.Clear {
			search.Secret = ""
		}
		return nil
	}
	key := strings.TrimSpace(*edit.Credential)
	if edit.Clear || key == "" || strings.ContainsAny(key, " \t\r\n") {
		return &settingsdomain.ValidationError{Fields: map[string]string{
			"WebSearchCredential": "请提供有效的 DeepSeek API Key，或仅选择清除",
		}}
	}
	if s.cipher == nil {
		return fmt.Errorf("web search credentials unavailable")
	}
	secret, err := s.cipher.Seal(key)
	if err != nil || secret == "" {
		return fmt.Errorf("unable to encrypt web search credential")
	}
	search.Secret = secret
	return nil
}

// WebSearchConfig returns the live provider order even if the DeepSeek key fails to decrypt.
// WebSearchConfig 返回当前的搜索服务顺序，即使 DeepSeek 密钥解密失败也保留顺序。
func (s *Service) WebSearchConfig() (providers []string, searxngBaseURL, deepSeekKey string, err error) {
	search := s.provider.Current().Settings.Tools.WebSearch
	if search == nil {
		search = s.defaults.Tools.WebSearch
	}
	providers = slices.Clone(search.Providers)
	searxngBaseURL = search.SearXNGBaseURL
	if !slices.Contains(providers, "deepseek") {
		return providers, searxngBaseURL, "", nil
	}
	if s.cipher == nil || search.Secret == "" {
		return providers, searxngBaseURL, "", fmt.Errorf("web search credential unavailable")
	}
	key, err := s.cipher.Open(search.Secret)
	if err != nil || key == "" {
		return providers, searxngBaseURL, "", fmt.Errorf("unable to decrypt web search credential")
	}
	return providers, searxngBaseURL, key, nil
}

// Reset restores the YAML baseline as a new revision.
// Reset 把 YAML 基线作为新修订恢复。
func (s *Service) Reset(ctx context.Context, actor string) (View, error) {
	current := s.provider.Current()
	return s.Update(ctx, s.defaults.Clone(), current.Version, actor)
}

// OnChange registers the hook invoked after this process stores a new snapshot.
// The hook must return immediately and must not call back into Service.
// OnChange 注册本进程写入新快照后的钩子。钩子必须立刻返回，且不得再调用 Service。
func (s *Service) OnChange(fn func()) {
	if s == nil {
		return
	}
	s.onChange = fn
}

func (s *Service) changed() {
	if s.onChange != nil {
		s.onChange()
	}
}

// Watch polls the stored revision so another replica's save becomes visible
// here without waiting for a restart.
// Watch 轮询已存储的修订，使其它副本的保存无需重启即可在此生效。
func (s *Service) Watch(ctx context.Context, interval time.Duration) {
	if s.repo == nil || interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.reloadIfChanged(ctx); err != nil {
				s.logger.Warn("system settings reload failed", "error", err)
			}
		}
	}
}

func (s *Service) reloadIfChanged(ctx context.Context) error {
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	version, found, err := s.repo.Version(ctx)
	if err != nil {
		return err
	}
	if !found || version == s.provider.Current().Version {
		return nil
	}
	revision, exists, err := s.repo.Load(ctx)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	s.provider.Store(snapshotOf(revision))
	s.changed()
	s.logger.Info("system settings reloaded from database", "version", revision.Version)
	return nil
}

func snapshotOf(revision settingsdomain.Revision) Snapshot {
	settings := revision.Settings.Clone()
	settings.Normalize()
	return Snapshot{
		Settings:  settings,
		Version:   revision.Version,
		UpdatedAt: revision.UpdatedAt,
		UpdatedBy: revision.UpdatedBy,
		Persisted: true,
	}
}
