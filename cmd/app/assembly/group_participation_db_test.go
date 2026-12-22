//go:build integration

package assembly

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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
			State     intent.RelationShadowInput
			Questions map[string]struct{ Criteria map[string]string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !hasFixtureParticipationQuestions(request.Questions) {
			t.Errorf("invalid single technical call: %v", err)
			http.Error(w, "invalid fixture", http.StatusBadRequest)
			return
		}
		window := request.State
		trigger := window.Messages[len(window.Messages)-1]
		fields := fixtureParticipationOptions(window.TriggerID, "new_to_bot")
		switch n {
		case 1, 2, 3, 4:
			var picked *intent.RelationShadowTurn
			for _, candidate := range window.Interactions {
				for _, turn := range candidate.Turns {
					if len(trigger.QQ.Replies) == 1 && slices.Contains(trigger.QQ.Replies, turn.ReplyID) || len(trigger.QQ.Replies) == 0 && turn.Current {
						if picked != nil {
							t.Error("ambiguous fixture turn")
						}
						receipt := turn
						picked = &receipt
					}
				}
			}
			if picked == nil {
				t.Errorf("case %d missing verified source and reply", n)
				break
			}
			turn := fixtureTurn(picked.ReplyID)
			switch n {
			case 1:
				fields["action"] = "follow_up@" + turn
			case 2:
				fields["action"] = "revise@" + turn
			case 3, 4:
				fields["action"], fields["previous_task_effect"], fields["task_effect_evidence"] = "ack", "complete@"+turn, window.TriggerID
				if n == 3 {
					if _, err := pool.Exec(r.Context(), `UPDATE intent_interactions i SET version=version+1
					 FROM intent_interaction_turns t JOIN messages h ON h.id=t.reply_message_id
					 WHERE t.source_message_id=i.current_source_message_id AND h.platform_message_id=-103`); err != nil {
						t.Errorf("change candidate version: %v", err)
					}
				}
			}
		case 6, 7, 8, 9:
			fields["memory_action"] = "none"
			if n == 7 || n == 9 {
				fields["information_needs.history"] = "yes"
			}
		case 5:
			fields["action"] = "uncertain"
			if len(window.Interactions) != 0 {
				t.Error("another sender received a turn it did not own")
			}
		}
		answers := make(map[string]any, len(fields))
		for key, question := range request.Questions {
			option := fixtureParticipationChoice(key, fields)
			if key == "human_recipient_evidence" {
				option = "none"
			}
			if _, ok := question.Criteria[option]; !ok {
				t.Errorf("question %s missing fixture choice %s", key, option)
			}
			answers[key] = map[string]string{"choice": option}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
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
	var generations atomic.Int32
	replier, err := agent.NewReplier(agent.Options{Runtime: interactionFixtureRuntime(func(_ context.Context, req ac.Request) (ac.Result, error) {
		n := generations.Add(1)
		if n == 2 || n == 3 {
			var original, delivered, supplement bool
			for _, message := range req.Messages {
				original = original || strings.Contains(message.Content, "[绑定原请求]") && strings.Contains(message.Content, "文明6是什么游戏")
				delivered = delivered || message.Role == "assistant" && strings.Contains(message.Content, fmt.Sprintf("这是第 %d 条完整回答", n-1))
				supplement = supplement || strings.Contains(message.Content, "[已绑定补充或更正]") && strings.Contains(message.Content, "能讲讲新手玩法")
			}
			if !original || !delivered || n == 3 && !supplement {
				t.Errorf("generation missing original=%t delivered=%t supplement=%t in round %d", original, delivered, supplement, n)
			}
		}
		if n == 6 || n == 8 {
			for _, m := range req.Messages {
				if strings.Contains(m.Content, "旧任务材料") || strings.Contains(m.Content, "已送达的上一条答复") {
					t.Error("new request inherited the preceding turn's generation context")
				}
			}
			return ac.Result{Text: "我还没有能确认这项个人事实的记录。", Model: "fixture"}, nil
		}
		if n == 5 || n == 7 {
			return ac.Result{Text: "已送达的上一条答复。", Model: "fixture"}, nil
		}
		return ac.Result{Text: fmt.Sprintf("这是第 %d 条完整回答。", n), Model: "fixture"}, nil
	}), Scopes: scopes, Senders: accounts, Recorder: conv, Outbound: ledger, Logger: logger})
	must(err)

	live := cfg.Settings{}
	live.Intent.Enabled, live.AI.Enabled, live.Role.CallNames = true, true, map[int64]string{bot: "Nagi"}
	live.Role.BotName = "Nagi"
	live.Intent.Provider, live.Intent.Model = "systemone", "fixture"
	live.Models = models.Catalog{Initialized: true, Profiles: []models.Profile{
		{ID: "fixture-intent", Usage: "intent", Protocol: "systemone", Model: "fixture", BaseURL: upstream.URL, Version: 1, VerifiedVersion: 1, VerifiedAt: time.Now()},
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
			want = id.ReasonDirectNameCall
		}
		if decision != "reply" || reason != want || status != "sent" || receipt != int64(-101-i) {
			t.Fatalf("turn %d decision=%s reason=%s expected %s", i, decision, reason, want)
		}
	}
	var chainJob, chainTopic int64
	for i, segments := range [][]ob.Segment{
		{ob.Text("Nagi，文明6是什么游戏？")},
		{ob.Text("Nagi，"), ob.At(7221), ob.Text(" 喜欢玩这款游戏，能讲讲新手玩法吗？")},
		{ob.Text("刚才说错了，我问的是科技胜利。")},
	} {
		chainJob, chainTopic = runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, int64(7500+i), segments, 0, hasTurn)
		assertSent(chainJob, i)
	}
	var interactions, turns int
	must(pool.QueryRow(ctx, `SELECT count(DISTINCT interaction_id),count(*) FROM intent_interaction_turns`).Scan(&interactions, &turns))
	if interactions != 1 || turns != 3 || len(wire.actions) != 3 || requests.Load() != 2 {
		t.Fatalf("interactions=%d turns=%d outbound=%d requests=%d", interactions, turns, len(wire.actions), requests.Load())
	}
	_, independentTopic := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7510,
		[]ob.Segment{ob.Text("Nagi，战锤是什么游戏？")}, 0, hasTurn)
	if independentTopic == chainTopic {
		t.Fatal("independent request reused the previous topic")
	}
	assertState := func(want string) {
		t.Helper()
		var state string
		must(pool.QueryRow(ctx, `SELECT t.state FROM intent_interaction_turns t
		  JOIN message_jobs j ON j.incoming_message_id=t.source_message_id WHERE j.id=$1`, chainJob).Scan(&state))
		if state != want {
			t.Fatalf("turn state=%s, want %s", state, want)
		}
	}
	stale, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7511,
		[]ob.Segment{ob.Reply(-103), ob.Text("到这里就够了。")}, chainTopic)
	assertState("open")
	var staleChanges int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM intent_interaction_turns t,
	  LATERAL jsonb_array_elements(t.transitions) e WHERE e->>'JobID'=$1::bigint::text`, stale).Scan(&staleChanges))
	if staleChanges != 0 {
		t.Fatalf("stale decision recorded %d changes", staleChanges)
	}
	closure, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner, 7512,
		[]ob.Segment{ob.Reply(-103), ob.Text("这件事我弄清楚了，不用继续。")}, chainTopic)
	assertState("closed")
	var closureDecision int64
	must(pool.QueryRow(ctx, `SELECT d.id FROM intent_decisions d JOIN intent_decision_snapshots s ON s.decision_id=d.id
	  WHERE d.job_id=$1 AND d.decision='silent' AND d.reason_code=$2
	  AND s.semantic @> '{"group_participation":{"semantic_relation":"closure","evidence_message_ids":[7512,7502,-103]}}'`, closure, id.ReasonTurnClosed).Scan(&closureDecision))
	changes, err := decisions.InteractionChanges(ctx, closureDecision)
	must(err)
	if len(changes) != 1 || changes[0].State != "closed" || changes[0].Reason != "task_completed" || changes[0].OutboundID == "" {
		t.Fatalf("closure ledger = %+v", changes)
	}
	job, _ := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, owner+1, 7513, []ob.Segment{ob.Text("原来如此。")}, 0)
	if hasTurn(job) || requests.Load() != 5 || len(wire.actions) != 4 {
		t.Fatalf("unsupported turn produced a delivery or extra request: job=%d requests=%d deliveries=%d", job, requests.Load(), len(wire.actions))
	}

	for i, scenario := range []struct {
		topic, question string
		path            id.ReplyPath
	}{
		{"金属的热膨胀", "你知道我平时喜欢哪种运动吗？", id.ReplyPathHistory},
		{"木材的纹理", "你还知道我的家乡在哪里吗？", id.ReplyPathOrdinary},
	} {
		sender := owner + 2
		startID := int64(7520 + 2*i)
		_, priorTopic := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, sender, startID,
			[]ob.Segment{ob.Text("Nagi，解释一下" + scenario.topic + "，这是旧任务材料。")}, 0, hasTurn)
		job, topic := runE4WorkerTurn(t, ctx, pool, repo, ingress, worker, bot, group, sender, startID+1,
			[]ob.Segment{ob.Text(scenario.question)}, 0)
		if priorTopic == topic {
			t.Fatal("independent personal question inherited the prior topic")
		}
		var decision, status string
		var snapshot, semantic []byte
		must(pool.QueryRow(ctx, `SELECT d.decision, COALESCE(o.status,''), s.input->'group_participation_freeze', s.semantic->'group_participation'
		  FROM intent_decisions d JOIN intent_decision_snapshots s ON s.decision_id=d.id LEFT JOIN agent_outbound_messages o ON o.job_id=d.job_id
		  WHERE d.job_id=$1`, job).Scan(&decision, &status, &snapshot, &semantic))
		var freeze id.GroupParticipationFreeze
		var participation id.GroupParticipationResult
		must(json.Unmarshal(snapshot, &freeze))
		must(json.Unmarshal(semantic, &participation))
		audit := freeze.Dialogue
		// Independent questions cannot resume superseded tasks.
		// 独立问题不能恢复已被新交谈取代的任务。
		wantCandidates := 1
		if decision != "reply" || status != "sent" || audit == nil || audit.CandidateCount != wantCandidates ||
			audit.DecisionSource != "first" || audit.ReviewStatus != "not_needed" ||
			audit.First == nil || audit.First.Action != "new_to_bot" || audit.First.ReplyPath != id.ReplyPathOrdinary ||
			audit.Final == nil || audit.Final.Action != "new_to_bot" || audit.SemanticRequests != 1 ||
			participation.ReplyPath != scenario.path || audit.Final.ReplyPath != scenario.path || participation.TaskScope != "new_request" ||
			participation.Binding != nil || participation.BoundSourceMessageID != 0 || participation.BoundReplyMessageID != 0 ||
			!slices.Equal(participation.EvidenceMessageIDs, []int64{startID + 1}) {
			t.Fatalf("independent personal question: decision=%s status=%s audit=%+v participation=%+v", decision, status, audit, participation)
		}
	}

	// All three tasks have valid decisions referring to the same outbound receipt.
	// 三条有效决策同时引用同一送达回执。
	type attempt struct {
		task id.Task
		run  string
	}
	var confirmed id.GroupTurnBinding
	var confirmedSourceQQ int64
	must(pool.QueryRow(ctx, `SELECT i.id,i.version,s.id,h.id,s.platform_message_id FROM intent_interactions i
 JOIN intent_interaction_turns t ON t.source_message_id=i.current_source_message_id
 JOIN messages s ON s.id=t.source_message_id JOIN messages h ON h.id=t.reply_message_id
 WHERE i.owner_sender_id=$1 AND h.platform_message_id=-104`, owner).Scan(&confirmed.InteractionID, &confirmed.Version,
		&confirmed.SourceRowID, &confirmed.ReplyRowID, &confirmedSourceQQ))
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
			Input: id.SnapshotInput{DialogueVersion: id.DialogueVersion, Task: task, GroupParticipation: true, GenerationEligible: true, IntentAsked: true},
			Classification: id.Classification{Available: true, GroupParticipation: &id.GroupParticipationResult{
				DialogueVersion: id.DialogueVersion, Status: "complete", Relation: id.GroupRelationContinuation, CandidateBound: true,
				TaskScope: "same_request", Binding: &confirmed, BoundSourceMessageID: confirmedSourceQQ, BoundReplyMessageID: -104, MessageState: "complete",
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
