//go:build integration

package assembly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agent "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	ac "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	convo "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	cd "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	ci "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	id "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ii "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	out "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	oi "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	sd "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	si "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
)

func TestWorkerObserveHumanAnswer(t *testing.T) {
	const question = "Which doors are open for the drill?"
	const aside = "The chairs were delivered this morning."
	const ack = "I saw the question."
	for _, tc := range []struct {
		name, contribution, resolution, final   string
		mixed, uncited, late, revoke, delivered bool
	}{
		{name: "unanswered_off_topic", final: "wait_unanswered", delivered: true},
		{name: "answered_then_off_topic", contribution: "Both north and east doors are open.", resolution: "resolved", final: id.RequestReasonResolved},
		{name: "acknowledged_then_off_topic", contribution: "I saw the question.", resolution: "unresolved", final: "wait_unanswered", delivered: true},
		{name: "partially_answered", contribution: "The north door is open.", resolution: "partial", final: "wait_unanswered", delivered: true},
		{name: "mixed_contributors", contribution: "The north door is open.", resolution: "partial", final: "wait_unanswered", mixed: true, delivered: true},
		{name: "uncited_contribution", contribution: ack, resolution: "unresolved", final: id.ReasonNoResponseNeeded, uncited: true},
		{name: "new_answer_during_generation", contribution: ack, resolution: "unresolved", final: "wait_unanswered", late: true},
		{name: "revoked_before_maturity", contribution: ack, resolution: "unresolved", final: "wait_reply_not_granted", revoke: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupCtx, stopSetup := context.WithTimeout(t.Context(), 30*time.Second)
			defer stopSetup()
			pool := isolatedE4WorkerPool(t, setupCtx)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const bot, group, asker, human, other int64 = 901, 902, 903, 904, 905
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			_, err := pool.Exec(setupCtx, `INSERT INTO bot_accounts(bot_id) VALUES($1)`, bot)
			must(err)
			sr, err := si.NewRepo(pool)
			must(err)
			scopes, err := scope.NewService(sr)
			must(err)
			policy := sd.Default(sd.ScopeGroup, group)
			policy.Enabled, policy.StoreMessages, policy.AllowHistoryRead = true, true, true
			policy.ReplyMode = sd.ModeIntentBased
			policy.ToolPermissions = map[string]bool{"qq.reply.current": true}
			must(sr.Upsert(setupCtx, bot, policy))
			repo, err := ci.NewRepo(pool)
			must(err)
			conv, err := convo.NewService(repo, logger)
			must(err)
			ingress, err := ci.NewIngress(conv, scopes, nil, logger)
			must(err)
			requests, err := ii.NewRequestsRepo(pool)
			must(err)
			decisions, err := ii.NewDecisionsRepo(pool)
			must(err)
			silences, err := ii.NewSilencesRepo(pool)
			must(err)
			outbound, err := oi.NewRepo(pool)
			must(err)
			ledger, err := out.NewCoordinator(outbound)
			must(err)
			wire := &consentWire{}
			wire.client = obapp.NewClientService(wire, time.Second, logger)
			must(wire.client.BindIdentity(ob.BotID(bot)))
			accounts := svc.NewAccounts()
			must(accounts.Add(svc.NewAccountConnection("fixture", bot, wire.client)))
			var generated int
			var enqueue func(sender, message int64, text string, topic int64) (int64, int64)
			var topic int64
			reply := "Both north and east doors are open."
			if tc.resolution == "partial" {
				reply = "The east door is also open."
			}
			replier, err := agent.NewReplier(agent.Options{Scopes: scopes, Senders: accounts, Recorder: conv, Outbound: ledger, Logger: logger,
				Runtime: interactionFixtureRuntime(func(_ context.Context, req ac.Request) (ac.Result, error) {
					generated++
					if req.TargetID != group || req.SenderID != asker || !req.AllowHistoryRead {
						t.Error("wrong generation scope")
					}
					if tc.contribution != "" && !slices.ContainsFunc(req.Messages, func(m ac.Message) bool { return m.Content == fmt.Sprintf("[用户%d] %s", human, tc.contribution) }) {
						t.Error("same-topic evidence missing from generation")
					}
					if slices.ContainsFunc(req.Messages, func(m ac.Message) bool { return m.Content == fmt.Sprintf("[用户%d] %s", other, aside) }) {
						t.Error("other-topic evidence entered generation")
					}
					if tc.mixed && !slices.ContainsFunc(req.Messages, func(m ac.Message) bool { return m.Content == fmt.Sprintf("[用户%d] %s", other, ack) }) {
						t.Error("second contributor missing from generation")
					}
					if tc.late {
						enqueue(other, 5, "Both doors are open now.", topic)
					}
					return ac.Result{Text: reply, Model: "fixture"}, nil
				}),
			})
			must(err)
			windows := make(chan id.SemanticV3Input, 12)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Messages []struct{ Content string } }
				var state id.SemanticV3Input
				if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) != 2 || json.Unmarshal([]byte(req.Messages[1].Content), &state) != nil || state.TriggerID == "" {
					t.Error("invalid V3 input")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				windows <- state
				p := map[string]any{"schema_version": id.SemanticV3Schema, "primary_scene": "E01", "target": "none", "speech_act": "statement", "focus_relation": "none", "focus_candidate_id": "", "message_state": "complete", "response_need": "none", "topic_relation": "same_topic", "resolution": "unresolved", "incremental_value": "useful", "control": "none", "evidence_message_ids": []string{state.TriggerID}, "confidence": 1}
				for _, m := range state.Messages {
					if m.ID == state.TriggerID && m.Text == question {
						p["primary_scene"], p["target"], p["speech_act"], p["response_need"] = "C03", "group", "question", "required"
						if state.Reevaluation {
							if !tc.uncited {
								p["evidence_message_ids"] = append([]string{state.TriggerID}, state.NewEvidenceIDs...)
							}
							p["resolution"] = tc.resolution
							if tc.resolution == "resolved" {
								p["response_need"], p["incremental_value"] = "none", "redundant"
							}
						}
					}
				}
				answer, _ := json.Marshal(p)
				_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(answer)}}}})
			}))
			defer server.Close()
			engine := id.EngineConfig{Mode: id.ModeBalanced, Thresholds: id.ThresholdsForMode(id.ModeBalanced), Wait: id.DefaultWaitTiming(), AllowProactive: true}
			engine.Thresholds.Reply = 66 // C03 scores 65 in this fixture.
			engine.Wait.OpenQuestionMS = 1500
			runtime := intent.RuntimeConfig{Enabled: true, AIEnabled: true, HistoryLimit: 30, Provider: "openai", Model: "fixture", SemanticV3: true, Engine: engine}
			decider, err := intent.NewDecider(intent.Options{Scopes: scopes, History: historyReader{svc: conv}, Activity: activityReader{svc: conv}, Focus: decisions, Recorder: decisions, Requests: requests, Silences: silences, Executor: replier, Logger: logger,
				Dynamic: func() intent.RuntimeConfig { return runtime }, Semantic: &ii.LocalClient{Config: ii.JevConfig{Endpoint: server.URL, Model: "fixture", Timeout: time.Second}},
			})
			must(err)
			worker, err := ci.NewWorker(repo, intentProcessor{decider: decider}, ci.WorkerOptions{Concurrency: 1, MaxAttempts: 1, PollInterval: 5 * time.Millisecond}, logger)
			must(err)
			stopSetup()
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			enqueue = func(sender, message int64, text string, topic int64) (int64, int64) {
				must(ingress.Handle(ctx, ob.BotID(bot), ob.Event{Post: ob.PostMessage, Type: ob.TypeGroup, GroupID: ob.GroupID(group), UserID: ob.UserID(sender), Sender: ob.Sender{ID: ob.UserID(sender)}, MessageID: ob.MessageID(message), Segments: []ob.Segment{ob.Text(text)}}))
				claim, err := repo.ClaimTopicRoute(ctx, time.Second)
				must(err)
				// A concurrent worker can briefly hold the conversation lock skipped by the router.
				// worker 可能暂时持有会话锁，路由领取会跳过这次扫描。
				for claim == nil {
					select {
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-time.After(5 * time.Millisecond):
					}
					claim, err = repo.ClaimTopicRoute(ctx, time.Second)
					must(err)
				}
				resolution := cd.TopicRouteResolution{Action: cd.TopicRouteOpen, ExpiresAt: time.Now().Add(time.Minute)}
				if topic != 0 {
					resolution.Action, resolution.TopicID = cd.TopicRouteContribution, topic
				}
				result, err := repo.ResolveTopicRoute(ctx, *claim, resolution)
				must(err)
				if result.Status != "resolved" || result.TopicID == 0 || topic != 0 && result.TopicID != topic {
					t.Fatalf("route %+v", result)
				}
				return claim.MessageID, result.TopicID
			}
			runUntil := func(stage string, ready func() bool) {
				workerCtx, stop := context.WithCancel(ctx)
				done := make(chan error, 1)
				go func() { done <- worker.Run(workerCtx) }()
				defer func() {
					stop()
					if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
						t.Error(err)
					}
				}()
				for !ready() {
					select {
					case <-ctx.Done():
						t.Fatalf("%s: %v", stage, ctx.Err())
					case <-time.After(5 * time.Millisecond):
					}
				}
			}
			var due time.Time
			row, topic := enqueue(asker, 1, question, 0)
			var job int64
			must(pool.QueryRow(ctx, `SELECT id FROM message_jobs WHERE incoming_message_id=$1`, row).Scan(&job))
			runUntil("waiting for the request to park", func() bool {
				var parked bool
				must(pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM message_jobs j JOIN intent_requests r ON r.origin_job_id=j.id WHERE j.id=$1 AND j.status='pending' AND j.attempts=0 AND r.state='open' AND r.reason_code='observe_human_answer' AND j.next_run_at=r.wait_expires_at AND j.next_run_at>clock_timestamp())`, job).Scan(&parked))
				return parked
			})
			var before id.RequestRecord
			before, found, err := requests.OriginRequest(ctx, job)
			must(err)
			due = before.WaitExpiresAt
			if !found || before.ThreadKey != fmt.Sprintf("topic:%d", topic) || before.OriginSenderID != asker || before.EvidenceCursor != row || len(wire.actions) != 0 {
				t.Fatalf("parked request=%+v sends=%d", before, len(wire.actions))
			}
			var contributionRow int64
			if tc.contribution != "" {
				contributionRow, _ = enqueue(human, 2, tc.contribution, topic)
			}
			asideRow, asideTopic := enqueue(other, 3, aside, 0)
			var secondRow int64
			if tc.mixed {
				secondRow, _ = enqueue(other, 4, ack, topic)
			}
			if asideTopic == topic {
				t.Fatal("aside shares the observed topic")
			}
			if tc.revoke {
				policy.ToolPermissions["qq.reply.current"] = false
				must(sr.Upsert(ctx, bot, policy))
			}
			runUntil("waiting for the worker to settle jobs", func() bool {
				var pending, failed int
				must(pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status IN ('pending','processing')),count(*) FILTER (WHERE status<>'done' AND status NOT IN ('pending','processing')) FROM message_jobs`).Scan(&pending, &failed))
				if pending != 0 {
					return false
				}
				wantFailed := 0
				if tc.late {
					wantFailed = 1 // The worker records rejected delivery as blocked.
					var blocked bool
					must(pool.QueryRow(ctx, `SELECT status='failed' AND last_error_code='blocked' AND delivery_reason='topic_version_stale' FROM message_jobs WHERE id=$1`, job).Scan(&blocked))
					if !blocked {
						t.Error("late answer did not block the origin job")
					}
				}
				if failed != wantFailed {
					t.Fatalf("%d worker jobs failed, want %d", failed, wantFailed)
				}
				return true
			})
			var reasons []string
			var matureAt time.Time
			var delta []byte
			rows, err := pool.Query(ctx, `SELECT d.decision || ':' || d.reason_code,d.created_at,COALESCE(s.input#>'{Request,Delta}','[]'::jsonb) FROM intent_decisions d LEFT JOIN intent_decision_snapshots s ON s.decision_id=d.id WHERE d.job_id=$1 ORDER BY d.id`, job)
			must(err)
			for rows.Next() {
				var reason string
				must(rows.Scan(&reason, &matureAt, &delta))
				reasons = append(reasons, reason)
			}
			rows.Close()
			must(rows.Err())
			wantAction, wantState, sends := "silent", id.RequestStateCancelled, 0
			if tc.delivered || tc.late {
				wantAction, wantState = "reply", id.RequestStateDone
			}
			if tc.delivered {
				sends = 1
			}
			if !slices.Equal(reasons, []string{"defer:wait_score", wantAction + ":" + tc.final}) || matureAt.Before(due) {
				t.Errorf("decisions=%v mature=%s due=%s", reasons, matureAt, due)
			}
			var evidence []id.Message
			must(json.Unmarshal(delta, &evidence))
			wantEvidence := contributionRow != 0 && !tc.revoke
			var evidenceRows, evidenceSenders []int64
			if wantEvidence {
				evidenceRows, evidenceSenders = []int64{contributionRow}, []int64{human}
			}
			if secondRow != 0 {
				evidenceRows, evidenceSenders = append(evidenceRows, secondRow), append(evidenceSenders, other)
			}
			var gotRows, gotSenders []int64
			for _, m := range evidence {
				gotRows, gotSenders = append(gotRows, m.RowID), append(gotSenders, m.SenderID)
			}
			if !slices.Equal(gotRows, evidenceRows) || !slices.Equal(gotSenders, evidenceSenders) {
				t.Errorf("mature delta=%+v contribution=%d aside=%d", evidence, contributionRow, asideRow)
			}
			after, found, err := requests.OriginRequest(ctx, job)
			must(err)
			if !found || after.ID != before.ID || after.ThreadKey != before.ThreadKey || after.State != wantState || after.StateVersion != before.StateVersion+1 || after.Reevaluations != 0 || tc.final == id.RequestReasonResolved && after.ReasonCode != id.RequestReasonResolved {
				t.Errorf("terminal request=%+v", after)
			}
			close(windows)
			var reevaluations int
			var calls int
			for state := range windows {
				calls++
				if !state.Reevaluation {
					continue
				}
				reevaluations++
				texts := []string{tc.contribution}
				if tc.mixed {
					texts = append(texts, ack)
				}
				if len(state.NewEvidenceIDs) != len(texts) || len(state.Messages) != len(texts)+1 || state.Messages[0].ID != state.TriggerID {
					t.Errorf("mature model evidence=%+v", state)
					continue
				}
				seen := map[string]bool{state.Messages[0].Sender: true}
				for i, text := range texts {
					m := state.Messages[i+1]
					if m.ID != state.NewEvidenceIDs[i] || m.Text != text || seen[m.Sender] || m.Bot || m.AtMS > state.DecisionAtMS {
						t.Errorf("mature model contribution=%+v", m)
					}
					seen[m.Sender] = true
				}
			}
			expectedCalls, expectedReevaluations := 2, 0 // Question and aside each have one decision.
			if contributionRow != 0 {
				expectedCalls++
			}
			if tc.mixed || tc.late {
				expectedCalls++
			}
			if wantEvidence {
				expectedCalls++
				expectedReevaluations++
			}
			if calls != expectedCalls || reevaluations != expectedReevaluations {
				t.Errorf("semantic calls=%d/%d, reevaluations=%d/%d", calls, expectedCalls, reevaluations, expectedReevaluations)
			}
			var receipts, total int
			var deliveredAt time.Time
			must(pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE job_id=$1 AND target_kind='group' AND target_id=$2 AND status='sent' AND tool_call_id='final' AND platform_message_id=-101),count(*),COALESCE(max(updated_at),'epoch') FROM agent_outbound_messages`, job, group).Scan(&receipts, &total, &deliveredAt))
			wantGenerated, wantRows := sends, sends
			if tc.late {
				wantGenerated, wantRows = 1, 1
				var reason string
				must(pool.QueryRow(ctx, `SELECT error_code FROM agent_outbound_messages WHERE job_id=$1 AND status='cancelled'`, job).Scan(&reason))
				if reason != "topic_version_stale" {
					t.Fatalf("late answer cancellation=%q", reason)
				}
			}
			if generated != wantGenerated || len(wire.actions) != sends || receipts != sends || total != wantRows {
				t.Fatalf("generated=%d/%d wire=%d/%d receipts=%d/%d ledger=%d/%d", generated, wantGenerated, len(wire.actions), sends, receipts, sends, total, wantRows)
			}
			t.Logf("%v, request=%s, semantic=%d (mature=%d), generated=%d, wire=%d, receipts=%d", reasons, after.State, calls, reevaluations, generated, len(wire.actions), receipts)
			if sends == 1 {
				action := wire.actions[0]
				if action.Name != ob.ActionSendGroup || action.Params["group_id"] != group || ob.PlainText(action.Params["message"].([]ob.Segment)) != reply || deliveredAt.Before(due) {
					t.Fatalf("wrong delivery or timing: %+v at %s due %s", action, deliveredAt, due)
				}
			}
		})
	}
}
