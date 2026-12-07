//go:build integration

package assembly

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agent "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	ac "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	audit "github.com/HappyLadySauceM/Nagi/internal/audit/infrastructure"
	convo "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	cd "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	ci "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	id "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	out "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	oi "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	sd "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	si "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settings "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	cfg "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

type continuationTestCipher struct{}

func (continuationTestCipher) Seal(string) (string, error) { return "", nil }
func (continuationTestCipher) Open(string) (string, error) { return "", nil }

type continuationTestGenerator struct {
	requests []ac.Request
}

func (g *continuationTestGenerator) Run(_ context.Context, req ac.Request) (ac.Result, error) {
	g.requests = append(g.requests, req)
	if len(g.requests) > 1 {
		return ac.Result{Text: "fixture answer", Model: "fixture-generation"}, nil
	}
	return ac.Result{Text: invitationText, Model: "fixture-generation"}, nil
}

func TestContinuationIngressWorker(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		disabled, foreign, otherOwner bool
		alternateCalls                int32
		reply                         bool
	}{
		{name: "uncertain-continuation-reviewed", alternateCalls: 1, reply: true},
		{name: "alternate-no-response", alternateCalls: 1},
		{name: "alternate-timeout", alternateCalls: 1},
		{name: "structured-foreign", foreign: true},
		{name: "other-owner", otherOwner: true},
		{name: "opt-out", disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			pool := isolatedE4WorkerPool(t, ctx)
			spans := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
			original := otel.GetTracerProvider()
			otel.SetTracerProvider(tp)
			t.Cleanup(func() {
				otel.SetTracerProvider(original)
				if err := tp.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const bot, group, owner, message int64 = 7213900, 7213901, 7213902, 7213903
			const primaryModel, altModel = "fixture-systemone", "fixture-hy4"
			var primaryCalls, altCalls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/systemone":
					turn := primaryCalls.Add(1)
					var req struct {
						Model     string
						State     intentapp.RelationShadowInput
						Questions map[string]struct{ Criteria map[string]string }
					}
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != primaryModel {
						t.Errorf("invalid SystemOne request: model=%q err=%v", req.Model, err)
						http.Error(w, "primary request", 400)
						return
					}
					choices := map[string]string{"addressee": "directed_to_nagi", "task_scope": "new_request", "response_need": "needed", "recipient_evidence": "self_address", "ambiguity_preference": "none",
						"message_state": "complete", "resolution": "unresolved", "incremental_value": "useful", "control": "none", "turn_ref": "none", "other_ref": "none"}
					if turn >= 2 {
						state := req.State
						if len(state.Messages) != 3 || state.TriggerID != "m3" || state.Messages[0].Text != firstQuestion || state.Messages[1].Text != invitationText ||
							state.Messages[0].Sender == state.SelfSender || state.Messages[1].Sender != state.SelfSender || state.Messages[2].Sender == state.SelfSender ||
							!strings.Contains(state.Messages[2].Text, nextQuestion) || (len(state.Interactions) == 1) != !tc.otherOwner {
							t.Errorf("invalid second participation window: %+v", state)
						}
						choices["addressee"] = "unknown"
						choices["recipient_evidence"] = "none"
						if tc.foreign {
							choices["addressee"] = "directed_to_other"
						}
						if tc.otherOwner {
							choices["addressee"] = "unknown"
							choices["response_need"] = "none"
						}
					}
					answers := map[string]any{}
					for key, answer := range choices {
						if _, ok := req.Questions[key].Criteria[answer]; !ok {
							t.Errorf("SystemOne field %s lacks expected choice %s", key, answer)
						}
						answers[key] = map[string]string{"choice": answer}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
				case "/chat/completions":
					altCalls.Add(1)
					var req struct {
						Model    string
						Messages []struct{ Content string }
					}
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != altModel || len(req.Messages) != 2 {
						t.Errorf("invalid HY4 request: model=%q messages=%d err=%v", req.Model, len(req.Messages), err)
						http.Error(w, "alternate request", 400)
						return
					}
					for _, want := range []string{firstQuestion, invitationText, nextQuestion, "i1", "m1", "m2", "m3"} {
						if !strings.Contains(req.Messages[1].Content, want) {
							t.Errorf("HY4 request missing %q", want)
						}
					}
					if tc.name == "alternate-timeout" {
						select {
						case <-r.Context().Done():
						case <-time.After(18 * time.Second):
							t.Error("alternate request did not time out")
						}
						return
					}
					answer := `{"addressee":"nagi","task_scope":"same_request","response_need":"needed","recipient_evidence":"turn","candidate_id":"i1","ambiguity_preference":"none","message_state":"complete","resolution":"unresolved","incremental_value":"useful","control":"none","refs":["m3","m1","m2"]}`
					if tc.name == "alternate-no-response" {
						answer = `{"addressee":"unknown","task_scope":"unknown","response_need":"none","recipient_evidence":"none","candidate_id":"none","ambiguity_preference":"none","message_state":"complete","resolution":"resolved","incremental_value":"none","control":"none","refs":["m3"]}`
					}
					fmt.Fprintf(w, `{"choices":[{"message":{"content":%q},"finish_reason":"stop"}]}`, answer)
				default:
					t.Errorf("unexpected upstream path: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			_, err := pool.Exec(ctx, `INSERT INTO bot_accounts(bot_id) VALUES($1)`, bot)
			must(err)
			sr, err := si.NewRepo(pool)
			must(err)
			scopes, err := scope.NewService(sr)
			must(err)
			policy := sd.Default(sd.ScopeGroup, group)
			policy.Enabled, policy.StoreMessages, policy.AllowHistoryRead = true, true, true
			policy.ReplyMode = sd.ModeIntentBased
			policy.ToolPermissions = map[string]bool{"qq.reply.current": true}
			must(sr.Upsert(ctx, bot, policy))
			repo, err := ci.NewRepo(pool)
			must(err)
			conversation, err := convo.NewService(repo, logger)
			must(err)
			ingress, err := ci.NewIngress(conversation, scopes, nil, logger)
			must(err)
			accounts := svc.NewAccounts()
			wire := &consentWire{}
			wire.client = obapp.NewClientService(wire, time.Second, logger)
			must(wire.client.BindIdentity(ob.BotID(bot)))
			must(accounts.Add(svc.NewAccountConnection("fixture", bot, wire.client)))
			outbound, err := oi.NewRepo(pool)
			must(err)
			ledger, err := out.NewCoordinator(outbound)
			must(err)
			gen := &continuationTestGenerator{}
			replier, err := agent.NewReplier(agent.Options{Runtime: gen, Scopes: scopes, Senders: accounts, Recorder: conversation, Outbound: ledger, Logger: logger})
			must(err)

			live := cfg.Settings{SemanticV3Groups: []cfg.SemanticV3Group{{BotID: bot, GroupID: group}}}
			live.Role.CallNames = map[int64]string{bot: "Nagi"}
			live.Intent.Enabled, live.Intent.Provider, live.Intent.Model = true, "jev", primaryModel
			live.AI.Enabled = true
			live.ContinuationAdjudication = &cfg.ContinuationAdjudication{
				Enabled: true, ParticipationReview: !tc.disabled, BotID: bot, GroupID: group, PrimaryModel: primaryModel, Model: altModel,
			}
			now := time.Now()
			live.Models = models.Catalog{Initialized: true, Profiles: []models.Profile{
				{ID: "fixture-intent", Usage: "intent", Protocol: "jev", Model: primaryModel, BaseURL: upstream.URL + "/systemone", Version: 1, VerifiedVersion: 1, VerifiedAt: now},
				{ID: "fixture-generation", Usage: "generation", Protocol: "openai", Model: "fixture-generation", BaseURL: upstream.URL, Version: 1, VerifiedVersion: 1, VerifiedAt: now},
			}, Defaults: map[string]string{"intent": "fixture-intent", "generation": "fixture-generation"}}
			settingsRepo, err := settingsinfra.NewRepo(pool)
			must(err)
			revision, err := settingsRepo.Insert(ctx, live, "continuation-fixture")
			must(err)
			provider := settings.NewProvider(settings.Snapshot{Settings: live, Version: revision.Version})
			catalog, err := settings.NewService(settings.Options{Repository: settingsRepo, Provider: provider, Cipher: continuationTestCipher{}, Logger: logger})
			must(err)
			workerConfig := &config.Config{Worker: config.Worker{Concurrency: 1, MaxPendingJobs: 10, PollInterval: config.Duration(5 * time.Millisecond)}}
			prompts, err := buildPromptService(workerConfig, logger, pool, provider)
			must(err)
			recorder, err := audit.NewAIRecorder(pool)
			must(err)
			worker, decisions, _, _, replay, err := buildWorker(workerConfig, logger, pool, provider, catalog, nil, prompts, nil, scopes, conversation, accounts, replier, nil, recorder, nil, nil)
			must(err)

			firstJob, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, message, []ob.Segment{ob.Text(firstQuestion)}, 0, func(job int64) bool {
				var projected bool
				must(pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM intent_interaction_turns t JOIN message_jobs j ON j.incoming_message_id=t.source_message_id WHERE j.id=$1)`, job).Scan(&projected))
				return projected
			})
			sender := owner
			segments := []ob.Segment{ob.Text(nextQuestion)}
			if tc.foreign {
				segments = append([]ob.Segment{{Type: ob.SegAt, Data: map[string]string{"qq": strconv.FormatInt(owner+10, 10)}}}, segments...)
			}
			if tc.otherOwner {
				sender++
			}
			secondJob, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, sender, message+1, segments, 0)
			for _, job := range []int64{firstJob, secondJob} {
				var traceID, auditStatus string
				var configRevision int64
				must(pool.QueryRow(ctx, `SELECT trace_id,status,config_version FROM ai_audit_runs WHERE job_id=$1`, job).Scan(&traceID, &auditStatus, &configRevision))
				assertContinuationTrace(t, spans.Ended(), traceID)
				if configRevision != revision.Version || auditStatus != "done" {
					t.Errorf("job %d audit status=%s revision=%d (want done, %d)", job, auditStatus, configRevision, revision.Version)
				}
			}
			if primaryCalls.Load() != 2 || altCalls.Load() != tc.alternateCalls {
				t.Errorf("SystemOne calls=%d, HY4 calls=%d (want 2, %d)", primaryCalls.Load(), altCalls.Load(), tc.alternateCalls)
			}
			want := []string{invitationText}
			if tc.reply {
				want = append(want, "fixture answer")
			}
			if len(wire.actions) != len(want) || len(gen.requests) != len(want) {
				t.Fatalf("send calls=%d, generation calls=%d, want %d", len(wire.actions), len(gen.requests), len(want))
			}
			for i, action := range wire.actions {
				if action.Name != ob.ActionSendGroup || action.Params["group_id"] != group || ob.PlainText(action.Params["message"].([]ob.Segment)) != want[i] || gen.requests[i].SenderID != owner {
					t.Errorf("turn %d sent unexpected message or used an ineligible generation owner", i+1)
				}
			}
			var receiptCount, ownedReceiptCount int
			must(pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE status='sent' AND tool_call_id='final' AND target_kind='group' AND target_id=$3 AND ((job_id=$1 AND platform_message_id=-101) OR (job_id=$2 AND platform_message_id=-102))) FROM agent_outbound_messages WHERE job_id IN ($1,$2)`, firstJob, secondJob, group).Scan(&receiptCount, &ownedReceiptCount))
			if receiptCount != len(want) || ownedReceiptCount != len(want) {
				t.Errorf("outbound rows=%d confirmed=%d, want %d each", receiptCount, ownedReceiptCount, len(want))
			}
			var decision, reason string
			var bound bool
			var decisionID int64
			must(pool.QueryRow(ctx, `SELECT d.id,d.decision,d.reason_code,COALESCE(s.semantic#>>'{group_participation,bound_reply_message_id}'='-101',false)
				FROM intent_decisions d JOIN intent_decision_snapshots s ON s.decision_id=d.id WHERE d.job_id=$1`, secondJob).Scan(&decisionID, &decision, &reason, &bound))
			if tc.reply && (decision != "reply" || reason != id.ReasonFocusFollowup || !bound) || !tc.reply && (decision != "silent" || bound) {
				t.Errorf("second decision=%s reason=%s receipt bound=%t; want reply=%t", decision, reason, bound, tc.reply)
			}
			if !tc.reply {
				return
			}
			snapshot, err := decisions.Snapshot(ctx, decisionID)
			must(err)
			freeze := snapshot.Input.GroupParticipationFreeze
			if freeze == nil || freeze.Review == nil {
				t.Fatal("missing first or review snapshot")
			}
			if freeze.Review.Model != altModel || freeze.First.Model != primaryModel || len(freeze.Turns) != 1 ||
				!strings.Contains(freeze.First.Response, `"unknown"`) || !strings.Contains(freeze.Review.Response, `"task_scope":"same_request"`) {
				t.Fatalf("frozen models %q/%q turns=%d responses=%q/%q", freeze.First.Model, freeze.Review.Model, len(freeze.Turns), freeze.First.Response, freeze.Review.Response)
			}
			replay.WithReplayBudgetPlanner(func(_ context.Context, params intentcontracts.ReplayParameters) intentcontracts.ReplayBudgetPlan {
				plan := params.Budget
				plan.RequestLimit = 1
				return plan
			})
			estimate, err := replay.EstimateModelReplay(ctx, decisionID)
			must(err)
			if estimate.ConfirmationToken != "" || estimate.ReasonCode != "semantic_replay_budget_exhausted" {
				t.Fatalf("insufficient review budget: %+v", estimate)
			}
			replay.WithReplayBudgetPlanner(nil)
			estimate, err = replay.EstimateModelReplay(ctx, decisionID)
			must(err)
			if estimate.EstimatedExternalRequests != 2 || estimate.ConfirmationToken == "" {
				t.Fatalf("review budget estimate: %+v", estimate)
			}
			evaluation, err := replay.ReplayModelConfirmed(ctx, decisionID, estimate.ConfirmationToken, "", "")
			must(err)
			run := evaluation.After
			if run.Replay == nil || run.Replay.Status != "completed" || run.Replay.ExternalRequests != 2 ||
				run.Summary.Decision != "reply" || run.Summary.ReasonCode != id.ReasonFocusFollowup || primaryCalls.Load() != 3 || altCalls.Load() != 2 ||
				len(wire.actions) != 2 || len(gen.requests) != 2 {
				t.Fatalf("replay=%+v requests=%d/%d sends=%d", run.Replay, primaryCalls.Load(), altCalls.Load(), len(wire.actions))
			}
			must(repo.RecallGroupSource(ctx, cd.GroupRecall{BotID: bot, GroupID: group, PlatformMessageID: message, SenderID: owner, OperatorID: owner, ReceivedAt: time.Now()}))
			run, err = replay.ReplayModel(ctx, decisionID)
			must(err)
			if run.Replay == nil || run.Replay.Status != "not_comparable" || run.Replay.ReasonCode != "participation_replay_source_unavailable" ||
				primaryCalls.Load() != 3 || altCalls.Load() != 2 {
				t.Fatalf("recall replay=%+v requests=%d/%d", run.Replay, primaryCalls.Load(), altCalls.Load())
			}
		})
	}
}

func assertContinuationTrace(t *testing.T, spans []sdktrace.ReadOnlySpan, auditTraceID string) {
	t.Helper()
	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, span := range spans {
		if span.SpanContext().TraceID().String() == auditTraceID {
			if span.Name() == "nagi.message.receive" || span.Name() == "nagi.message.persist" || span.Name() == "nagi.message.process" {
				if byName[span.Name()] != nil {
					t.Errorf("duplicate %s span on audit trace %s", span.Name(), auditTraceID)
				}
				byName[span.Name()] = span
			}
		}
	}
	receive, persist, process := byName["nagi.message.receive"], byName["nagi.message.persist"], byName["nagi.message.process"]
	if receive == nil || persist == nil || process == nil {
		t.Errorf("audit trace %s missing receive=%t persist=%t process=%t", auditTraceID, receive != nil, persist != nil, process != nil)
		return
	}
	if receive.Parent().IsValid() || persist.Parent().SpanID() != receive.SpanContext().SpanID() || process.Parent().SpanID() != persist.SpanContext().SpanID() || persist.SpanKind() != trace.SpanKindProducer || process.SpanKind() != trace.SpanKindConsumer {
		t.Errorf("audit trace %s does not have receive → persist → process ancestry", auditTraceID)
	}
}
