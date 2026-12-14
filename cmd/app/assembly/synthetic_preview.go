package assembly

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	agentapp "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	agentcontracts "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	eino "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/eino"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	modelinfra "github.com/HappyLadySauceM/Nagi/internal/models/infrastructure"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

// previewContext retains cancellation and deadlines without inheriting live request authorities or traces.
// previewContext 保留取消和期限，不继承真实请求的权限或追踪上下文。
type previewContext struct{ context.Context }

func (previewContext) Value(any) any { return nil }

type configuredSyntheticPreview struct {
	cfg       *config.Config
	settings  *settingsapp.Provider
	models    *settingsapp.Service
	transport syntheticModelTransport
}

// BuildSyntheticPreview connects the synthetic use cases to configured model defaults.
// BuildSyntheticPreview 将虚构会话用例连接到已配置的默认模型。
func BuildSyntheticPreview(cfg *config.Config, provider *settingsapp.Provider) intentcontracts.SyntheticPreview {
	logger := slog.New(slog.DiscardHandler)
	vault, err := modelinfra.NewVault()
	if err != nil {
		return nil
	}
	catalog, err := settingsapp.NewService(settingsapp.Options{Provider: provider, Cipher: vault, Logger: logger})
	if err != nil {
		return nil
	}
	return &configuredSyntheticPreview{
		cfg: cfg, settings: provider, models: catalog,
		transport: syntheticModelTransport{base: &http.Transport{MaxIdleConns: 4, MaxIdleConnsPerHost: 4, IdleConnTimeout: 90 * time.Second}},
	}
}

func (p *configuredSyntheticPreview) service(ctx context.Context) (intentcontracts.SyntheticPreview, error) {
	live := p.settings.Settings()
	ctx = settingsapp.WithModelCatalog(ctx, live.Models)
	resolve := func(usage string) (models.Resolved, error) {
		if live.Models.Initialized {
			return p.models.ResolveModelByID(ctx, usage, live.Models.Defaults[usage])
		}
		if usage == "intent" {
			return models.Resolved{APIKey: p.cfg.Intent.APIKey, Profile: models.Profile{ID: "file-intent", Version: 1, Protocol: live.Intent.Provider, BaseURL: live.Intent.Endpoint, Model: live.Intent.Model, TimeoutSeconds: live.Intent.TimeoutSeconds}}, nil
		}
		return models.Resolved{APIKey: p.cfg.AI.APIKey, Profile: models.Profile{Protocol: "openai", BaseURL: live.AI.BaseURL, Model: live.AI.Model, TimeoutSeconds: live.AI.GenerationTimeoutSeconds, MaxOutputTokens: live.AI.MaxOutputTokens}}, nil
	}
	model, err := resolve("intent")
	if err != nil || model.Profile.Protocol != "systemone" {
		return nil, intentcontracts.ErrSyntheticUnavailable
	}
	dest, err := settingsapp.IntentModelDestination(model.Profile)
	if err != nil {
		return nil, intentcontracts.ErrSyntheticUnavailable
	}
	client, err := intentinfra.NewSystemOneClient(intentinfra.SystemOneConfig{
		Endpoint: dest.Endpoint, Model: model.Profile.Model, APIKey: model.APIKey, HTTPHeaders: model.Profile.HTTPHeaders,
		Timeout:   time.Duration(model.Profile.TimeoutSeconds) * time.Second,
		Transport: p.transport,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		return nil, intentcontracts.ErrSyntheticUnavailable
	}
	generate := func(call context.Context, input intentcontracts.SyntheticReplyInput) (intentcontracts.SyntheticGenerated, error) {
		started := time.Now()
		resolved, err := resolve("generation")
		if err != nil {
			return intentcontracts.SyntheticGenerated{}, intentcontracts.ErrSyntheticUnavailable
		}
		profile := resolved.Profile
		result := intentcontracts.SyntheticGenerated{Call: intentcontracts.SyntheticModelCall{Model: profile.Model}}
		var requests atomic.Int32
		runtime, err := eino.NewRuntime(call, eino.Config{
			BaseURL: profile.BaseURL, APIKey: resolved.APIKey, HTTPHeaders: profile.HTTPHeaders, Model: profile.Model,
			Thinking: profile.Thinking, ReasoningEffort: profile.ReasoningEffort,
			PlainReplyReasoningEffort: profile.PlainReplyReasoningEffort,
			ProviderDefaultOutput:     profile.MaxOutputTokens == 0, MaxOutputTokens: profile.MaxOutputTokens, ContextWindow: profile.ContextWindow,
			HTTPTimeout:    time.Duration(profile.TimeoutSeconds) * time.Second,
			Timeout:        time.Duration(live.Agent.MaxRunDurationSeconds) * time.Second,
			MaxSteps:       1,
			BeforeDispatch: func() bool { return requests.CompareAndSwap(0, 1) },
		})
		if err != nil {
			return result, intentcontracts.ErrSyntheticUnavailable
		}
		messages := agentapp.SyntheticReplyMessages(call, input)
		generated, err := runtime.Run(call, agentcontracts.Request{Messages: messages, PlainReply: true, CapabilitiesKnown: true, MaxSteps: 1})
		result.Call.Requests, result.Call.LatencyMS = int(requests.Load()), time.Since(started).Milliseconds()
		result.Text = generated.Text
		if generated.UsageKnown {
			result.Call.InputTokens, result.Call.OutputTokens = &generated.InputUsage, &generated.OutputUsage
		}
		return result, err
	}
	return intentapp.NewSyntheticPreview(observedSyntheticModel{client}, generate, intentdomain.CallIdentity{CallName: live.Role.BotName}, engineConfig(live)), nil
}

func (p *configuredSyntheticPreview) Evaluate(ctx context.Context, c intentcontracts.SyntheticCase) (intentcontracts.SyntheticDecision, error) {
	ctx = previewContext{ctx}
	svc, err := p.service(ctx)
	if err != nil {
		return intentcontracts.SyntheticDecision{}, err
	}
	return svc.Evaluate(ctx, c)
}

func (p *configuredSyntheticPreview) ReplyPreview(ctx context.Context, c intentcontracts.SyntheticCase) (intentcontracts.SyntheticReply, error) {
	ctx = previewContext{ctx}
	svc, err := p.service(ctx)
	if err != nil {
		return intentcontracts.SyntheticReply{}, err
	}
	return svc.ReplyPreview(ctx, c)
}

func (p *configuredSyntheticPreview) Regression(ctx context.Context, r intentcontracts.SyntheticRegressionRequest) (intentcontracts.SyntheticRegression, error) {
	ctx = previewContext{ctx}
	svc, err := p.service(ctx)
	if err != nil {
		return intentcontracts.SyntheticRegression{}, err
	}
	return svc.Regression(ctx, r)
}

type observedSyntheticModel struct{ *intentinfra.SystemOneClient }

type syntheticDispatchCounter struct{}

func (m observedSyntheticModel) GroupParticipationObserved(ctx context.Context, req intentcontracts.GroupParticipationRequest) ([]byte, intentdomain.SemanticUsage, int, error) {
	var started atomic.Int32
	raw, usage, err := m.GroupParticipation(context.WithValue(ctx, syntheticDispatchCounter{}, &started), req)
	return raw, usage, int(started.Load()), err
}

type syntheticModelTransport struct{ base http.RoundTripper }

func (t syntheticModelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	attempts, ok := req.Context().Value(syntheticDispatchCounter{}).(*atomic.Int32)
	if !ok || req.Context().Err() != nil || !attempts.CompareAndSwap(0, 1) {
		return nil, intentcontracts.ErrSyntheticUnavailable
	}
	return t.base.RoundTrip(req)
}
