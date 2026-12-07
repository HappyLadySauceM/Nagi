//go:build integration

package assembly

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agent "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	ac "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	audit "github.com/HappyLadySauceM/Nagi/internal/audit/infrastructure"
	cd "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	ci "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	id "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	out "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	oi "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	sd "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	si "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	settings "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	cfg "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	settingsinfra "github.com/HappyLadySauceM/Nagi/internal/settings/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestGroupParticipationWorkerConfirmedChain(t *testing.T) {
	pool := isolatedE4WorkerPool(t, t.Context())
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const bot, group, owner int64 = 7218, 7219, 7220
	logger := slog.New(slog.NewTextHandler(testWriter{t}, nil))
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(requests.Add(1))
		var request struct {
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
			t.Errorf("model request invalid: %v", err)
			http.Error(w, "invalid fixture", http.StatusBadRequest)
			return
		}
		var window intent.RelationShadowInput
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &window); err != nil {
			t.Errorf("window invalid: %v", err)
			http.Error(w, "invalid fixture", http.StatusBadRequest)
			return
		}

		if n == 5 || n == 25 {
			if len(window.FollowupIDs) != 1 || window.WaitingRelation != id.GroupRelationDirected {
				t.Errorf("waiting window missing same-speaker material or prior relation: %+v", window)
				http.Error(w, "invalid waiting window", http.StatusBadRequest)
				return
			}
			content, _ := json.Marshal(map[string]any{"material": "delivered", "resolution": "unresolved", "refs": []string{window.TriggerID, window.FollowupIDs[0]}})
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}}}})
			return
		}
		answer := intent.GroupParticipationWire{Addressee: "nagi", TaskScope: "new_request", ResponseNeed: "needed", RecipientEvidence: "self_address", CandidateID: "none",
			MessageState: "complete", Resolution: "unresolved", IncrementalValue: "useful", Control: "none", AmbiguityPreference: "none", Refs: []string{window.TriggerID}}
		if n == 4 || n == 24 {
			answer.Addressee, answer.ResponseNeed = "unknown", "none"
		}
		if n == 2 || n == 3 {
			if len(window.Interactions) != 1 || len(window.Interactions[0].Turns) != n-1 {
				t.Errorf("turn %d confirmed interactions = %+v", n, window.Interactions)
				http.Error(w, "missing confirmed chain", http.StatusBadRequest)
				return
			}
			candidate := window.Interactions[0]
			last := candidate.Turns[len(candidate.Turns)-1]
			answer.TaskScope, answer.RecipientEvidence, answer.CandidateID = "same_request", "turn", candidate.ID
			answer.Refs = append(answer.Refs, last.SourceID, last.ReplyID)
			if n == 2 {
				answer.ForeignMentionRole = "referent"
			}
			if n == 3 {
				answer.ForeignMentionRole = "referent"
				answer.MessageState = "incomplete"
			}
		}
		if n >= 8 {
			switch n {
			case 8, 10, 11, 12, 13:
				trigger := window.Messages[len(window.Messages)-1]
				for _, candidate := range window.Interactions {
					for _, turn := range candidate.Turns {
						if len(trigger.QQ.Replies) != 1 || trigger.QQ.Replies[0] != turn.ReplyID {
							continue
						}
						answer.TaskScope, answer.RecipientEvidence, answer.CandidateID = "same_request", "turn", candidate.ID
						answer.Refs = append(answer.Refs, turn.SourceID, turn.ReplyID)
						switch n {
						case 8, 11, 13:
							answer.ResponseNeed, answer.Resolution, answer.IncrementalValue = "none", "resolved", "none"
							answer.TurnClosure = turn.ReplyID
						case 10:
							answer.MessageState = "incomplete"
						}
					}
				}
				if answer.CandidateID == "none" {
					t.Errorf("turn %d missing quoted candidate: %+v", n, window.Interactions)
				}
			case 9:
				if len(window.Interactions) != 0 {
					t.Errorf("other sender saw candidate: %+v", window.Interactions)
				}
				answer.ResponseNeed, answer.Resolution, answer.IncrementalValue = "none", "resolved", "none"
			}
		}
		switch n {
		case 14:
			answer.RecipientEvidence = "turn"
			for _, msg := range window.Messages {
				if msg.Sender == window.SelfSender {
					answer.Refs = []string{window.TriggerID, msg.ID}
				}
			}
		case 15:
			answer.RecipientEvidence = "none"
		case 16:
			trigger := window.Messages[len(window.Messages)-1]
			if len(window.Interactions) != 0 || len(trigger.QQ.Replies) != 1 {
				t.Errorf("expected a verified quote from a new participant: %+v", trigger)
			}
			answer.RecipientEvidence = "protocol"
			answer.Refs = append(answer.Refs, trigger.QQ.Replies...)
		}
		if n == 18 || n == 19 {
			if len(window.Interactions) != 0 || len(window.RecentExpired) != 1 || len(window.RecentExpired[0].Turns) != 1 {
				t.Errorf("expected only the expired receipt for review: %+v", window)
				http.Error(w, "wrong review evidence", http.StatusBadRequest)
				return
			}
			previous := window.RecentExpired[0]
			receipt := previous.Turns[0]
			answer.Addressee, answer.TaskScope, answer.RecipientEvidence, answer.CandidateID = "nagi", "same_request", "none", previous.ID
			if n == 19 {
				answer.RecipientEvidence = "turn"
			}
			answer.Refs = append(answer.Refs, receipt.SourceID, receipt.ReplyID)
		}

		if n == 20 {
			trigger := window.Messages[len(window.Messages)-1]
			if len(trigger.QQ.Replies) != 1 {
				t.Errorf("expired quote missing protocol evidence: %+v", trigger.QQ)
				http.Error(w, "missing expired quote", http.StatusBadRequest)
				return
			}
			answer.RecipientEvidence, answer.TaskScope = "protocol", "same_request"
			answer.Refs = append(answer.Refs, trigger.QQ.Replies[0])
		}

		if n >= 21 && n != 24 {
			trigger := window.Messages[len(window.Messages)-1]
			if len(trigger.QQ.Replies) != 1 {
				t.Errorf("turn %d missing explicit receipt evidence: %+v", n, trigger.QQ)
				http.Error(w, "missing explicit quote", http.StatusBadRequest)
				return
			}
			answer.RecipientEvidence, answer.QuoteRole = "protocol", "direct_address"
			answer.Refs = append(answer.Refs, trigger.QQ.Replies[0])
			switch n {
			case 22:
				for _, candidate := range window.Interactions {
					for _, turn := range candidate.Turns {
						if turn.ReplyID == trigger.QQ.Replies[0] {
							answer.TaskScope, answer.CandidateID = "same_request", candidate.ID
							answer.Refs = append(answer.Refs, turn.SourceID)
						}
					}
				}
				if answer.CandidateID == "none" {
					t.Error("missing current interaction for the same-request quote")
				}
			case 23:
				answer.MessageState = "incomplete"
			case 26:
				_, err := pool.Exec(r.Context(), `UPDATE message_jobs j SET source_recalled=true
				  FROM agent_outbound_messages o WHERE o.job_id=j.id AND o.bot_id=$1 AND o.platform_message_id=-112`, bot)
				if err != nil {
					t.Error(err)
				}
			case 27:
				_, err := pool.Exec(r.Context(), `INSERT INTO messages(direction,platform_message_id,sender_id,bot_id,conversation_id)
				  SELECT 'incoming',platform_message_id,$2,bot_id,conversation_id FROM messages
				  WHERE bot_id=$1 AND direction='outgoing' AND platform_message_id=-113`, bot, owner)
				if err != nil {
					t.Error(err)
				}
			}
		}

		if n == 13 {
			// Simulate a newer version arriving after the worker read the model window.
			// 模拟工作器读取模型窗口后收到更新版本。
			if _, err := pool.Exec(r.Context(), `UPDATE intent_interactions i SET version=version+1
			 FROM intent_interaction_turns t JOIN messages h ON h.id=t.reply_message_id
			 WHERE t.source_message_id=i.current_source_message_id AND h.platform_message_id=-106`); err != nil {
				t.Errorf("change candidate version: %v", err)
			}
		}
		content, _ := json.Marshal(answer)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}}}})
	}))
	defer upstream.Close()

	_, err := pool.Exec(ctx, `INSERT INTO bot_accounts(bot_id) VALUES($1)`, bot)
	must(err)
	scopes, err := buildScope(pool)
	must(err)
	scopeRepo, err := si.NewRepo(pool)
	must(err)
	policy := sd.Default(sd.ScopeGroup, 0)
	policy.Enabled, policy.StoreMessages, policy.AllowHistoryRead, policy.ReplyMode = true, true, true, sd.ModeIntentBased
	policy.MessageIntervalMS = 0
	policy.ToolPermissions = map[string]bool{"qq.reply.current": true}
	must(scopeRepo.Upsert(ctx, bot, policy))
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
		return ac.Result{Text: fmt.Sprintf("这是第 %d 条完整回答。", requests.Load()), Model: "fixture"}, nil
	}), Scopes: scopes, Senders: accounts, Recorder: conv, Outbound: ledger, Logger: logger})
	must(err)

	live := cfg.Settings{}
	live.Intent.Enabled, live.AI.Enabled, live.Role.CallNames = true, true, map[int64]string{bot: "Nagi"}
	live.Role.BotName = "Nagi"
	live.Intent.Provider, live.Intent.Model = "openai", "fixture"
	live.Models = models.Catalog{Initialized: true, Profiles: []models.Profile{
		{ID: "fixture-intent", Usage: "intent", Protocol: "openai", Model: "fixture", BaseURL: upstream.URL, Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now()},
	}, Defaults: map[string]string{"intent": "fixture-intent"}}
	settingsRepo, err := settingsinfra.NewRepo(pool)
	must(err)
	revision, err := settingsRepo.Insert(ctx, live, "participation-fixture")
	must(err)
	provider := settings.NewProvider(settings.Snapshot{Settings: live, Version: revision.Version})
	catalog, err := settings.NewService(settings.Options{Repository: settingsRepo, Provider: provider, Cipher: continuationTestCipher{}, Logger: logger})
	must(err)
	workerConfig := &config.Config{Worker: config.Worker{Concurrency: 1, MaxPendingJobs: 10, PollInterval: config.Duration(5 * time.Millisecond)}}
	prompts, err := buildPromptService(workerConfig, logger, pool, provider)
	must(err)
	recorder, err := audit.NewAIRecorder(pool)
	must(err)
	worker, decisions, _, _, _, err := buildWorker(workerConfig, logger, pool, provider, catalog, nil, prompts, nil, scopes, conv, accounts, replier, nil, recorder, nil, nil)
	must(err)

	hasTurn := func(job int64) bool {
		var exists bool
		must(pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM intent_interaction_turns t JOIN message_jobs j ON j.incoming_message_id=t.source_message_id WHERE j.id=$1)`, job).Scan(&exists))
		return exists
	}
	assertSent := func(job int64, i int) {
		t.Helper()
		var decision, reason, status string
		var receipt int64
		must(pool.QueryRow(ctx, `SELECT d.decision,d.reason_code,o.status,o.platform_message_id
		  FROM agent_outbound_messages o JOIN LATERAL (SELECT decision,reason_code FROM intent_decisions WHERE job_id=o.job_id ORDER BY id DESC LIMIT 1) d ON true
		  WHERE o.job_id=$1`, job).Scan(&decision, &reason, &status, &receipt))
		t.Logf("turn %d decision=%s reason=%s delivery=%s receipt=%d", i+1, decision, reason, status, receipt)
		want := id.ReasonFocusFollowup
		if i == 0 {
			want = id.ReasonSceneDirected
		}
		if decision != "reply" || reason != want || status != "sent" || receipt != int64(-101-i) {
			t.Fatalf("turn %d decision=%s reason=%s expected %s", i, decision, reason, want)
		}
	}
	for i, segments := range [][]ob.Segment{
		{ob.Text("Nagi，文明6是什么游戏？")},
		{ob.At(7221), ob.Text(" 最喜欢玩文明6，你知道嘛？")},
	} {
		job, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, int64(7500+i), segments, 0, hasTurn)
		assertSent(job, i)
	}

	must(ingress.Handle(ctx, ob.BotID(bot), ob.Event{Post: ob.PostMessage, Type: ob.TypeGroup, GroupID: ob.GroupID(group), UserID: ob.UserID(owner), Sender: ob.Sender{ID: ob.UserID(owner)}, MessageID: 7502,
		Segments: []ob.Segment{ob.At(7221), ob.Text(" 推荐一个适合他这种新手的文明？我下一条发具体玩法。")}}))
	claim, err := repo.ClaimTopicRoute(ctx, time.Second)
	must(err)
	if claim == nil {
		t.Fatal("missing waiting source topic route")
	}
	topic, err := repo.ResolveTopicRoute(ctx, *claim, cd.TopicRouteResolution{Action: cd.TopicRouteOpen, ExpiresAt: time.Now().Add(time.Minute)})
	must(err)
	var waitingJob int64
	must(pool.QueryRow(ctx, `SELECT id FROM message_jobs WHERE incoming_message_id=$1`, claim.MessageID).Scan(&waitingJob))
	func() {
		workerCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- worker.Run(workerCtx) }()
		defer func() { stop(); <-done }()
		for {
			var parked bool
			must(pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM message_jobs j JOIN intent_requests r ON r.origin_job_id=j.id
			  JOIN intent_decisions d ON d.job_id=j.id JOIN intent_decision_snapshots s ON s.decision_id=d.id
			  WHERE j.id=$1 AND j.status='pending' AND r.state='open' AND d.decision='defer'
			  AND s.semantic#>>'{group_participation,bound_reply_message_id}'='-102')`, waitingJob).Scan(&parked))
			if parked {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7503, []ob.Segment{ob.Text("我的偏好是科技胜利。")}, topic.TopicID, func(int64) bool { return hasTurn(waitingJob) })
	assertSent(waitingJob, 2)
	var claimedBy int64
	var state string
	var collected bool
	must(pool.QueryRow(ctx, `SELECT t.claim_job_id,t.state,t.transitions @> '[{"State":"collecting"}]'::jsonb
 FROM intent_interaction_turns t JOIN messages reply ON reply.id=t.reply_message_id WHERE reply.platform_message_id=-102`).Scan(&claimedBy, &state, &collected))
	if claimedBy != waitingJob || state != "consumed" || !collected {
		t.Fatalf("wait re-evaluation job=%d state=%s collected=%v, want job=%d consumed", claimedBy, state, collected, waitingJob)
	}

	var interactions, turns int
	must(pool.QueryRow(ctx, `SELECT count(DISTINCT interaction_id),count(*) FROM intent_interaction_turns`).Scan(&interactions, &turns))
	if interactions != 1 || turns != 3 || len(wire.actions) != 3 || requests.Load() != 5 {
		t.Fatalf("interactions=%d turns=%d outbound=%d requests=%d", interactions, turns, len(wire.actions), requests.Load())
	}

	first, firstTopic := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7510,
		[]ob.Segment{ob.Text("Nagi，战锤是什么游戏？")}, 0, hasTurn)
	second, secondTopic := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7511,
		[]ob.Segment{ob.Text("Nagi，哪里适合观鸟？")}, 0, hasTurn)
	assertState := func(job int64, want string) {
		t.Helper()
		var turn, interaction string
		must(pool.QueryRow(ctx, `SELECT t.state,i.state FROM intent_interaction_turns t
		  JOIN intent_interactions i ON i.id=t.interaction_id
		  JOIN message_jobs j ON j.incoming_message_id=t.source_message_id WHERE j.id=$1`, job).Scan(&turn, &interaction))
		if turn != want || interaction != "open" && want != "closed" || want == "closed" && interaction != "closed" {
			t.Fatalf("job %d turn=%s interaction=%s, want turn %s", job, turn, interaction, want)
		}
	}
	runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7512,
		[]ob.Segment{ob.Reply(-101), ob.Text("懂了，这就够了")}, topic.TopicID)
	runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner+1, 7513,
		[]ob.Segment{ob.Reply(-104), ob.Text("好，这个话题结束")}, firstTopic)
	assertState(waitingJob, "open")
	assertState(first, "open")
	assertState(second, "open")

	must(ingress.Handle(ctx, ob.BotID(bot), ob.Event{Post: ob.PostMessage, Type: ob.TypeGroup, GroupID: ob.GroupID(group),
		UserID: ob.UserID(owner), Sender: ob.Sender{ID: ob.UserID(owner)}, MessageID: 7514,
		Segments: []ob.Segment{ob.Reply(-104), ob.Text("还想问一下，我下一条发角色截图。")}}))
	route, err := repo.ClaimTopicRoute(ctx, time.Second)
	must(err)
	if route == nil {
		t.Fatal("missing bound wait topic route")
	}
	_, err = repo.ResolveTopicRoute(ctx, *route, cd.TopicRouteResolution{Action: cd.TopicRouteFollowUp, TopicID: firstTopic, ExpiresAt: time.Now().Add(time.Minute)})
	must(err)
	var boundWaitingJob int64
	must(pool.QueryRow(ctx, `SELECT id FROM message_jobs WHERE incoming_message_id=$1`, route.MessageID).Scan(&boundWaitingJob))
	func() {
		workerCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- worker.Run(workerCtx) }()
		defer func() { stop(); <-done }()
		for {
			var parked bool
			must(pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM message_jobs j JOIN intent_requests r ON r.origin_job_id=j.id
			  JOIN intent_decisions d ON d.job_id=j.id WHERE j.id=$1 AND j.status='pending' AND r.state='open' AND d.decision='defer')`, boundWaitingJob).Scan(&parked))
			if parked {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	assertState(first, "collecting")
	closureJob, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7515,
		[]ob.Segment{ob.Reply(-104), ob.Text("我知道了，截图也不用看了，到这里吧。")}, firstTopic)
	assertState(first, "closed")
	assertState(waitingJob, "open")
	assertState(second, "open")
	var closureDecision int64
	var waitState, waitReason string
	must(pool.QueryRow(ctx, `SELECT d.id FROM intent_decisions d JOIN intent_decision_snapshots s ON s.decision_id=d.id
	  WHERE d.job_id=$1 AND d.decision='silent' AND d.reason_code=$2
	  AND s.semantic @> '{"group_participation":{"evidence_message_ids":[7515,7510,-104]}}'`, closureJob, id.ReasonTurnClosed).Scan(&closureDecision))
	changes, err := decisions.InteractionChanges(ctx, closureDecision)
	must(err)
	if len(changes) != 1 || changes[0].Previous != "collecting" || changes[0].State != "closed" ||
		changes[0].Reason != id.ReasonTurnClosed || changes[0].OutboundID == "" {
		t.Fatalf("closure ledger = %+v", changes)
	}
	must(pool.QueryRow(ctx, `SELECT state,reason_code FROM intent_requests WHERE origin_job_id=$1`, boundWaitingJob).Scan(&waitState, &waitReason))
	if waitState != "cancelled" || waitReason != id.ReasonTurnClosed || len(wire.actions) != 5 {
		t.Fatalf("closure wait state=%s reason=%s sent=%d", waitState, waitReason, len(wire.actions))
	}
	sibling, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7516,
		[]ob.Segment{ob.Reply(-105), ob.Text("谢谢，什么季节去更合适？")}, secondTopic, hasTurn)
	assertState(second, "consumed")
	assertState(sibling, "open")
	assertState(first, "closed")
	stale, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7517,
		[]ob.Segment{ob.Reply(-106), ob.Text("到这里就行，已经弄明白了。")}, secondTopic)
	assertState(sibling, "open")
	var staleChanges int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM intent_interaction_turns t,
	  LATERAL jsonb_array_elements(t.transitions) e WHERE e->>'JobID'=$1::bigint::text`, stale).Scan(&staleChanges))
	if staleChanges != 0 {
		t.Fatalf("stale decision recorded %d changes", staleChanges)
	}
	if len(wire.actions) != 6 || requests.Load() != 13 {
		t.Fatalf("got %d outbound and %d model calls", len(wire.actions), requests.Load())
	}

	for i, text := range []string{"我的天哪", "快点来网吧啊"} {
		job, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner+2, int64(7518+i),
			[]ob.Segment{ob.Text(text)}, 0)
		var action string
		var deliveries int
		must(pool.QueryRow(ctx, `SELECT decision,(SELECT count(*) FROM agent_outbound_messages WHERE job_id=$1)
		  FROM intent_decisions WHERE job_id=$1 ORDER BY id DESC LIMIT 1`, job).Scan(&action, &deliveries))
		if action != "silent" || deliveries != 0 || len(wire.actions) != 6 {
			t.Fatalf("unsupported address %d: action=%s deliveries=%d OneBot sends=%d", i, action, deliveries, len(wire.actions))
		}
	}
	quoted, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner+2, 7520,
		[]ob.Segment{ob.Reply(-106), ob.Text("那红叶一般什么时候最好看？")}, 0)
	var quotedAction, quotedReason, quotedDelivery string
	must(pool.QueryRow(ctx, `SELECT d.decision,d.reason_code,o.status FROM intent_decisions d
	  JOIN agent_outbound_messages o ON o.job_id=d.job_id WHERE d.job_id=$1 ORDER BY d.id DESC LIMIT 1`,
		quoted).Scan(&quotedAction, &quotedReason, &quotedDelivery))
	if quotedAction != "reply" || quotedReason != id.ReasonExplicitMention || quotedDelivery != "sent" || len(wire.actions) != 7 || requests.Load() != 16 {
		t.Fatalf("new participant quote: action=%s reason=%s delivery=%s OneBot sends=%d requests=%d",
			quotedAction, quotedReason, quotedDelivery, len(wire.actions), requests.Load())
	}

	historyOwner := owner + 3
	oldJob, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, historyOwner, 7521,
		[]ob.Segment{ob.Text("Nagi，问个陶艺问题？")}, 0, hasTurn)
	oldDelivery := time.Now().Add(-111 * time.Second)
	_, err = pool.Exec(ctx, `WITH aged AS (
	  UPDATE intent_interaction_turns t SET opened_at=$2,replied_at=$2,expires_at=$2::timestamptz+interval '90 seconds'
	  FROM message_jobs j WHERE j.id=$1 AND j.incoming_message_id=t.source_message_id
	  RETURNING t.source_message_id,t.reply_message_id,t.interaction_id
	), messages_at AS (
	  UPDATE messages m SET created_at=CASE WHEN m.id=a.source_message_id THEN $2::timestamptz-interval '1 second' ELSE $2 END
	  FROM aged a WHERE m.id IN (a.source_message_id,a.reply_message_id)
	)
	UPDATE intent_interactions i SET last_activity_at=$2,hard_deadline=$2::timestamptz+interval '10 minutes'
	FROM aged a WHERE i.id=a.interaction_id`, oldJob, oldDelivery)
	must(err)
	freshJob, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, historyOwner, 7522,
		[]ob.Segment{ob.Text("我用的是两种泥浆，你知道该先用哪种吗？")}, 0, hasTurn)
	var oldState, newState, newReason, reviewOutcome string
	var separate bool
	must(pool.QueryRow(ctx, `SELECT old.state,fresh.state,d.reason_code,s.semantic#>>'{group_participation,review_outcome}',
	  old.interaction_id<>fresh.interaction_id
	  FROM message_jobs j JOIN intent_interaction_turns old ON old.source_message_id=j.incoming_message_id
	  JOIN message_jobs k ON k.id=$2 JOIN intent_interaction_turns fresh ON fresh.source_message_id=k.incoming_message_id
	  JOIN intent_decisions d ON d.job_id=k.id AND d.decision='reply' JOIN intent_decision_snapshots s ON s.decision_id=d.id
	  WHERE j.id=$1`, oldJob, freshJob).Scan(&oldState, &newState, &newReason, &reviewOutcome, &separate))
	if oldState != "expired" || newState != "open" || newReason != id.ReasonSceneDirected || reviewOutcome != "accepted" ||
		!separate || requests.Load() != 19 || len(wire.actions) != 9 {
		t.Fatalf("expired=%s fresh=%s reason=%s review=%s separate=%t requests=%d deliveries=%d",
			oldState, newState, newReason, reviewOutcome, separate, requests.Load(), len(wire.actions))
	}

	quotedHistory, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, historyOwner, 7523,
		[]ob.Segment{ob.Reply(-108), ob.Text("你刚才说的步骤还能怎么简化？")}, 0, hasTurn)
	must(pool.QueryRow(ctx, `SELECT old.state, fresh.state, d.reason_code,
	  old.interaction_id NOT IN (fresh.interaction_id, newer.interaction_id) AND fresh.interaction_id<>newer.interaction_id
	  FROM message_jobs j JOIN intent_interaction_turns old ON old.source_message_id=j.incoming_message_id
	  JOIN message_jobs k ON k.id=$2 JOIN intent_interaction_turns fresh ON fresh.source_message_id=k.incoming_message_id
	  JOIN message_jobs l ON l.id=$3 JOIN intent_interaction_turns newer ON newer.source_message_id=l.incoming_message_id
	  JOIN intent_decisions d ON d.job_id=k.id AND d.decision='reply'
	  WHERE j.id=$1`, oldJob, quotedHistory, freshJob).Scan(&oldState, &newState, &newReason, &separate))
	if oldState != "expired" || newState != "open" || newReason != id.ReasonExplicitMention || !separate ||
		requests.Load() != 20 || len(wire.actions) != 10 {
		t.Fatalf("quoted expired=%s fresh=%s reason=%s separate=%t requests=%d deliveries=%d",
			oldState, newState, newReason, separate, requests.Load(), len(wire.actions))
	}

	assertQuoteInteraction := func(quotedJob, currentJob int64, wantIndependent bool, wantState string) {
		t.Helper()
		var independent, newRoot bool
		var state string
		must(pool.QueryRow(ctx, `SELECT old.interaction_id<>fresh.interaction_id,old.state,fresh.root_message_id=fresh.source_message_id
		  FROM intent_interaction_turns old JOIN message_jobs j ON j.incoming_message_id=old.source_message_id
		  JOIN message_jobs k ON k.id=$2 JOIN intent_interaction_turns fresh ON fresh.source_message_id=k.incoming_message_id
		  WHERE j.id=$1`, quotedJob, currentJob).Scan(&independent, &state, &newRoot))
		if independent != wantIndependent || newRoot != wantIndependent || state != wantState {
			t.Fatalf("quoted job %d → %d independent=%t root=%t state=%s", quotedJob, currentJob, independent, newRoot, state)
		}
	}
	independentQuote, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, historyOwner, 7524,
		[]ob.Segment{ob.Reply(-109), ob.Text("另外帮我查一下纸质贺卡怎么防潮。")}, 0, hasTurn)
	assertQuoteInteraction(freshJob, independentQuote, true, "open")
	continuingQuote, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, historyOwner, 7525,
		[]ob.Segment{ob.Reply(-109), ob.Text("刚才这项还想再补一个条件。")}, 0, hasTurn)
	assertQuoteInteraction(freshJob, continuingQuote, false, "consumed")

	must(ingress.Handle(ctx, ob.BotID(bot), ob.Event{Post: ob.PostMessage, Type: ob.TypeGroup, GroupID: ob.GroupID(group),
		UserID: ob.UserID(historyOwner), Sender: ob.Sender{ID: ob.UserID(historyOwner)}, MessageID: 7526,
		Segments: []ob.Segment{ob.Reply(-111), ob.Text("另一个问题请帮我看网页报错，我下一条把错误原文发来。")}}))
	independentClaim, err := repo.ClaimTopicRoute(ctx, time.Second)
	must(err)
	if independentClaim == nil {
		t.Fatal("missing independent quote topic route")
	}
	independentTopic, err := repo.ResolveTopicRoute(ctx, *independentClaim, cd.TopicRouteResolution{Action: cd.TopicRouteOpen, ExpiresAt: time.Now().Add(time.Minute)})
	must(err)
	var independentWaitJob int64
	must(pool.QueryRow(ctx, `SELECT id FROM message_jobs WHERE incoming_message_id=$1`, independentClaim.MessageID).Scan(&independentWaitJob))
	func() {
		workerCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- worker.Run(workerCtx) }()
		defer func() { stop(); <-done }()
		for {
			var parked bool
			must(pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM intent_requests WHERE origin_job_id=$1
			  AND state='open' AND scores @> '{"participation_wait_new_request":1}')`, independentWaitJob).Scan(&parked))
			if parked {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, historyOwner, 7527, []ob.Segment{ob.Text("页面显示报告资源不存在。")},
		independentTopic.TopicID, func(int64) bool { return hasTurn(independentWaitJob) })
	assertQuoteInteraction(independentQuote, independentWaitJob, true, "open")

	for _, blocked := range []struct{ message, quote int64 }{{7528, -112}, {7529, -113}} {
		job, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, historyOwner, blocked.message,
			[]ob.Segment{ob.Reply(ob.MessageID(blocked.quote)), ob.Text("另一个问题，你可以帮我缩短一段说明吗？")}, 0)
		var started bool
		must(pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM intent_decision_runs WHERE job_id=$1 AND reply_started)`, job).Scan(&started))
		if started || hasTurn(job) || len(wire.actions) != 13 {
			t.Fatalf("unsafe quoted receipt %d started a reply or produced a sent turn", blocked.quote)
		}
	}

	// All three tasks have valid decisions referring to the same outbound receipt.
	// 三条有效决策同时引用同一送达回执。
	type attempt struct {
		task id.Task
		run  string
	}
	var pending []attempt
	for i := range 3 {
		incoming, err := repo.Ingest(ctx, cd.IngestInput{BotID: bot, TargetID: group, SenderID: owner, Kind: cd.KindGroup,
			PlatformMessageID: int64(7506 + i), Text: "并行的相同追问", Segments: []ob.Segment{ob.Text("并行的相同追问")}})
		must(err)
		task := id.Task{JobID: incoming.JobID, ClaimToken: dbtest.Claim(t, pool, incoming.JobID), BotID: bot, Kind: "group",
			TargetID: group, ConversationID: incoming.ConversationID, Message: id.Message{RowID: incoming.MessageID, SenderID: owner}}
		run, started, err := decisions.StartDecisionRun(ctx, task)
		must(err)
		if !started {
			t.Fatal("parallel fixture did not start")
		}
		snapshot := &id.DecisionSnapshot{Version: id.SnapshotVersion, RunID: run,
			Input: id.SnapshotInput{Task: task, GroupParticipation: true, GenerationEligible: true, IntentAsked: true},
			Classification: id.Classification{Available: true, GroupParticipation: &id.GroupParticipationResult{
				Status: "complete", Relation: id.GroupRelationContinuation, CandidateBound: true, BoundReplyMessageID: -103, MessageState: "complete",
			}}}
		must(decisions.RecordDecisionRun(ctx, task.JobID, id.FinalDecision{RunID: run, Decision: id.DecisionReply, ReasonCode: id.ReasonFocusFollowup, Snapshot: snapshot}, task.ClaimToken))
		pending = append(pending, attempt{task, run})
	}
	type outcome struct {
		started bool
		err     error
	}
	outcomes := make(chan outcome, len(pending))
	for _, a := range pending {
		go func() {
			started, err := decisions.BeginDecisionReply(ctx, a.task, a.run)
			outcomes <- outcome{started, err}
		}()
	}
	var accepted int
	for range pending {
		result := <-outcomes
		must(result.err)
		if result.started {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("parallel claims accepted=%d, want 1", accepted)
	}

}
