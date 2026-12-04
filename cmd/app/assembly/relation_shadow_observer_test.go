package assembly

import (
	"context"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	cd "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	ii "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	settings "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	sd "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

func TestRelationShadowObserverDropsBusyAndCancelsOnShutdown(t *testing.T) {
	shutdown, stop := context.WithCancel(t.Context())
	defer stop()
	claim, releaseClaim := context.WithCancel(shutdown)
	defer releaseClaim()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	jobCtx, parent := provider.Tracer("fixture").Start(claim, "nagi.message.process")
	started := make(chan context.Context, 1)
	finished := make(chan struct{})
	settingsProvider := settings.NewProvider(settings.Snapshot{Settings: sd.Settings{SemanticV3Groups: []sd.SemanticV3Group{{BotID: 1, GroupID: 2}}}})
	observe := relationShadowObserver(&config.RelationShadowCapture{BotID: 1, GroupID: 2}, settingsProvider,
		func(ctx context.Context, _ ii.RelationShadowSource) (intent.RelationShadowInput, error) {
			started <- ctx
			<-ctx.Done()
			close(finished)
			return intent.RelationShadowInput{}, ctx.Err()
		})
	job := cd.Job{BotID: 1, TargetID: 2, Kind: cd.KindGroup, Message: cd.Message{CreatedAt: time.Now()}}
	observe(jobCtx, shutdown, job)
	select {
	case ctx := <-started:
		releaseClaim()
		if ctx.Err() != nil {
			t.Fatal("released claim canceled committed observation")
		}
	case <-time.After(time.Second):
		t.Fatal("capture did not start")
	}
	observe(jobCtx, shutdown, job)
	parent.End()
	found := false
	for _, attr := range recorder.Ended()[0].Attributes() {
		found = found || attr.Key == "nagi.relation_shadow.dropped_busy" && attr.Value.AsBool()
	}
	if !found {
		t.Fatal("busy drop was not recorded on the process span")
	}
	stop()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not cancel the capture")
	}
}

func TestRelationShadowObserverRecordsStale(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	tracer := provider.Tracer("fixture")
	jobCtx, parent := tracer.Start(t.Context(), "nagi.message.process")
	defer parent.End()
	settingsProvider := settings.NewProvider(settings.Snapshot{Settings: sd.Settings{SemanticV3Groups: []sd.SemanticV3Group{{BotID: 1, GroupID: 2}}}})
	observe := relationShadowObserver(&config.RelationShadowCapture{BotID: 1, GroupID: 2}, settingsProvider,
		func(context.Context, ii.RelationShadowSource) (intent.RelationShadowInput, error) {
			return intent.RelationShadowInput{}, ii.ErrRelationShadowStale
		})
	observe(jobCtx, t.Context(), cd.Job{BotID: 1, TargetID: 2, Kind: cd.KindGroup, Message: cd.Message{CreatedAt: time.Now().Add(-2 * time.Minute)}})
	deadline := time.After(time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline:
			t.Fatal("missing stale capture span")
		case <-tick.C:
			for _, span := range recorder.Ended() {
				if span.Name() != observability.RelationShadowCaptureSpan {
					continue
				}
				for _, a := range span.Attributes() {
					if a.Key == "nagi.relation_shadow.result" && a.Value.AsString() == "stale" {
						return
					}
				}
				t.Fatalf("stale result not recorded: %v", span.Attributes())
			}
		}
	}
}
