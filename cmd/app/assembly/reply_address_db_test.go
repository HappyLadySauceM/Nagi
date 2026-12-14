//go:build integration

package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	agentapp "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	agentcontracts "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settingsapp "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
)

type addressFixtureGenerator struct{}

func (addressFixtureGenerator) Run(context.Context, agentcontracts.Request) (agentcontracts.Result, error) {
	return agentcontracts.Result{Text: "隔离测试回复"}, nil
}

type addressGateLedger struct {
	*outboundapp.Coordinator
	arrive    func() error
	afterMark bool
}

func (l addressGateLedger) MarkSending(ctx context.Context, id string, claims ...string) error {
	if !l.afterMark {
		if err := l.arrive(); err != nil {
			return err
		}
	}
	if err := l.Coordinator.MarkSending(ctx, id, claims...); err != nil {
		return err
	}
	if l.afterMark {
		return l.arrive()
	}
	return nil
}

func TestGroupReplyAddressCorrectionFromOneBot(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	wait := func(t *testing.T, label string, found func() bool) {
		t.Helper()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		for !found() {
			select {
			case <-deadline.C:
				t.Fatalf("timed out waiting for %s", label)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	const bot, recipient = 7851, 7852
	scopes, err := scopeinfra.NewRepo(pool)
	must(err)
	_, err = pool.Exec(ctx, "INSERT INTO bot_accounts(bot_id) VALUES($1)", bot)
	must(err)
	inbox, err := conversationinfra.NewRepo(pool)
	must(err)
	journal, err := intentinfra.NewDecisionsRepo(pool)
	must(err)
	book, err := outboundinfra.NewRepo(pool)
	must(err)
	ledger, err := outboundapp.NewCoordinator(book)
	must(err)

	connections := make(chan *websocket.Conn, 1)
	upgrader := websocket.Upgrader{}
	var sendCalls atomic.Int64
	var wireWrite sync.Mutex
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wire, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer wire.Close()
		connections <- wire
		for {
			var action struct {
				Action string
				Echo   string
			}
			if err := wire.ReadJSON(&action); err != nil {
				return
			}
			data := map[string]any{"user_id": bot}
			if action.Action == "send_group_msg" {
				data["message_id"] = 9000 + sendCalls.Add(1)
			}
			wireWrite.Lock()
			err = wire.WriteJSON(map[string]any{"status": "ok", "retcode": 0, "echo": action.Echo, "data": data})
			wireWrite.Unlock()
			if err != nil {
				return
			}
		}
	}))
	defer bridge.Close()

	cfg, err := config.Load(config.Options{LookupEnv: func(string) (string, bool) { return "", false }})
	must(err)
	cfg.Onebot.Endpoints[0].URL = "ws" + strings.TrimPrefix(bridge.URL, "http")
	cfg.Echo.Enabled, cfg.Intent.Enabled, cfg.AI.Enabled = false, false, false
	logger := slog.New(slog.NewTextHandler(t.Output(), nil))
	rt, err := Assemble(ctx, cfg, logger, pool)
	must(err)
	account := rt.Accounts[0]
	must(account.Client.BindIdentity(bot))
	transportCtx, stopTransport := context.WithCancel(ctx)
	var transport sync.WaitGroup
	transport.Go(func() { account.Transport.Run(transportCtx) })
	transport.Go(func() { _ = account.Dispatcher.Run(transportCtx) })
	defer func() { stopTransport(); _ = account.Transport.Close(); _ = account.Client.Close(); transport.Wait() }()
	var wire *websocket.Conn
	select {
	case wire = <-connections:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			State     intentapp.RelationShadowInput
			Questions map[string]json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Questions) != 6 {
			t.Error("invalid participation request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		addressee, need, refs := "directed_to_other_person", "none", req.State.TriggerID
		for _, message := range req.State.Messages {
			if message.ID == req.State.TriggerID && strings.Contains(message.Text, "网吧") {
				addressee, need = "directed_to_this_robot", "needed"
			}
		}
		if req.State.PendingRequestID != "" {
			refs += "," + req.State.PendingRequestID
		}
		answers := map[string]map[string]string{}
		for key, choice := range map[string]string{
			"addressee": addressee, "relation": "new", "response_need": need,
			"reply_path": "ordinary", "control": "none", "refs": refs,
		} {
			answers[key] = map[string]string{"choice": choice}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	}))
	defer modelServer.Close()
	profile := models.Profile{ID: "fixture", Version: 1, Protocol: "systemone", Model: "fixture",
		BaseURL: modelServer.URL, TimeoutSeconds: 5}
	router := newSemanticRouter(settingsapp.NewProvider(settingsapp.Snapshot{}), backgroundResolver{profile}, logger)
	router.background = intentapp.IntentBackground{Grants: &backgroundProbe{}, Scopes: rt.Scope}
	router.relationSource = journal.ReadGroupParticipationSource
	router.participationReplaySource = journal.WithParticipationReplaySource
	router.pendingReplyInputOrigin = journal.PendingReplyInputOrigin

	foreign := fmt.Sprintf("[CQ:at,qq=%d]", recipient)
	for i, tc := range []struct {
		name, original, update, second string
		quote, otherSender, otherGroup bool
		afterMark, wantCancel          bool
	}{
		{name: "quoted redirect", update: foreign, quote: true, wantCancel: true},
		{name: "bare foreign mention", update: foreign},
		{name: "reference to another person", original: "Nagi，" + foreign + "说的是哪家网吧？", update: foreign},
		{name: "name after question", original: "可以告诉我是哪家网吧吗，Nagi", update: foreign},
		{name: "explicit bot mention then quoted redirect", original: "[CQ:at,qq=7851] 快点来网吧啊", update: foreign, quote: true, wantCancel: true},
		{name: "different request", update: foreign + "你明天去哪里？"},
		{name: "different speaker", update: foreign, quote: true, otherSender: true},
		{name: "different group", update: foreign, quote: true, otherGroup: true},
		{name: "multiple recipients", update: foreign + "[CQ:at,qq=7853]", quote: true},
		{name: "multiple followups", update: foreign, second: "[CQ:at,qq=7853]"},
		{name: "after send boundary", update: foreign, quote: true, afterMark: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			group, sender := int64(7900+i*2), int64(8000+i*3)
			originalID := -int64(100 + i*10)
			for _, target := range []int64{group, group + 1} {
				p := scope.Default(scope.ScopeGroup, target)
				p.Enabled, p.StoreMessages, p.AllowHistoryRead, p.ReplyMode = true, true, true, scope.ModeIntentBased
				p.MessageIntervalMS = 0
				must(scopes.Upsert(ctx, bot, p))
			}
			ingest := func(target, owner, message int64, text string) (int64, int64, error) {
				wireWrite.Lock()
				err := wire.WriteJSON(map[string]any{"self_id": bot, "time": time.Now().Unix(),
					"post_type": "message", "message_type": "group", "group_id": target, "user_id": owner, "message_id": message, "message": ob.WireSegments(ob.ParseCQ(text))})
				wireWrite.Unlock()
				if err != nil {
					return 0, 0, err
				}
				var row, job int64
				timeout, done := context.WithTimeout(ctx, 3*time.Second)
				defer done()
				for {
					err := pool.QueryRow(timeout, `SELECT m.id,j.id FROM messages m JOIN message_jobs j ON j.incoming_message_id=m.id
 WHERE m.bot_id=$1 AND m.platform_message_id=$2 AND m.direction='incoming'`, bot, message).Scan(&row, &job)
					if err == nil {
						return row, job, nil
					}
					select {
					case <-timeout.Done():
						return 0, 0, err
					case <-time.After(5 * time.Millisecond):
					}
				}
			}
			original := tc.original
			if original == "" {
				original = "Nagi，快点来网吧啊"
			}
			originalRow, job, err := ingest(group, sender, originalID, original)
			must(err)
			_, err = pool.Exec(ctx, "UPDATE group_topic_routes SET status='unrelated',claim_token=NULL,lease_expires_at=NULL WHERE id=$1", originalRow)
			must(err)
			var evidence atomic.Int64
			arrive := func() error {
				target, owner := group, sender
				if tc.otherGroup {
					target++
				}
				if tc.otherSender {
					owner++
				}
				update := tc.update
				if tc.quote {
					update = fmt.Sprintf("[CQ:reply,id=%d]", originalID) + update
				}
				row, _, err := ingest(target, owner, originalID-1, update)
				evidence.Store(row)
				if err != nil || tc.second == "" {
					return err
				}
				_, _, err = ingest(target, owner, originalID-2, tc.second)
				return err
			}
			var arrival sync.Once
			var arrivalErr error
			gate := addressGateLedger{Coordinator: ledger, afterMark: tc.afterMark, arrive: func() error {
				arrival.Do(func() { arrivalErr = arrive() })
				return arrivalErr
			}}
			replier, err := agentapp.NewReplier(agentapp.Options{
				Runtime: addressFixtureGenerator{}, Scopes: rt.Scope, Senders: rt.Registry,
				Recorder: rt.Conversation, Outbound: gate, Logger: logger,
			})
			must(err)
			executor := intentapp.ReplyInputMerger{
				Store: journal,
				Next:  replier,
			}
			decider, err := intentapp.NewDecider(intentapp.Options{
				Scopes: rt.Scope, Recorder: journal, Executor: executor, Logger: logger,
				CallName: func(context.Context, int64) (string, string) { return "Nagi", "fixture" },
				Dynamic: func() intentapp.RuntimeConfig {
					return intentapp.RuntimeConfig{Enabled: true, AIEnabled: true, GroupParticipation: true}
				},
				Semantic: router,
			})
			must(err)
			worker, err := conversationinfra.NewWorker(inbox, intentProcessor{decider: decider}, conversationinfra.WorkerOptions{
				Concurrency: 1, MaxAttempts: 1, Audit: rt.AIAudit, PollInterval: 5 * time.Millisecond,
			}, logger)
			must(err)
			baseline := sendCalls.Load()
			workerCtx, stop := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() { done <- worker.Run(workerCtx) }()
			defer func() {
				stop()
				if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			}()
			var status, code, decision, outState string
			var row, receipt, reserved int64
			wait(t, "original and follow-up terminal jobs", func() bool {
				err := pool.QueryRow(ctx, `SELECT j.status,COALESCE(j.last_error_code,''),d.decision,
 COALESCE((j.reply_input_state->>'address_correction_message_id')::bigint,0),o.status,COALESCE(o.platform_message_id,0),b.reserved_messages
 FROM message_jobs j JOIN intent_decisions d ON d.job_id=j.id JOIN agent_outbound_messages o ON o.job_id=j.id
 JOIN agent_run_budgets b ON b.job_id=j.id
 JOIN message_jobs child ON child.incoming_message_id=$2 AND child.status IN ('done','cancelled','failed')
 WHERE j.id=$1 AND j.status IN ('done','cancelled','failed')`, job, evidence.Load()).Scan(&status, &code, &decision, &row, &outState, &receipt, &reserved)
				return err == nil
			})
			if decision != "reply" || evidence.Load() == 0 {
				t.Fatalf("unexercised gate: decision=%q evidence=%d", decision, evidence.Load())
			}
			if tc.wantCancel {
				if status != "cancelled" || code != outbound.GateAddressCorrected || row != evidence.Load() ||
					outState != "cancelled" || receipt != 0 || reserved != 0 || sendCalls.Load() != baseline {
					t.Fatalf("correction not enforced: job=%s (%s) evidence=%d outbound=%s receipt=%d budget=%d sends=%d",
						status, code, row, outState, receipt, reserved, sendCalls.Load()-baseline)
				}
				var independent bool
				must(pool.QueryRow(ctx, `SELECT NOT (reply_input_state ? 'merged_into') AND last_error_code IS DISTINCT FROM $2
 FROM message_jobs WHERE incoming_message_id=$1`, row, outbound.GateAddressCorrected).Scan(&independent))
				if !independent {
					t.Fatal("address evidence lost its independent job")
				}
				reopened, err := conversationinfra.NewRepo(pool)
				must(err)
				must(reopened.RecoverStaleJobs(ctx))
				var refusal *outbound.GateError
				if err := reopened.DeliveryError(ctx, job); !errors.As(err, &refusal) || refusal.Reason != outbound.GateAddressCorrected {
					t.Fatalf("recovery lost correction: %v", err)
				}
			} else if status != "done" || row != 0 || outState != "sent" || receipt <= 0 || sendCalls.Load() != baseline+1 {
				t.Fatalf("reply lost: job=%s (%s) evidence=%d outbound=%s receipt=%d sends=%d",
					status, code, row, outState, receipt, sendCalls.Load()-baseline)
			}
		})
	}
}
