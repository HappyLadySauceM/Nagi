//go:build integration

package assembly

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agent "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	ac "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	cd "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	ci "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	out "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	oi "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	sd "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	si "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	cfg "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

func TestWorkerRelationShadowCapture(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	old := otel.GetTracerProvider()
	recorder := tracetest.NewSpanRecorder()
	tracing := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	otel.SetTracerProvider(tracing)
	t.Cleanup(func() { otel.SetTracerProvider(old); _ = tracing.Shutdown(context.Background()) })
	const bot, group, otherGroup, owner int64 = 101, 102, 103, 104
	const history, answer = "private-history-sentinel", "fixture reply"
	logger := slog.New(slog.NewTextHandler(testWriter{t}, nil))
	_, err := pool.Exec(ctx, `INSERT INTO bot_accounts(bot_id) VALUES ($1)`, bot)
	must(err)
	scopes, err := buildScope(pool)
	must(err)
	scopeRepo, err := si.NewRepo(pool)
	must(err)
	policy := sd.Default(sd.ScopeGroup, group)
	policy.Enabled, policy.StoreMessages, policy.AllowHistoryRead = true, true, true
	policy.ReplyMode = sd.ModeMentionOnly
	must(scopeRepo.Upsert(ctx, bot, policy))
	other := policy
	other.ScopeID = otherGroup
	must(scopeRepo.Upsert(ctx, bot, other))
	conv, err := buildConversation(pool, logger, false, false)
	must(err)
	repo, err := ci.NewRepo(pool)
	must(err)
	ingress, err := ci.NewIngress(conv, scopes, nil, logger)
	must(err)
	wire := &consentWire{}
	wire.client = obapp.NewClientService(wire, time.Second, logger)
	must(wire.client.BindIdentity(ob.BotID(bot)))
	accounts := svc.NewAccounts()
	must(accounts.Add(svc.NewAccountConnection("fixture", bot, wire.client)))
	outbound, err := oi.NewRepo(pool)
	must(err)
	ledger, err := out.NewCoordinator(outbound)
	must(err)
	replier, err := agent.NewReplier(agent.Options{Runtime: interactionFixtureRuntime(func(context.Context, ac.Request) (ac.Result, error) {
		return ac.Result{Text: answer, Model: "fixture"}, nil
	}), Scopes: scopes, Senders: accounts, Recorder: conv, Outbound: ledger, Logger: logger})
	must(err)
	workerConfig := &config.Config{Worker: config.Worker{Concurrency: 1, PollInterval: config.Duration(5 * time.Millisecond)}}
	workerConfig.Observability.RelationShadowCapture = &config.RelationShadowCapture{BotID: bot, GroupID: group}
	catalog, provider, err := buildSettings(workerConfig, logger, pool, nil)
	must(err)
	live := provider.Current()
	live.Settings.Intent.Enabled, live.Settings.AI.Enabled = true, true
	live.Settings.SemanticV3Groups = []cfg.SemanticV3Group{{BotID: bot, GroupID: group}, {BotID: bot, GroupID: otherGroup}}
	provider.Store(live)
	prompts, err := buildPromptService(workerConfig, logger, pool, provider)
	must(err)
	worker, _, _, _, _, err := buildWorker(workerConfig, logger, pool, provider, catalog, nil, prompts, nil, scopes, conv, accounts, replier, nil, nil, nil, nil)
	must(err)
	earlier, err := repo.Ingest(ctx, cd.IngestInput{BotID: bot, TargetID: group, SenderID: owner, Kind: cd.KindGroup,
		Text: history, Segments: []ob.Segment{ob.Text(history)}, PlatformMessageID: 200, ArchiveOnly: true})
	must(err)
	typedAttrs := func(span sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
		attrs := map[attribute.Key]attribute.Value{}
		for _, a := range span.Attributes() {
			attrs[a.Key] = a.Value
		}
		return attrs
	}
	captures := func() []sdktrace.ReadOnlySpan {
		var spans []sdktrace.ReadOnlySpan
		for _, span := range recorder.Ended() {
			if span.Name() == observability.RelationShadowCaptureSpan {
				spans = append(spans, span)
			}
		}
		return spans
	}
	segments := []ob.Segment{ob.At(ob.UserID(bot)), ob.Text("fixture question")}
	verifyDelivery := func(job int64) {
		t.Helper()
		var text, status, decision string
		must(pool.QueryRow(ctx, `SELECT o.text_content,o.status,d.decision FROM agent_outbound_messages o JOIN intent_decisions d ON d.job_id=o.job_id WHERE o.job_id=$1`, job).Scan(&text, &status, &decision))
		if text != answer || status != "sent" || decision != "reply" {
			t.Fatalf("reply=%q status=%q decision=%q", text, status, decision)
		}
	}
	foreign, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, otherGroup, owner, 201, segments, 0)
	verifyDelivery(foreign)
	if len(captures()) != 0 {
		t.Fatal("capture ran outside the designated pair")
	}
	job, topic := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 202, segments, 0, func(int64) bool { return len(captures()) == 1 })
	verifyDelivery(job)
	span := captures()[0]
	attrs := typedAttrs(span)
	var sourceAt, triggerAt time.Time
	must(pool.QueryRow(ctx, `SELECT src.created_at, cur.created_at FROM messages src CROSS JOIN message_jobs j JOIN messages cur ON cur.id=j.incoming_message_id WHERE src.id=$1 AND j.id=$2`, earlier.MessageID, job).Scan(&sourceAt, &triggerAt))
	if attrs["nagi.relation_shadow.result"].AsString() != "captured" || attrs["nagi.relation_shadow.message_count"].AsInt64() != 2 ||
		!slices.Equal(attrs["nagi.relation_shadow.offset_ms"].AsInt64Slice(), []int64{sourceAt.Sub(triggerAt).Milliseconds(), 0}) ||
		attrs["nagi.relation_shadow.capture_delay_ms"].AsInt64() < 0 || len(attrs) != 8 {
		t.Fatalf("unexpected capture attributes: %v", attrs)
	}
	if !slices.ContainsFunc(recorder.Ended(), func(process sdktrace.ReadOnlySpan) bool {
		return process.Name() == "nagi.message.process" && typedAttrs(process)["nagi.job_id"].AsInt64() == job &&
			process.SpanContext().SpanID() == span.Parent().SpanID() && process.SpanContext().TraceID() == span.SpanContext().TraceID()
	}) {
		t.Fatal("capture has no matching process span parent")
	}
	policy.AllowHistoryRead = false
	must(scopeRepo.Upsert(ctx, bot, policy))
	revoked, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 203, segments, topic, func(int64) bool { return len(captures()) == 2 })
	verifyDelivery(revoked)
	if last := typedAttrs(captures()[1]); last["nagi.relation_shadow.result"].AsString() != "unavailable" || len(last) != 3 {
		t.Fatalf("revoked capture exposed evidence: %v", last)
	}
	if len(wire.actions) != 3 {
		t.Fatalf("got %d send actions, want three", len(wire.actions))
	}
}
