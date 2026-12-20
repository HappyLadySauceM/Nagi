package assembly

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/schema"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/HappyLadySauceM/Nagi/internal/observability"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
)

// liveCallback forwards a run to the handler that was current when the run
// started, so a later settings save does not split one trace across two pipelines.
// liveCallback 把一次运行转发给该运行开始时的回调，
// 因此之后的配置保存不会把同一条 trace 拆到两条管线上。
type liveCallback struct {
	current atomic.Pointer[callbackSlot]
}

type callbackSlot struct {
	handler callbacks.Handler
}

type pinnedCallbackKey struct{}

func (h *liveCallback) store(handler callbacks.Handler) {
	if handler == nil {
		h.current.Store(nil)
		return
	}
	h.current.Store(&callbackSlot{handler: handler})
}

func (h *liveCallback) load() callbacks.Handler {
	slot := h.current.Load()
	if slot == nil {
		return nil
	}
	return slot.handler
}

func (h *liveCallback) pin(ctx context.Context) (context.Context, callbacks.Handler) {
	if pinned, ok := ctx.Value(pinnedCallbackKey{}).(callbacks.Handler); ok && pinned != nil {
		return ctx, pinned
	}
	handler := h.load()
	if handler == nil {
		return ctx, nil
	}
	return context.WithValue(ctx, pinnedCallbackKey{}, handler), handler
}

func (h *liveCallback) Needed(ctx context.Context, info *callbacks.RunInfo, timing callbacks.CallbackTiming) bool {
	handler := h.load()
	if handler == nil {
		return false
	}
	if checker, ok := handler.(callbacks.TimingChecker); ok {
		return checker.Needed(ctx, info, timing)
	}
	return true
}

func (h *liveCallback) OnStart(ctx context.Context, info *callbacks.RunInfo, input callbacks.CallbackInput) context.Context {
	ctx, handler := h.pin(ctx)
	if handler == nil {
		return ctx
	}
	return handler.OnStart(ctx, info, input)
}

func (h *liveCallback) OnEnd(ctx context.Context, info *callbacks.RunInfo, output callbacks.CallbackOutput) context.Context {
	ctx, handler := h.pin(ctx)
	if handler == nil {
		return ctx
	}
	return handler.OnEnd(ctx, info, output)
}

func (h *liveCallback) OnError(ctx context.Context, info *callbacks.RunInfo, err error) context.Context {
	ctx, handler := h.pin(ctx)
	if handler == nil {
		return ctx
	}
	return handler.OnError(ctx, info, err)
}

func (h *liveCallback) OnStartWithStreamInput(ctx context.Context, info *callbacks.RunInfo, input *schema.StreamReader[callbacks.CallbackInput]) context.Context {
	ctx, handler := h.pin(ctx)
	if handler == nil {
		return ctx
	}
	return handler.OnStartWithStreamInput(ctx, info, input)
}

func (h *liveCallback) OnEndWithStreamOutput(ctx context.Context, info *callbacks.RunInfo, output *schema.StreamReader[callbacks.CallbackOutput]) context.Context {
	ctx, handler := h.pin(ctx)
	if handler == nil {
		return ctx
	}
	return handler.OnEndWithStreamOutput(ctx, info, output)
}

// tracingRelay reinstalls the Langfuse pipeline when the saved snapshot changes.
// Runs that have already started keep the handler they pinned.
// tracingRelay 在已保存的快照变化时重新安装 Langfuse 管线。
// 已经开始的运行继续使用它钉住的回调。
type tracingRelay struct {
	mu sync.Mutex

	settings      *settingsapp.Service
	logger        *slog.Logger
	fingerprint   string
	dashboard     bool
	telemetry     *observability.Telemetry
	normal        callbacks.Handler
	sensitive     callbacks.Handler
	normalLive    *liveCallback
	sensitiveLive *liveCallback
}

func newTracingRelay(settings *settingsapp.Service, logger *slog.Logger) *tracingRelay {
	return &tracingRelay{
		settings: settings, logger: logger,
		normalLive: &liveCallback{}, sensitiveLive: &liveCallback{},
	}
}

func (r *tracingRelay) callbacks() (callbacks.Handler, callbacks.Handler) {
	return r.normalLive, r.sensitiveLive
}

func (r *tracingRelay) Sync(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cfg, enabled := resolveTracing(r.settings, r.logger)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	fingerprint := tracingFingerprint(cfg, enabled)
	if fingerprint == r.fingerprint {
		return nil
	}
	var telemetry *observability.Telemetry
	if enabled {
		var err error
		telemetry, err = observability.Setup(ctx, cfg, r.logger)
		if err != nil {
			r.logger.Warn("dashboard langfuse setup failed; tracing disabled")
		} else if cfg.ExportRawContent {
			r.logger.Warn("langfuse exports message content and raw QQ identifiers; restrict project access")
		}
		if telemetry == nil || telemetry.Provider == nil {
			enabled = false
			telemetry = nil
		}
	}
	var normal, sensitive callbacks.Handler
	if enabled && telemetry != nil && telemetry.Provider != nil {
		normal = buildLangfuseCallback(cfg, r.logger, telemetry.Provider)
		if cfg.ExportRawContent {
			redacted := cfg
			redacted.ExportRawContent = false
			sensitive = buildLangfuseCallback(redacted, r.logger, telemetry.Provider)
		} else {
			sensitive = normal
		}
	}
	previousTelemetry, previousNormal, previousSensitive := r.telemetry, r.normal, r.sensitive
	previousProvider := previousTelemetry != nil && previousTelemetry.Provider != nil
	r.telemetry = telemetry
	r.normal = normal
	r.sensitive = sensitive
	r.dashboard = enabled && cfg.Dashboard
	r.fingerprint = fingerprint
	r.normalLive.store(normal)
	r.sensitiveLive.store(sensitive)
	if !enabled {
		observability.SetContentExport(false)
		if previousProvider {
			otel.SetTracerProvider(noop.NewTracerProvider())
		}
	}
	stopTracing(previousNormal, previousSensitive, previousTelemetry)
	return nil
}

func (r *tracingRelay) shutdownCallbacks(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := stopHandlers(ctx, r.normal, r.sensitive)
	r.normal, r.sensitive = nil, nil
	r.normalLive.store(nil)
	r.sensitiveLive.store(nil)
	return err
}

func (r *tracingRelay) shutdownTelemetry(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	telemetry := r.telemetry
	r.telemetry = nil
	if telemetry == nil || telemetry.Shutdown == nil {
		return nil
	}
	return telemetry.Shutdown(ctx)
}

func (r *tracingRelay) markStartup(ctx context.Context) {
	r.mu.Lock()
	telemetry := r.telemetry
	dashboard := r.dashboard
	r.mu.Unlock()
	if !dashboard || telemetry == nil || telemetry.Provider == nil {
		return
	}
	_, span := telemetry.Provider.Tracer("nagi").Start(ctx, "nagi.startup",
		trace.WithNewRoot(), trace.WithAttributes(attribute.String("langfuse.observation.type", "span")))
	span.End()
}

func tracingFingerprint(cfg observability.Config, enabled bool) string {
	if !enabled {
		return "off"
	}
	return strings.Join([]string{
		cfg.BaseURL, cfg.PublicKey, cfg.SecretKey, cfg.Environment,
		strconv.FormatBool(cfg.ExportRawContent), strconv.FormatBool(cfg.MetadataOnly), strconv.FormatBool(cfg.Dashboard),
	}, "\n")
}

func stopTracing(normal, sensitive callbacks.Handler, telemetry *observability.Telemetry) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The replacement is already installed. A flush error only affects the previous pipeline.
	// 新管线已经装上。刷新错误只影响被替换的那一条。
	_ = stopHandlers(ctx, normal, sensitive)
	if telemetry != nil && telemetry.Shutdown != nil {
		_ = telemetry.Shutdown(ctx)
	}
}

type tracingStopper interface {
	Shutdown(context.Context) error
}

func stopHandlers(ctx context.Context, normal, sensitive callbacks.Handler) error {
	var errs []error
	if stopper, ok := sensitive.(tracingStopper); ok && sensitive != nil && sensitive != normal {
		errs = append(errs, stopper.Shutdown(ctx))
	}
	if stopper, ok := normal.(tracingStopper); ok && normal != nil {
		errs = append(errs, stopper.Shutdown(ctx))
	}
	return errors.Join(errs...)
}
