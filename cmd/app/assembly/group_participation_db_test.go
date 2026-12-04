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
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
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
		if n == 6 || n == 8 {
			// The rollback restores the existing classifier wire.
			content := `{"primary_scene":"B01","target":"human","message_state":"complete","control":"none","already_resolved":0,"confidence":1}`
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": content}}}})
			return
		}
		var window intent.RelationShadowInput
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &window); err != nil {
			t.Errorf("window invalid: %v", err)
			http.Error(w, "invalid fixture", http.StatusBadRequest)
			return
		}

		if n == 5 {
			if len(window.FollowupIDs) != 1 || window.WaitingRelation != id.GroupRelationDirected {
				t.Errorf("waiting window missing same-speaker material or prior relation: %+v", window)
				http.Error(w, "invalid waiting window", http.StatusBadRequest)
				return
			}
			content, _ := json.Marshal(map[string]any{"material": "delivered", "resolution": "unresolved", "refs": []string{window.TriggerID, window.FollowupIDs[0]}})
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}}}})
			return
		}
		answer := intent.GroupParticipationWire{Relation: id.GroupRelationDirected, CandidateID: "none",
			MessageState: "complete", Resolution: "unresolved", IncrementalValue: "useful", Control: "none", AmbiguityPreference: "none", Refs: []string{window.TriggerID}}
		if n == 4 {
			answer.Relation = id.GroupRelationNoResponse
		}
		if n == 2 || n == 3 {
			if len(window.Interactions) != 1 || len(window.Interactions[0].Turns) != n-1 {
				t.Errorf("turn %d confirmed interactions = %+v", n, window.Interactions)
				http.Error(w, "missing confirmed chain", http.StatusBadRequest)
				return
			}
			candidate := window.Interactions[0]
			last := candidate.Turns[len(candidate.Turns)-1]
			answer.Relation, answer.CandidateID = id.GroupRelationContinuation, candidate.ID
			answer.Refs = append(answer.Refs, last.SourceID, last.ReplyID)
			if n == 3 {
				answer.MessageState = "incomplete"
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
	policy := sd.Default(sd.ScopeGroup, group)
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

	live := cfg.Settings{GroupParticipation: &cfg.GroupParticipation{Enabled: true, BotID: bot, GroupID: group}}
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
	for i, msg := range []string{"Nagi，火星有多大？", "你知道文明6嘛？"} {
		job, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, int64(7500+i), []ob.Segment{ob.Text(msg)}, 0, hasTurn)
		assertSent(job, i)
	}

	must(ingress.Handle(ctx, ob.BotID(bot), ob.Event{Post: ob.PostMessage, Type: ob.TypeGroup, GroupID: ob.GroupID(group), UserID: ob.UserID(owner), Sender: ob.Sender{ID: ob.UserID(owner)}, MessageID: 7502,
		Segments: []ob.Segment{ob.Text("推荐一个适合新手的文明？我下一条发我的玩法偏好。")}}))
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
	must(pool.QueryRow(ctx, `SELECT focus_claim_job_id FROM agent_outbound_messages WHERE platform_message_id=-102`).Scan(&claimedBy))
	if claimedBy != waitingJob {
		t.Fatalf("wait re-evaluation claimed receipt for job %d, want %d", claimedBy, waitingJob)
	}

	var interactions, turns int
	must(pool.QueryRow(ctx, `SELECT count(DISTINCT interaction_id),count(*) FROM intent_interaction_turns`).Scan(&interactions, &turns))
	if interactions != 1 || turns != 3 || len(wire.actions) != 3 || requests.Load() != 5 {
		t.Fatalf("interactions=%d turns=%d outbound=%d requests=%d", interactions, turns, len(wire.actions), requests.Load())
	}

	live.GroupParticipation = &cfg.GroupParticipation{Shadow: true, BotID: bot, GroupID: group}
	revision, err = settingsRepo.Insert(ctx, live, "participation-shadow")
	must(err)
	provider.Store(settings.Snapshot{Settings: live, Version: revision.Version})
	shadowJob, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7504, []ob.Segment{ob.Text("Nagi，能解释这个概念吗？")}, 0)
	var baseline, candidate string
	must(pool.QueryRow(ctx, `SELECT d.decision,s.semantic#>>'{group_participation,shadow_decision}' FROM intent_decision_snapshots s JOIN intent_decisions d ON d.id=s.decision_id WHERE d.job_id=$1`, shadowJob).Scan(&baseline, &candidate))
	if baseline != "silent" || candidate != "reply" || len(wire.actions) != 3 || requests.Load() != 7 {
		t.Fatalf("shadow baseline=%s candidate=%s outbound=%d requests=%d", baseline, candidate, len(wire.actions), requests.Load())
	}

	live.GroupParticipation = &cfg.GroupParticipation{}
	revision, err = settingsRepo.Insert(ctx, live, "participation-rollback")
	must(err)
	provider.Store(settings.Snapshot{Settings: live, Version: revision.Version})
	job, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7505, []ob.Segment{ob.Text("群内闲聊")}, 0)
	var rollout bool
	must(pool.QueryRow(ctx, `SELECT s.input @> '{"GroupParticipation":true}' FROM intent_decision_snapshots s JOIN intent_decisions d ON d.id=s.decision_id WHERE d.job_id=$1`, job).Scan(&rollout))
	if rollout || hasTurn(job) || len(wire.actions) != 3 || requests.Load() != 8 {
		t.Fatalf("rollback rollout=%t outbound=%d requests=%d", rollout, len(wire.actions), requests.Load())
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
