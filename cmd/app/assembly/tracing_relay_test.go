package assembly

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/schema"

	"github.com/HappyLadySauceM/Nagi/internal/observability"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
)

type recordingCallback struct {
	name   string
	events *[]string
}

func (c recordingCallback) OnStart(ctx context.Context, _ *callbacks.RunInfo, _ callbacks.CallbackInput) context.Context {
	*c.events = append(*c.events, c.name+":start")
	return ctx
}

func (c recordingCallback) OnEnd(ctx context.Context, _ *callbacks.RunInfo, _ callbacks.CallbackOutput) context.Context {
	*c.events = append(*c.events, c.name+":end")
	return ctx
}

func (c recordingCallback) OnError(ctx context.Context, _ *callbacks.RunInfo, _ error) context.Context {
	return ctx
}

func (c recordingCallback) OnStartWithStreamInput(ctx context.Context, _ *callbacks.RunInfo, _ *schema.StreamReader[callbacks.CallbackInput]) context.Context {
	return ctx
}

func (c recordingCallback) OnEndWithStreamOutput(ctx context.Context, _ *callbacks.RunInfo, _ *schema.StreamReader[callbacks.CallbackOutput]) context.Context {
	return ctx
}

func TestLiveCallbackPinsTheHandlerThatStartedTheRun(t *testing.T) {
	var events []string
	live := &liveCallback{}
	live.store(recordingCallback{name: "first", events: &events})
	ctx := live.OnStart(context.Background(), nil, nil)
	live.store(recordingCallback{name: "second", events: &events})
	live.OnEnd(ctx, nil, nil)
	if len(events) != 2 || events[0] != "first:start" || events[1] != "first:end" {
		t.Fatalf("events = %#v", events)
	}
}

type tracingTestCipher struct{}

func (tracingTestCipher) Open(string) (string, error) { return "sk-test", nil }
func (tracingTestCipher) Seal(string) (string, error) { return "sealed", nil }

func TestTracingRelayDropsThePipelineWhenDashboardTracingIsDisabled(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	provider := settingsapp.NewProvider(settingsapp.Snapshot{})
	service, err := settingsapp.NewService(settingsapp.Options{Provider: provider, Logger: logger, Cipher: tracingTestCipher{}})
	if err != nil {
		t.Fatal(err)
	}
	saved := &settingsdomain.Langfuse{Enabled: true, BaseURL: "http://127.0.0.1:9", PublicKey: "pk-test", Secret: "sealed", Environment: "dev-test", ExportRawContent: true}
	provider.Store(settingsapp.Snapshot{Settings: settingsdomain.Settings{Langfuse: saved}, Version: 1})
	relay := newTracingRelay(service, logger)
	identities := observability.ContentIdentities()
	cfg, enabled := resolveTracing(service, logger)
	if !enabled || cfg.Environment != "dev-test" {
		t.Fatalf("missing console tracing options")
	}
	if err := relay.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = relay.shutdownCallbacks(context.Background())
		_ = relay.shutdownTelemetry(context.Background())
	})
	if relay.normalLive.load() == nil || identities.For(1, 2, 3).UserID != "2" {
		t.Fatal("expected a callback and raw sender ID")
	}
	metadata := *saved
	metadata.ExportRawContent = false
	provider.Store(settingsapp.Snapshot{Settings: settingsdomain.Settings{Langfuse: &metadata}, Version: 2})
	if err := relay.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if relay.normalLive.load() == nil || identities.For(1, 2, 3) != (observability.Identity{}) || observability.ContentEnabled() {
		t.Fatal("metadata-only mode leaked content or identifiers")
	}
	provider.Store(settingsapp.Snapshot{Settings: settingsdomain.Settings{Langfuse: &settingsdomain.Langfuse{}}, Version: 3})
	if err := relay.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if relay.normalLive.load() != nil {
		t.Fatal("a saved disabled dashboard config should remove the callback")
	}
	if err := relay.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
}
