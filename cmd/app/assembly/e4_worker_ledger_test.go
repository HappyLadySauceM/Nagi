//go:build integration

package assembly

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	cd "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	id "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agent "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	ac "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	eino "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/eino"
	replytool "github.com/HappyLadySauceM/Nagi/internal/agent/infrastructure/replytool"
	audit "github.com/HappyLadySauceM/Nagi/internal/audit/infrastructure"
	convo "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	ci "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	ic "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	ii "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	out "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	od "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	oi "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	pa "github.com/HappyLadySauceM/Nagi/internal/plugins/application"
	pc "github.com/HappyLadySauceM/Nagi/internal/plugins/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/plugins/infrastructure/builtin"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	sd "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	si "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settings "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	cfg "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"github.com/HappyLadySauceM/Nagi/pkg/db/migrations"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type e4FixtureGenerator struct{ calls atomic.Int32 }

func (g *e4FixtureGenerator) Run(_ context.Context, req ac.Request) (ac.Result, error) {
	if g.calls.Add(1) == 1 {
		prompt := req.Messages[0].Content
		pos := strings.Index(prompt, "NAGI_FOCUS_")
		if pos < 0 {
			return ac.Result{}, errors.New("missing V3 group declaration marker")
		}
		marker := strings.Fields(prompt[pos:])[0]
		return ac.Result{Text: invitationText + "\n" + marker + ` {"kind":"invitation","anchor":"换个话题","expected_slots":["话题"],"topic_switch_allowed":true}`, Model: "fixture-generation"}, nil
	}
	if !req.AllowHistoryRead || len(req.Messages) != 4 {
		return ac.Result{}, fmt.Errorf("second generation: history=%t, messages=%d", req.AllowHistoryRead, len(req.Messages))
	}
	source, reply, trigger := req.Messages[1], req.Messages[2], req.Messages[3]
	if source.Role != "user" || source.Content != fmt.Sprintf("[用户%d] %s", req.SenderID, firstQuestion) || source.CurrentInbound ||
		reply.Role != "assistant" || reply.Content != invitationText || reply.CurrentInbound ||
		trigger.Role != "user" || trigger.Content != fmt.Sprintf("[用户%d] %s", req.SenderID, nextQuestion) || !trigger.CurrentInbound {
		return ac.Result{}, fmt.Errorf("unexpected generation context: source=%+v reply=%+v trigger=%+v", source, reply, trigger)
	}
	return ac.Result{Text: "fixture answer", Model: "fixture-generation"}, nil
}

const invitationText = "我们也可以换个话题。"
const firstQuestion = "fixture question?"
const nextQuestion = "星图怎么读？"

func isolatedE4WorkerPool(t *testing.T, ctx context.Context) *db.Pool {
	t.Helper()
	shared := dbtest.Open(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// Both route claims and worker jobs draw from global queues. Give this worker its own schema.
	// 路由与任务均从全局队列领取，用独立 schema 隔离本测试的 worker。
	schema := fmt.Sprintf("e4_worker_%d", time.Now().UnixNano())
	_, err := shared.Exec(ctx, "CREATE SCHEMA "+schema)
	must(err)
	t.Cleanup(func() {
		if _, err := shared.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("PGOPTIONS", "-c search_path="+schema)
	pool, err := db.Connect(ctx, dbtest.DSN(t), 4)
	must(err)
	t.Cleanup(pool.Close)
	var currentSchema string
	must(pool.QueryRow(ctx, "SELECT current_schema()").Scan(&currentSchema))
	if currentSchema != schema {
		t.Fatalf("worker schema = %q, want %q", currentSchema, schema)
	}
	_, err = db.Migrate(ctx, pool, migrations.FS)
	must(err)
	return pool
}

func runE4WorkerTurn(t *testing.T, ctx context.Context, pool *db.Pool, repo *ci.Repo, ingress *ci.Ingress, worker *ci.Worker, bot, group, sender, message int64, segments []ob.Segment, topicID int64, completed ...func(int64) bool) (int64, int64) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(ingress.Handle(ctx, ob.BotID(bot), ob.Event{Post: ob.PostMessage, Type: ob.TypeGroup, GroupID: ob.GroupID(group), UserID: ob.UserID(sender), Sender: ob.Sender{ID: ob.UserID(sender)}, MessageID: ob.MessageID(message), Segments: segments}))
	claim, err := repo.ClaimTopicRoute(ctx, time.Second)
	must(err)
	if claim == nil {
		t.Fatal("missing ingress topic route")
	}
	resolution := cd.TopicRouteResolution{Action: cd.TopicRouteOpen, ExpiresAt: time.Now().Add(time.Hour)}
	if topicID != 0 {
		resolution.Action, resolution.TopicID = cd.TopicRouteFollowUp, topicID
	}
	topic, err := repo.ResolveTopicRoute(ctx, *claim, resolution)
	must(err)
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- worker.Run(workerCtx) }()
	defer func() {
		stop()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	var job int64
	var state, code string
	for {
		err = pool.QueryRow(ctx, `SELECT j.id,j.status,COALESCE(j.last_error_code,'') FROM messages m JOIN message_jobs j ON j.incoming_message_id=m.id WHERE m.bot_id=$1 AND m.platform_message_id=$2`, bot, message).Scan(&job, &state, &code)
		must(err)
		if state == "done" && (len(completed) == 0 || completed[0](job)) {
			break
		}
		if state == "failed" || state == "cancelled" {
			t.Fatalf("job %s (%s)", state, code)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	return job, topic.TopicID
}

func TestE4IngressWorkerConfirmedReply(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	old := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	defer func() { otel.SetTracerProvider(old); _ = tp.Shutdown(context.Background()) }()
	bot := time.Now().UnixMicro()
	const group, sender, message int64 = 7213901, 7213902, 7213903
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	_, err := pool.Exec(ctx, `INSERT INTO bot_accounts(bot_id) VALUES($1)`, bot)
	must(err)
	sr, err := si.NewRepo(pool)
	must(err)
	scopes, err := scope.NewService(sr)
	must(err)
	policy := sd.Default(sd.ScopeGroup, group)
	policy.Enabled = true
	policy.StoreMessages = true
	policy.AllowHistoryRead = true
	policy.ReplyMode = sd.ModeIntentBased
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
	gen := &e4FixtureGenerator{}
	replier, err := agent.NewReplier(agent.Options{Runtime: gen, Scopes: scopes, Senders: accounts, Recorder: conversation, Outbound: ledger, Logger: logger})
	must(err)
	var calls atomic.Int32
	secondWindow := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		turn := calls.Add(1)
		var req struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 || !strings.Contains(req.Messages[0].Content, "intent-semantic-v3") {
			t.Error("expected V3 classify request")
			w.WriteHeader(400)
			return
		}
		var state id.SemanticV3Input
		if err := json.Unmarshal([]byte(req.Messages[1].Content), &state); err != nil || state.TriggerID == "" {
			t.Error("missing V3 trigger")
			return
		}
		answer := fmt.Sprintf(`{"schema_version":"intent-semantic-v3","primary_scene":"A01","target":"self_agent","speech_act":"question","focus_relation":"none","focus_candidate_id":"","message_state":"complete","response_need":"required","topic_relation":"same_topic","resolution":"unresolved","incremental_value":"useful","control":"none","evidence_message_ids":[%q],"confidence":1}`, state.TriggerID)
		if turn == 2 {
			if len(state.Candidates) != 1 || len(state.Messages) != 3 {
				t.Errorf("second V3 request has %d candidates and %d messages, want 1 and 3", len(state.Candidates), len(state.Messages))
				http.Error(w, "window", 400)
				return
			}
			f := state.Candidates[0]
			source, reply, trigger := state.Messages[0], state.Messages[1], state.Messages[2]
			if f.SourceID != source.ID || f.ReplyID != reply.ID || f.InteractionKind != "invitation" || len(f.ExpectedSlots) != 1 || f.ExpectedSlots[0] != "话题" || source.Text != firstQuestion || reply.Text != invitationText || trigger.Text != nextQuestion || source.Bot || !reply.Bot || trigger.Bot || source.Sender != trigger.Sender || trigger.ID != state.TriggerID || trigger.AtMS-reply.AtMS <= id.GroupWindow.Milliseconds() {
				t.Error("second V3 request has incorrect invitation evidence")
				http.Error(w, "evidence", 400)
				return
			}
			if f.ID != "f1" || source.ID != "m1" || reply.ID != "m2" || trigger.ID != "m3" {
				t.Error("second V3 request has incorrect request-local aliases")
				http.Error(w, "aliases", 400)
				return
			}
			candidates := make([]any, 0, len(state.Candidates))
			for _, c := range state.Candidates {
				candidates = append(candidates, map[string]any{"id": c.ID, "source_id": c.SourceID, "reply_id": c.ReplyID})
			}
			secondWindow <- map[string]any{
				"schema_version": id.SemanticV3Schema,
				"outcome":        "answered",
				"trigger_id":     state.TriggerID,
				"truncated":      state.Truncated,
				"candidates":     candidates,
			}
			answer = fmt.Sprintf(`{"schema_version":"intent-semantic-v3","primary_scene":"B01","target":"self_agent","speech_act":"question","focus_relation":"invited_question","focus_candidate_id":%q,"message_state":"complete","response_need":"required","topic_relation":"new_topic_same_addressee","resolution":"unresolved","incremental_value":"useful","control":"none","evidence_message_ids":[%q,%q,%q],"confidence":1}`, f.ID, source.ID, reply.ID, trigger.ID)
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, answer)
	}))
	defer server.Close()
	decisions, err := ii.NewDecisionsRepo(pool)
	must(err)
	ar, err := audit.NewAIRecorder(pool)
	must(err)
	classifier := &ii.LocalClient{Config: ii.SystemOneConfig{Endpoint: server.URL, Model: "fixture-intent", Timeout: time.Second}}
	decider, err := intent.NewDecider(intent.Options{Scopes: scopes, Focus: decisions, History: historyReader{svc: conversation}, Recorder: decisions, Executor: replier, Semantic: classifier, Logger: logger})
	must(err)
	runtime := intent.RuntimeConfig{Enabled: true, AIEnabled: true, Provider: "openai", Model: "fixture-intent", SemanticV3: true, Engine: engineConfig(cfg.Settings{})}
	decider, err = intent.NewDecider(intent.Options{Scopes: scopes, Focus: decisions, History: historyReader{svc: conversation}, Recorder: decisions, Executor: replier, Semantic: classifier, Logger: logger, Dynamic: func() intent.RuntimeConfig { return runtime }})
	must(err)
	worker, err := ci.NewWorker(repo, intentProcessor{decider: decider}, ci.WorkerOptions{Concurrency: 1, MaxAttempts: 1, Audit: ar, PollInterval: 5 * time.Millisecond}, logger)
	must(err)
	runTurn := func(platformID int64, text string) (int64, int64) {
		return runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, sender, platformID, []ob.Segment{ob.Text(text)}, 0)
	}
	job, topic1 := runTurn(message, firstQuestion)
	var auditID, runID string
	must(pool.QueryRow(ctx, `SELECT a.id,r.id FROM ai_audit_runs a JOIN intent_decision_runs r ON r.job_id=a.job_id WHERE a.job_id=$1`, job).Scan(&auditID, &runID))
	file, err := os.ReadFile("../../nagi-eval/e4-ledger.sql")
	must(err)
	q := string(file)
	q = q[strings.Index(q, "SELECT jsonb_build_object"):strings.LastIndex(q, ";\nCOMMIT")]
	q = strings.ReplaceAll(strings.ReplaceAll(q, ":'audit_run'", "$1"), ":'decision_run'", "$2")
	var raw []byte
	must(pool.QueryRow(ctx, q, auditID, runID).Scan(&raw))
	var row struct {
		AuditRunID, DecisionRunID, TraceID, Decision, SemanticStatus, Target, JobState string
		Job                                                                            int64
		LastRequests                                                                   int
		DecisionClaim                                                                  string
		Outbox                                                                         []struct {
			Run, Status, Slot, Claim string
			PlatformID, TargetID     int64
		}
	}
	must(json.Unmarshal(raw, &row))
	if row.Job != job || row.AuditRunID != auditID || row.DecisionRunID != runID || len(row.TraceID) != 32 || row.TraceID == strings.Repeat("0", 32) || row.JobState != "done" || row.SemanticStatus != "complete" || row.Target != "self_agent" || row.Decision != "reply" || row.LastRequests != 1 || len(row.Outbox) != 1 || calls.Load() != 1 || gen.calls.Load() != 1 {
		t.Fatalf("unexpected chain: %+v, classify=%d generate=%d", row, calls.Load(), gen.calls.Load())
	}
	o := row.Outbox[0]
	if o.Slot != "final" || o.Status != "sent" || o.PlatformID != -101 || o.TargetID != group || o.Run != fmt.Sprintf("job-%d", job) || o.Claim != row.DecisionClaim {
		t.Fatal(o)
	}
	if err := pool.QueryRow(ctx, q, runID, runID).Scan(&raw); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("wrong audit matched", err)
	}
	var anchored bool
	must(pool.QueryRow(ctx, `SELECT text_content=$2 AND payload->'interaction_focus' @> '{"kind":"invitation","topic_switch_allowed":true,"expected_slots":["话题"]}' FROM agent_outbound_messages WHERE job_id=$1 AND platform_message_id=-101`, job, invitationText).Scan(&anchored))
	if !anchored || len(wire.actions) != 1 || ob.PlainText(wire.actions[0].Params["message"].([]ob.Segment)) != invitationText {
		t.Fatal("declaration or visible QQ text mismatch")
	}
	// Age the confirmed pair past the ordinary context window, within its invitation TTL.
	// 将已确认的两条消息移到普通上下文窗口外、邀请有效期内。
	_, err = pool.Exec(ctx, `UPDATE messages SET created_at=created_at-interval '150 seconds' WHERE bot_id=$1 AND platform_message_id IN ($2,-101)`, bot, message)
	must(err)
	next, topic2 := runTurn(message+1, nextQuestion)
	if topic1 == 0 || topic2 == 0 || topic1 == topic2 {
		t.Fatal("expected distinct routed topics", topic1, topic2)
	}
	var bound bool
	var storedWindow []byte
	must(pool.QueryRow(ctx, `SELECT d.decision='reply' AND s.input->'Focus'->>'MessageID'='-101' AND s.semantic#>>'{SemanticV3,focus_evidence_bound}'='true', s.semantic->'SemanticV3Window' FROM intent_decisions d JOIN intent_decision_snapshots s ON s.decision_id=d.id WHERE d.job_id=$1`, next).Scan(&bound, &storedWindow))
	if !bound || calls.Load() != 2 || gen.calls.Load() != 2 || len(wire.actions) != 2 {
		t.Fatalf("bound=%t classify=%d generate=%d send=%d", bound, calls.Load(), gen.calls.Load(), len(wire.actions))
	}
	var wantWindow map[string]any
	select {
	case wantWindow = <-secondWindow:
	default:
		t.Fatal("second V3 request window was not captured")
	}
	var gotWindow map[string]any
	if err := json.Unmarshal(storedWindow, &gotWindow); err != nil || gotWindow == nil {
		t.Fatal("second decision has no valid persisted SemanticV3Window object")
	}
	if !reflect.DeepEqual(gotWindow, wantWindow) {
		t.Fatal("persisted SemanticV3Window differs from the allowed request alias projection")
	}
	for i, want := range []string{invitationText, "fixture answer"} {
		action := wire.actions[i]
		segments, ok := action.Params["message"].([]ob.Segment)
		if action.Name != ob.ActionSendGroup || action.Params["group_id"] != group || !ok || ob.PlainText(segments) != want {
			t.Fatalf("turn %d: unexpected QQ send %+v", i+1, action)
		}
	}
	var receipts int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM agent_outbound_messages WHERE bot_id=$1 AND target_kind='group' AND target_id=$2 AND status='sent' AND tool_call_id='final' AND ((job_id=$3 AND platform_message_id=-101) OR (job_id=$4 AND platform_message_id=-102))`, bot, group, job, next).Scan(&receipts))
	if receipts != 2 {
		t.Fatalf("confirmed final receipts = %d, want 2", receipts)
	}

}

type interactionFixtureRuntime func(context.Context, ac.Request) (ac.Result, error)

func (f interactionFixtureRuntime) Run(ctx context.Context, req ac.Request) (ac.Result, error) {
	return f(ctx, req)
}

func TestWorkerProjectsConfirmedInteraction(t *testing.T) {
	t.Run("explicit-at-final", func(t *testing.T) { testWorkerInteraction(t, false, false) })
	t.Run("text-address-guarded-send-msg", func(t *testing.T) { testWorkerInteraction(t, true, false) })
	t.Run("streaming receipt before tail", func(t *testing.T) { testWorkerInteraction(t, false, true) })
}

func testWorkerInteraction(t *testing.T, sendTool, stream bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const bot, group, sender, message int64 = 7214900, 7214901, 7214902, 7214903
	const model = "fixture-interaction"
	const firstParagraph = "二分查找每一步将有序区间缩小一半，因此寻找目标所需的比较次数按对数增长。"
	var streamed atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream    bool
			Messages  []struct{ Content string }
			State     intent.RelationShadowInput
			Questions map[string]json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Stream && len(req.Messages) != 2 {
			http.Error(w, "invalid classify request", http.StatusBadRequest)
			return
		}
		if req.Stream {
			streamed.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", firstParagraph+"\n\n例如，")
			w.(http.Flusher).Flush()
			tick := time.NewTicker(5 * time.Millisecond)
			defer tick.Stop()
			for {
				var available bool
				err := pool.QueryRow(r.Context(), `SELECT EXISTS (
					SELECT 1 FROM intent_interaction_turns turn
					JOIN messages reply ON reply.id=turn.reply_message_id
					JOIN agent_outbound_messages o ON o.id=reply.outbound_id
					WHERE o.tool_call_id='final:part:1' AND o.status='sent'
					  AND o.platform_message_id<>0 AND o.platform_receipt_at IS NOT NULL)`).Scan(&available)
				if err != nil {
					t.Error("query first projected receipt:", err)
					return
				}
				if available {
					break
				}
				select {
				case <-r.Context().Done():
					t.Error("first segment was not projected before EOF")
					return
				case <-tick.C:
				}
			}
			fmt.Fprint(w, "data: {\"id\":\"fixture\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"在一百项中查找，只需比较不到十次。\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		state := req.State
		if state.TriggerID == "" || len(req.Questions) != 6 {
			http.Error(w, "missing trigger or questions", http.StatusBadRequest)
			return
		}
		relation, refs := "new", []string{state.TriggerID}
		for _, trigger := range state.Messages {
			if trigger.ID != state.TriggerID || len(trigger.QQ.Replies) != 1 {
				continue
			}
			refs = append(refs, trigger.QQ.Replies[0])
			for _, candidate := range state.Interactions {
				for _, turn := range candidate.Turns {
					if turn.ReplyID == trigger.QQ.Replies[0] {
						relation, refs = "continuation", []string{state.TriggerID, turn.SourceID, turn.ReplyID}
					}
				}
			}
			break
		}
		answers := make(map[string]any)
		for key, choice := range map[string]string{"addressee": "directed_to_this_robot", "relation": relation, "response_need": "needed", "reply_path": "ordinary", "control": "none", "refs": strings.Join(refs, ",")} {
			answers[key] = map[string]string{"choice": choice}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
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
	policy.ToolPermissions = map[string]bool{replytool.Permission: true}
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
	firstSegments := []ob.Segment{ob.At(ob.UserID(bot)), ob.Text(firstQuestion)}
	wantReason, wantAction := id.ReasonExplicitMention, ob.ActionSendGroup
	const firstAnswer = "答案是三。"
	var generated int
	gen := interactionFixtureRuntime(func(ctx context.Context, req ac.Request) (ac.Result, error) {
		generated++
		if generated != 1 || !sendTool {
			return ac.Result{Text: firstAnswer, Model: "fixture"}, nil
		}
		provider := builtin.NewPublicProvider(builtin.PublicOptions{Send: func(call context.Context, command ob.PublicCommand) (pc.SendReceipt, error) {
			return replytool.SendPublic(call, replytool.Options{Ledger: ledger}, command, wire.client.ExecutePublic)
		}})
		tools, err := provider.Tools(ctx)
		if err != nil {
			return ac.Result{}, err
		}
		for _, tool := range tools {
			if tool.Descriptor.ID != replytool.ToolID {
				continue
			}
			scope := pa.Scope{BotID: req.BotID, JobID: req.JobID, ClaimToken: req.ClaimToken, ConversationID: req.ConversationID,
				Kind: req.Kind, TargetID: req.TargetID, SenderID: req.SenderID, MessageID: req.MessageID, Permissions: req.PermissionOverrides}
			receipt, err := pa.Guard(scope, tool.Descriptor, tool.Invoke)(pa.WithToolCallID(ctx, "fixture-send"),
				fmt.Sprintf(`{"message_type":"group","group_id":%d,"message":%q}`, group, firstAnswer))
			if err != nil || !strings.Contains(receipt, `"sent"`) {
				return ac.Result{}, fmt.Errorf("guarded qq.send_msg receipt = %q, err = %v", receipt, err)
			}
			return ac.Result{Model: "fixture", ToolRuns: []ac.ToolRun{{ToolID: replytool.ToolID}}}, nil
		}
		return ac.Result{}, errors.New("qq.send_msg missing")
	})
	if sendTool {
		firstSegments = []ob.Segment{ob.Text("Nagi，请介绍这个主题")}
		wantReason, wantAction = id.ReasonSceneDirected, ob.ActionSendMessage
	}
	var generation ac.Runtime = gen
	if stream {
		generation, err = eino.NewRuntime(ctx, eino.Config{BaseURL: upstream.URL, Model: model, APIKey: "fixture", Timeout: 5 * time.Second})
		must(err)
	}
	replier, err := agent.NewReplier(agent.Options{Runtime: generation, Scopes: scopes, Senders: accounts, Recorder: conversation,
		Outbound: ledger, Logger: logger, Sending: od.Limits{MaxMessages: 2, MaxCharsPerMessage: 500, MaxTotalChars: 1000}})
	must(err)
	live := cfg.Settings{SemanticV3Groups: []cfg.SemanticV3Group{{BotID: bot, GroupID: group}}}
	live.Role.CallNames = map[int64]string{bot: "Nagi"}
	live.Intent.Enabled, live.Intent.Provider, live.Intent.Model, live.AI.Enabled = true, "systemone", model, true
	live.Models = models.Catalog{Initialized: true, Profiles: []models.Profile{
		{ID: "fixture-intent", Usage: "intent", Protocol: "systemone", Model: model, BaseURL: upstream.URL, Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now()},
	}, Defaults: map[string]string{"intent": "fixture-intent"}}
	settingsRepo, err := settingsinfra.NewRepo(pool)
	must(err)
	revision, err := settingsRepo.Insert(ctx, live, "interaction-worker-fixture")
	must(err)
	provider := settings.NewProvider(settings.Snapshot{Settings: live, Version: revision.Version})
	catalog, err := settings.NewService(settings.Options{Repository: settingsRepo, Provider: provider, Cipher: continuationTestCipher{}, Logger: logger})
	must(err)
	workerConfig := &config.Config{Worker: config.Worker{Concurrency: 1, PollInterval: config.Duration(5 * time.Millisecond)}}
	prompts, err := buildPromptService(workerConfig, logger, pool, provider)
	must(err)
	recorder, err := audit.NewAIRecorder(pool)
	must(err)
	worker, decisions, _, _, _, err := buildWorker(workerConfig, logger, pool, provider, catalog, nil, prompts, nil, scopes, conversation, accounts, replier, nil, recorder, nil, nil)
	must(err)

	if stream {
		outbound.SetInteractionLifecycle(decisions.CheckInteractionDelivery, func(ctx context.Context, outboundID string) {
			_, err := decisions.ProjectConfirmedInteraction(ctx, outboundID)
			if err != nil {
				t.Error("project confirmed stream receipt:", err)
			}
		})
	}
	projected := func(job int64) bool {
		var exists bool
		must(pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM intent_interaction_turns t
		 JOIN message_jobs j ON j.incoming_message_id=t.source_message_id WHERE j.id=$1)`, job).Scan(&exists))
		return exists
	}
	firstJob, topic := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, sender, message, firstSegments, 0, projected)
	if stream {
		var receipts int
		must(pool.QueryRow(ctx, `SELECT count(*) FROM agent_outbound_messages
		     WHERE job_id=$1 AND status='sent' AND tool_call_id IN ('final:part:1','final:part:2')`, firstJob).Scan(&receipts))
		if receipts != 2 || streamed.Load() != 1 || len(wire.actions) != 2 {
			t.Fatalf("streamed generation %d, receipts %d, wire deliveries %d", streamed.Load(), receipts, len(wire.actions))
		}
		return
	}
	var firstOutbound, conversationID, reason string
	var firstReceipt, firstSource int64
	must(pool.QueryRow(ctx, `SELECT o.id,o.platform_message_id,o.conversation_id,j.incoming_message_id,d.reason_code
	 FROM agent_outbound_messages o JOIN message_jobs j ON j.id=o.job_id JOIN intent_decisions d ON d.job_id=j.id
	 WHERE j.id=$1 AND o.status='sent' AND o.action=$2 AND NOT (o.payload ? 'interaction_focus')`, firstJob, wantAction).
		Scan(&firstOutbound, &firstReceipt, &conversationID, &firstSource, &reason))
	if reason != wantReason {
		t.Fatalf("first decision reason = %q, want %q", reason, wantReason)
	}
	secondJob, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, sender, message+1,
		[]ob.Segment{ob.Reply(ob.MessageID(firstReceipt)), ob.At(ob.UserID(bot)), ob.Text(nextQuestion)}, topic, projected)
	var secondSource int64
	must(pool.QueryRow(ctx, `SELECT incoming_message_id FROM message_jobs WHERE id=$1`, secondJob).Scan(&secondSource))
	state, err := decisions.ActiveInteractions(ctx, ic.InteractionQuery{BotID: bot, GroupID: group, ConversationID: conversationID, OwnerSenderID: sender, CurrentMessageRowID: secondSource})
	must(err)
	if len(state) != 1 || len(state[0].CompletedTurns) != 1 || state[0].CompletedTurns[0].SourceMessageRowID != firstSource || state[0].CompletedTurns[0].OutboundID != firstOutbound {
		t.Fatalf("interaction visible to turn two = %+v", state)
	}
	probe, err := repo.Ingest(ctx, cd.IngestInput{BotID: bot, Kind: cd.KindGroup, TargetID: group, PlatformMessageID: message + 2, SenderID: sender, Text: "state probe", ArchiveOnly: true})
	must(err)
	continued, err := decisions.ActiveInteractions(ctx, ic.InteractionQuery{BotID: bot, GroupID: group, ConversationID: conversationID, OwnerSenderID: sender, CurrentMessageRowID: probe.MessageID})
	must(err)
	if len(continued) != 1 || continued[0].ID != state[0].ID || len(continued[0].CompletedTurns) != 2 || continued[0].CompletedTurns[1].SourceMessageRowID != secondSource {
		t.Fatalf("two worker turns in one interaction = %+v", continued)
	}
	if len(wire.actions) != 2 || wire.actions[0].Name != wantAction || generated != 2 {
		t.Fatalf("wire actions=%+v, generation requests=%d", wire.actions, generated)
	}
	for _, who := range []struct{ group, sender int64 }{{group, sender + 1}, {group + 1, sender}} {
		if who.group != group {
			policy.ScopeID = who.group
			must(sr.Upsert(ctx, bot, policy))
		}
		probe, err := repo.Ingest(ctx, cd.IngestInput{BotID: bot, Kind: cd.KindGroup, TargetID: who.group, PlatformMessageID: message + 3, SenderID: who.sender, Text: "scope probe", ArchiveOnly: true})
		must(err)
		foreign, err := decisions.ActiveInteractions(ctx, ic.InteractionQuery{BotID: bot, GroupID: who.group, ConversationID: probe.ConversationID, OwnerSenderID: who.sender, CurrentMessageRowID: probe.MessageID})
		must(err)
		if len(foreign) != 0 {
			t.Fatalf("unexpected interaction for group=%d sender=%d: %+v", who.group, who.sender, foreign)
		}
	}
}
