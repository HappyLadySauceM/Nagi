package assembly

import (
	"context"
	"errors"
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
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	modelinfra "github.com/HappyLadySauceM/Nagi/internal/models/infrastructure"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
	"github.com/HappyLadySauceM/Nagi/pkg/modelhttp"
)

// previewContext retains cancellation and deadlines without inheriting live request authorities or traces.
// previewContext 保留取消和期限，不继承真实请求的权限或追踪上下文。
type previewContext struct{ context.Context }

func (previewContext) Value(any) any { return nil }

type configuredSyntheticPreview struct {
	cfg       *config.Config
	settings  *settingsapp.Provider
	models    *settingsapp.Service
	transport intentinfra.RequestTransport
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
	return &configuredSyntheticPreview{cfg: cfg, settings: provider, models: catalog, transport: intentinfra.NewRequestTransport()}
}

func (p *configuredSyntheticPreview) service(ctx context.Context) (intentcontracts.SyntheticPreview, error) {
	check := intentcontracts.SyntheticDispatchCheck(ctx)
	guard := func(ctx context.Context, send func() error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if check != nil {
			if err := check(ctx); err != nil {
				return err
			}
		}
		return send()
	}
	live := p.settings.Settings()
	ctx = settingsapp.WithModelCatalog(previewContext{ctx}, live.Models)
	resolve := func(usage string) (models.Resolved, error) {
		if live.Models.Initialized {
			return p.models.ResolveModelByID(ctx, usage, live.Models.Defaults[usage])
		}
		if usage == "intent" {
			return models.Resolved{APIKey: p.cfg.Intent.APIKey, Profile: models.Profile{Usage: "intent", ID: "file-intent", Version: 1, Protocol: live.Intent.Provider, BaseURL: live.Intent.Endpoint, Model: live.Intent.Model, TimeoutSeconds: live.Intent.TimeoutSeconds}}, nil
		}
		return models.Resolved{APIKey: p.cfg.AI.APIKey, Profile: models.Profile{Protocol: "openai", BaseURL: live.AI.BaseURL, Model: live.AI.Model, TimeoutSeconds: live.AI.GenerationTimeoutSeconds, MaxOutputTokens: live.AI.MaxOutputTokens}}, nil
	}
	model, err := resolve("intent")
	if err != nil || !reviewParticipationProtocol(model.Profile.Protocol) {
		return nil, intentcontracts.ErrSyntheticUnavailable
	}
	semantic, err := newPreviewSemantic(model, guard, p.transport)
	if err != nil {
		return nil, intentcontracts.ErrSyntheticUnavailable
	}
	generate := func(call context.Context, input intentcontracts.SyntheticReplyInput) (intentcontracts.SyntheticGenerated, error) {
		resolved, err := resolve("generation")
		if err != nil {
			return intentcontracts.SyntheticGenerated{}, intentcontracts.ErrSyntheticUnavailable
		}
		usePlainEffort := len(input.Materials.Subjects) == 0 && (input.Participant == nil || len(input.Participant.Memories) == 0) &&
			agentapp.UsePlainReplyEffort(input.Task)
		return generatePreview(call, resolved, time.Duration(live.Agent.MaxRunDurationSeconds)*time.Second,
			agentapp.SyntheticReplyMessages(previewContext{call}, input), input.ImageDescription == "" && usePlainEffort, guard)
	}
	return intentapp.NewSyntheticPreview(semantic, generate, intentdomain.CallIdentity{CallName: live.Role.BotName}, engineConfig(live)), nil
}

func (p *configuredSyntheticPreview) Evaluate(ctx context.Context, c intentcontracts.SyntheticCase) (intentcontracts.SyntheticDecision, error) {
	svc, err := p.service(ctx)
	if err != nil {
		return intentcontracts.SyntheticDecision{}, err
	}
	return svc.Evaluate(ctx, c)
}

func (p *configuredSyntheticPreview) ReplyPreview(ctx context.Context, c intentcontracts.SyntheticCase) (intentcontracts.SyntheticReply, error) {
	svc, err := p.service(ctx)
	if err != nil {
		return intentcontracts.SyntheticReply{}, err
	}
	return svc.ReplyPreview(ctx, c)
}

func (p *configuredSyntheticPreview) Regression(ctx context.Context, r intentcontracts.SyntheticRegressionRequest) (intentcontracts.SyntheticRegression, error) {
	svc, err := p.service(ctx)
	if err != nil {
		return intentcontracts.SyntheticRegression{}, err
	}
	return svc.Regression(ctx, r)
}

type previewSemantic struct {
	client   groupParticipationModel
	endpoint string
	guard    intentcontracts.InboundDispatchGuard
}

func newPreviewSemantic(resolved models.Resolved, guard intentcontracts.InboundDispatchGuard, base intentinfra.RequestTransport) (*previewSemantic, error) {
	profile := resolved.Profile
	dest, err := settingsapp.IntentModelDestination(profile)
	if err != nil {
		return nil, err
	}
	transport := previewSemanticTransport{base: base}
	timeout := time.Duration(profile.TimeoutSeconds) * time.Second
	var client groupParticipationModel
	switch profile.Protocol {
	case modelhttp.OpenAIDecisionsProtocol:
		client, err = intentinfra.NewOpenAIDecisionsClient(dest.Endpoint, profile.Model, resolved.APIKey, timeout, transport, profile.HTTPHeaders)
	case "systemone":
		client, err = intentinfra.NewSystemOneClient(intentinfra.SystemOneConfig{
			Endpoint: dest.Endpoint, Model: profile.Model, APIKey: resolved.APIKey, HTTPHeaders: profile.HTTPHeaders,
			Timeout: timeout, Transport: transport,
		}, slog.New(slog.DiscardHandler))
	default:
		return nil, intentcontracts.ErrSyntheticUnavailable
	}
	if err != nil {
		return nil, err
	}
	return &previewSemantic{client: client, endpoint: dest.Endpoint, guard: guard}, nil
}

func (m *previewSemantic) ParticipationModelIdentity() (string, string) {
	return m.client.ParticipationModelIdentity()
}

func (m *previewSemantic) GroupParticipation(ctx context.Context, req intentcontracts.GroupParticipationRequest) ([]byte, intentdomain.SemanticUsage, error) {
	raw, usage, _, err := m.GroupParticipationObserved(ctx, req)
	return raw, usage, err
}

func (m *previewSemantic) GroupParticipationObserved(ctx context.Context, req intentcontracts.GroupParticipationRequest) ([]byte, intentdomain.SemanticUsage, int, error) {
	g := &previewSemanticGuard{endpoint: m.endpoint, check: m.guard}
	guarded := intentinfra.WithRequestGuard(context.WithValue(previewContext{ctx}, previewSemanticKey{}, g), g)
	raw, usage, err := m.client.GroupParticipation(guarded, req)
	if denied := g.denied.Load(); denied != nil {
		err = *denied
	}
	return raw, usage, int(g.requests.Load()), err
}

type previewSemanticKey struct{}

type previewSemanticTransport struct{ base http.RoundTripper }

func (t previewSemanticTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	guard, _ := req.Context().Value(previewSemanticKey{}).(*previewSemanticGuard)
	if guard == nil || req.Method != http.MethodPost || req.URL.String() != guard.endpoint || !guard.entered.CompareAndSwap(false, true) {
		return nil, access.ErrDenied
	}
	started := time.Now()
	response, err := t.base.RoundTrip(req)
	if err != nil || response == nil || response.StatusCode != http.StatusOK {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		// Report only transport metadata, never the URL, error body or message.
		// 仅记录传输元数据，不记录网址、上游错误正文或消息内容。
		slog.WarnContext(req.Context(), "intent preview request failed", "status", status, "bytes", req.ContentLength, "elapsed_ms", time.Since(started).Milliseconds())
	}
	return response, err
}

type previewSemanticGuard struct {
	endpoint string
	check    intentcontracts.InboundDispatchGuard
	entered  atomic.Bool
	requests atomic.Int32
	denied   atomic.Pointer[error]
}

func (g *previewSemanticGuard) Write(ctx context.Context, endpoint string, write func() error) (string, error) {
	if endpoint != g.endpoint {
		return "", access.ErrDenied
	}
	err := g.check(ctx, func() error {
		if !g.requests.CompareAndSwap(0, 1) {
			return access.ErrDenied
		}
		return write()
	})
	if errors.Is(err, access.ErrDenied) || errors.Is(err, access.ErrUnavailable) {
		g.denied.Store(&err)
	}
	return "", err
}

func (g *previewSemanticGuard) Complete(bool, bool, bool, string) {}

func generatePreview(ctx context.Context, resolved models.Resolved, timeout time.Duration, messages []agentcontracts.Message, usePlainEffort bool, guard intentcontracts.InboundDispatchGuard) (intentcontracts.SyntheticGenerated, error) {
	ctx = previewContext{ctx}
	started := time.Now()
	profile := resolved.Profile
	result := intentcontracts.SyntheticGenerated{Call: intentcontracts.SyntheticModelCall{Model: profile.Model, Protocol: profile.Protocol}}
	var dispatched, wrote atomic.Bool
	var denied atomic.Pointer[error]
	wire := intentcontracts.WithReplyInputDisclosure(ctx, func(ctx context.Context, send func() error) error {
		err := guard(ctx, func() error {
			wrote.Store(true)
			return send()
		})
		if errors.Is(err, access.ErrDenied) || errors.Is(err, access.ErrUnavailable) {
			denied.Store(&err)
		}
		return err
	})
	runtime, err := eino.NewRuntime(wire, eino.Config{
		BaseURL: profile.BaseURL, APIKey: resolved.APIKey, HTTPHeaders: profile.HTTPHeaders, Model: profile.Model,
		Thinking: profile.Thinking, ReasoningEffort: profile.ReasoningEffort, DisabledReasoningEffort: profile.DisabledReasoningEffort, OmitDisabledReasoningEffort: profile.OmitDisabledReasoningEffort, PlainReplyReasoningEffort: profile.PlainReplyReasoningEffort,
		ProviderDefaultOutput: profile.MaxOutputTokens == 0, MaxOutputTokens: profile.MaxOutputTokens, ContextWindow: profile.ContextWindow,
		HTTPTimeout: time.Duration(profile.TimeoutSeconds) * time.Second, Timeout: timeout,
		MaxSteps: 1, BeforeDispatch: func() bool { return dispatched.CompareAndSwap(false, true) },
	})
	if err != nil {
		return result, intentcontracts.ErrSyntheticUnavailable
	}
	generated, err := runtime.Run(wire, agentcontracts.Request{Messages: messages, PlainReply: true, UsePlainReplyEffort: usePlainEffort, CapabilitiesKnown: true, MaxSteps: 1})
	if wrote.Load() {
		result.Call.Requests = 1
	}
	result.Call.LatencyMS = time.Since(started).Milliseconds()
	if generated.UsageKnown {
		result.Call.InputTokens, result.Call.OutputTokens = &generated.InputUsage, &generated.OutputUsage
	}
	if cause := denied.Load(); cause != nil {
		return result, *cause
	}
	result.Text = generated.Text
	return result, err
}
