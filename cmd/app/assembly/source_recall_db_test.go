//go:build integration

package assembly

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestGroupSourceRecallFromOneBot(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	wait := func(label string, condition func() bool) {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for !condition() {
			select {
			case <-ticker.C:
			case <-timer.C:
				t.Fatalf("waiting for %s", label)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	const bot = 6771
	const group, otherGroup, sender, peer, admin = int64(6772), int64(6773), int64(6774), int64(6775), int64(6776)
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, q, args...)
		must(err)
	}
	exec(`INSERT INTO bot_accounts(bot_id) VALUES($1)`, bot)
	scopes, err := scopeinfra.NewRepo(pool)
	must(err)
	for _, target := range []int64{group, otherGroup} {
		p := scope.Default(scope.ScopeGroup, target)
		p.Enabled, p.StoreMessages, p.AllowHistoryRead, p.ReplyMode = true, true, true, scope.ModeIntentBased
		p.MessageIntervalMS = 0
		must(scopes.Upsert(ctx, bot, p))
	}

	connections := make(chan *websocket.Conn, 1)
	upgrader := websocket.Upgrader{}
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wire, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer wire.Close()
		select {
		case connections <- wire:
		case <-r.Context().Done():
			return
		}
		for {
			if _, _, err = wire.ReadMessage(); err != nil {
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
	start := func() (*websocket.Conn, func()) {
		t.Helper()
		run, stop := context.WithCancel(ctx)
		rt, err := Assemble(run, cfg, logger, pool)
		if err != nil {
			stop()
			t.Fatal(err)
		}
		account := rt.Accounts[0]
		must(account.Client.BindIdentity(bot))
		var group sync.WaitGroup
		group.Go(func() { account.Transport.Run(run) })
		group.Go(func() { _ = account.Dispatcher.Run(run) })
		var stopOnce sync.Once
		closeAll := func() {
			stopOnce.Do(func() { stop(); _ = account.Transport.Close(); _ = account.Client.Close(); group.Wait() })
		}
		t.Cleanup(closeAll)
		select {
		case wire := <-connections:
			return wire, closeAll
		case <-run.Done():
			t.Fatal(run.Err())
			return nil, nil
		}
	}
	wire, restart := start()
	defer func() { restart() }()
	sendFrame := func(frame map[string]any) {
		t.Helper()
		frame["self_id"], frame["time"] = bot, time.Now().Unix()
		must(wire.SetWriteDeadline(time.Now().Add(2 * time.Second)))
		must(wire.WriteJSON(frame))
	}
	type source struct {
		row, job, platform, owner, group int64
		conversation                     string
	}
	ingest := func(target, owner, platform int64, message string) source {
		t.Helper()
		sendFrame(map[string]any{"post_type": "message", "message_type": "group", "group_id": target, "user_id": owner, "message_id": platform, "message": message})
		s := source{platform: platform, owner: owner, group: target}
		wait("source ingress", func() bool {
			err := pool.QueryRow(ctx, `SELECT m.id,j.id,c.id FROM conversations c JOIN messages m ON m.conversation_id=c.id
 JOIN message_jobs j ON j.incoming_message_id=m.id WHERE c.bot_id=$1 AND c.kind='group' AND c.target_id=$2
 AND m.platform_message_id=$3 AND m.direction='incoming'`, bot, target, platform).Scan(&s.row, &s.job, &s.conversation)
			return err == nil
		})
		return s
	}
	recall := func(target, owner, operator, platform int64) {
		t.Helper()
		sendFrame(map[string]any{"post_type": "notice", "notice_type": "group_recall", "group_id": target,
			"user_id": owner, "operator_id": operator, "message_id": platform})
		wait("durable recall", func() bool {
			var storedOperator int64
			err := pool.QueryRow(ctx, `SELECT operator_id FROM group_source_recalls
 WHERE bot_id=$1 AND group_id=$2 AND platform_message_id=$3 AND sender_id=$4`, bot, target, platform, owner).Scan(&storedOperator)
			return err == nil && storedOperator == operator
		})
	}
	assertJob := func(s source, want string) {
		t.Helper()
		var got string
		must(pool.QueryRow(ctx, `SELECT status FROM message_jobs WHERE id=$1`, s.job).Scan(&got))
		if got != want {
			t.Fatalf("job %d status=%s want=%s", s.job, got, want)
		}
	}

	recall(group, sender, admin, -101)
	restart()
	wire, restart = start()
	early := ingest(group, sender, -101, "先撤回的消息")
	sibling := ingest(otherGroup, peer, -101, "别群同编号")
	assertJob(early, "cancelled")
	assertJob(sibling, "pending")
	jobs, err := conversationinfra.NewRepo(pool)
	must(err)
	claimed, err := jobs.ClaimReadyJobs(ctx, 10)
	must(err)
	if len(claimed) != 1 || claimed[0].ID != sibling.job {
		t.Fatalf("wrong claim after restart: %+v", claimed)
	}
	must(jobs.CompleteJob(ctx, sibling.job, claimed[0].ClaimToken))

	journal, err := intentinfra.NewDecisionsRepo(pool)
	must(err)
	book, err := outboundinfra.NewRepo(pool)
	must(err)
	book.SetInteractionLifecycle(journal.CheckInteractionDelivery, func(ctx context.Context, id string) {
		if _, err := journal.ProjectConfirmedInteraction(ctx, id); err != nil {
			t.Error(err)
		}
	})
	beginReply := func(s source) (intent.Task, outbound.Record) {
		t.Helper()
		task := intent.Task{Kind: "group", JobID: s.job, ClaimToken: dbtest.Claim(t, pool, s.job), BotID: bot, TargetID: s.group,
			ConversationID: s.conversation, Message: intent.Message{RowID: s.row, MessageID: s.platform, SenderID: s.owner}}
		runID, created, err := journal.StartDecisionRun(ctx, task)
		must(err)
		if !created {
			t.Fatal("decision run missing")
		}
		snapshot := &intent.DecisionSnapshot{Version: intent.SnapshotVersion, RunID: runID, Input: intent.SnapshotInput{Task: task, GenerationEligible: true}}
		must(journal.RecordDecisionRun(ctx, s.job, intent.FinalDecision{RunID: runID, Decision: intent.DecisionReply, ReasonCode: intent.ReasonExplicitMention, Snapshot: snapshot}, task.ClaimToken))
		started, err := journal.BeginDecisionReply(ctx, task, runID)
		must(err)
		if !started {
			t.Fatal("reply not started")
		}
		record, err := book.Reserve(ctx, outbound.ReserveInput{BotID: bot, JobID: s.job, ClaimToken: task.ClaimToken,
			ConversationID: s.conversation, ToolCallID: "final", Text: "群聊回复", Limits: outbound.Limits{MaxMessages: 3, MaxCharsPerMessage: 100, MaxTotalChars: 300}})
		must(err)
		return task, record
	}
	sent := func(s source, platform int64) (intent.Task, outbound.Record) {
		t.Helper()
		task, record := beginReply(s)
		must(book.MarkSending(ctx, record.ID, task.ClaimToken))
		must(book.Settle(ctx, record.ID, outboundapp.Outcome{Status: outbound.StatusSent, PlatformMessageID: platform}, task.ClaimToken))
		must(jobs.CompleteJob(ctx, s.job, task.ClaimToken))
		return task, record
	}
	state := func(s source, want string) {
		t.Helper()
		var got string
		must(pool.QueryRow(ctx, `SELECT state FROM intent_interaction_turns WHERE source_message_id=$1`, s.row).Scan(&got))
		if got != want {
			t.Fatalf("turn %d state=%s want=%s", s.row, got, want)
		}
	}
	root := ingest(group, sender, -102, "[CQ:at,qq=6771] 问题")
	sent(root, 102)
	state(root, "open")
	current := ingest(group, sender, -103, "[CQ:reply,id=102] 补问")
	sent(current, 103)
	state(root, "consumed")
	state(current, "open")
	recall(group, sender, admin, root.platform)
	state(root, "consumed")
	state(current, "open")
	other := ingest(group, peer, -104, "[CQ:at,qq=6771] 另一位发言者的问题")
	sent(other, 104)
	state(other, "open")

	waiting := ingest(group, sender, -105, "我还有一个问题")
	waits, err := intentinfra.NewRequestsRepo(pool)
	must(err)
	waitingRecord, found, err := waits.CreateRequest(ctx, intent.RequestRecord{OriginJobID: waiting.job, BotID: bot,
		ConversationID: waiting.conversation, OriginSenderID: sender, Kind: "group", ScopeID: group, ThreadKey: "test-wait",
		MergedMessageIDs: []int64{waiting.row}, ReasonCode: string(intent.WaitCollectFragments)}, time.Now().Add(time.Minute))
	must(err)
	if !found {
		t.Fatal("wait not created")
	}
	material := ingest(group, sender, -110, "补充等待中的问题")
	must(waits.MergeMessage(ctx, waitingRecord.ID, material.row, time.Now().Add(time.Minute)))
	recall(group, sender, admin, material.platform)
	recall(group, sender, admin, material.platform)
	assertJob(material, "cancelled")
	waitingRecord, found, err = waits.OriginRequest(ctx, waiting.job)
	must(err)
	if !found || waitingRecord.State != intent.RequestStateCancelled || waitingRecord.ReasonCode != intent.RequestReasonRecalled {
		t.Fatalf("wait after recall=%+v found=%t", waitingRecord, found)
	}
	assertJob(waiting, "cancelled")

	boundWait := ingest(group, sender, -111, "当前回合尚未发完的问题")
	unrelatedWait := ingest(group, sender, -112, "同一人另一个问题")
	createBoundWait := func(s source, thread string, receipt int) {
		t.Helper()
		_, found, err := waits.CreateRequest(ctx, intent.RequestRecord{OriginJobID: s.job, BotID: bot,
			ConversationID: s.conversation, OriginSenderID: sender, Kind: "group", ScopeID: group, ThreadKey: thread,
			MergedMessageIDs: []int64{s.row}, Scores: map[string]int{"participation_wait_reply_id": receipt},
			ReasonCode: string(intent.WaitCollectFragments)}, time.Now().Add(time.Minute))
		must(err)
		if !found {
			t.Fatal("bound wait not created")
		}
	}
	createBoundWait(boundWait, "bound-to-current", 103)
	createBoundWait(unrelatedWait, "unrelated-current", 777)

	continuing := ingest(group, sender, -106, "[CQ:reply,id=103] 正准备回复")
	claim, prepared := beginReply(continuing)
	state(current, "claimed")
	recall(group, sender, admin, current.platform)
	recall(group, sender, admin, current.platform)
	state(current, "closed")
	state(other, "open")
	foundBound, found, err := waits.OriginRequest(ctx, boundWait.job)
	must(err)
	if !found || foundBound.State != intent.RequestStateCancelled || foundBound.ReasonCode != intent.RequestReasonRecalled {
		t.Fatalf("receipt-bound wait=%+v found=%t", foundBound, found)
	}
	foundUnrelated, found, err := waits.OriginRequest(ctx, unrelatedWait.job)
	must(err)
	if !found || foundUnrelated.State != intent.RequestStateOpen {
		t.Fatalf("unrelated wait=%+v found=%t", foundUnrelated, found)
	}
	must(waits.FinishRequest(ctx, foundUnrelated.ID, intent.RequestStateDone, intent.RequestReasonReply))
	must(jobs.CompleteJob(ctx, unrelatedWait.job, dbtest.Claim(t, pool, unrelatedWait.job)))
	var gate *outbound.GateError
	if err := book.MarkSending(ctx, prepared.ID, claim.ClaimToken); !errors.As(err, &gate) || gate.Reason != "source_recalled" {
		t.Fatalf("prepared send passed or wrong reason: %v", err)
	}
	must(jobs.CompleteJob(ctx, continuing.job, claim.ClaimToken))
	assertJob(continuing, "cancelled")
	var decisionID int64
	must(pool.QueryRow(ctx, `SELECT max(id) FROM intent_decisions WHERE job_id=$1`, current.job).Scan(&decisionID))
	changes, err := journal.InteractionChanges(ctx, decisionID)
	must(err)
	closed := 0
	for _, change := range changes {
		if change.Reason == "source_recalled" && change.OwnerSenderID == sender && change.OperatorID == admin {
			closed++
		}
	}
	if closed != 1 {
		t.Fatalf("recall audit changes=%+v", changes)
	}

	alreadySending := ingest(otherGroup, peer, -109, "[CQ:at,qq=6771] 已跨过发送门禁")
	activeTask, dispatched := beginReply(alreadySending)
	entered, release := make(chan struct{}), make(chan struct{})
	delivered := make(chan error, 1)
	go func() {
		_, err := outboundapp.Deliver(ctx, book, dispatched.ID, func(ctx context.Context) (int64, error) {
			close(entered)
			select {
			case <-release:
				return 109, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}, activeTask.ClaimToken)
		delivered <- err
	}()
	select {
	case <-entered:
	case err := <-delivered:
		t.Fatalf("outbound did not cross the gate: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	recall(otherGroup, peer, admin, alreadySending.platform)
	close(release)
	select {
	case err := <-delivered:
		must(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	must(jobs.CompleteJob(ctx, alreadySending.job, activeTask.ClaimToken))
	assertJob(alreadySending, "done")
	var sentCount int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM agent_outbound_messages
 WHERE job_id=$1 AND status='sent' AND platform_message_id=109`, alreadySending.job).Scan(&sentCount))
	if sentCount != 1 {
		t.Fatalf("in-flight receipt count=%d", sentCount)
	}

	inFlight := ingest(group, sender, -107, "[CQ:at,qq=6771] 在途发送")
	flight, sending := beginReply(inFlight)
	must(book.MarkSending(ctx, sending.ID, flight.ClaimToken))
	recall(group, sender, admin, inFlight.platform)
	must(book.RememberReceipt(ctx, sending.ID, 107, time.Now(), flight.ClaimToken))
	exec(`UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, inFlight.job)
	restart()
	wire, restart = start()
	freshJobs, err := conversationinfra.NewRepo(pool)
	must(err)
	freshJournal, err := intentinfra.NewDecisionsRepo(pool)
	must(err)
	must(freshJobs.RecoverStaleJobs(ctx))
	must(freshJournal.RecoverInteractions(ctx))
	var receipt int64
	var status string
	must(pool.QueryRow(ctx, `SELECT status,platform_message_id FROM agent_outbound_messages WHERE id=$1`, sending.ID).Scan(&status, &receipt))
	if status != "sent" || receipt != 107 {
		t.Fatalf("recovered receipt=%s/%d", status, receipt)
	}
	check := ingest(group, sender, -108, "[CQ:reply,id=107] 看看是否复活")
	active, err := freshJournal.ActiveInteractions(ctx, intentcontracts.InteractionQuery{BotID: bot, GroupID: group,
		ConversationID: check.conversation, OwnerSenderID: sender, CurrentMessageRowID: check.row})
	must(err)
	if len(active) != 0 {
		t.Fatalf("recovered receipt resurrected the source: %+v", active)
	}
	claimed, err = freshJobs.ClaimReadyJobs(ctx, 10)
	must(err)
	if len(claimed) != 1 || claimed[0].ID != check.job {
		t.Fatalf("recovered job was selected again: %+v", claimed)
	}
	followup := intent.Task{Kind: "group", JobID: check.job, ClaimToken: claimed[0].ClaimToken, BotID: bot, TargetID: group,
		ConversationID: check.conversation, Message: intent.Message{RowID: check.row, MessageID: check.platform, SenderID: sender}}
	runID, _, err := freshJournal.StartDecisionRun(ctx, followup)
	must(err)
	must(freshJournal.RecordDecisionRun(ctx, check.job,
		intent.FinalDecision{RunID: runID, Decision: intent.DecisionReply, ReasonCode: intent.ReasonExplicitMention,
			Snapshot: &intent.DecisionSnapshot{Version: intent.SnapshotVersion, RunID: runID, Input: intent.SnapshotInput{Task: followup, GenerationEligible: true}}},
		followup.ClaimToken))
	if started, err := freshJournal.BeginDecisionReply(ctx, followup, runID); err != nil || started {
		t.Fatalf("late receipt authorized a new continuation: %t / %v", started, err)
	}
}
