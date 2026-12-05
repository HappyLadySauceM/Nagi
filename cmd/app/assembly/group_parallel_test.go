//go:build integration

package assembly

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	agent "github.com/HappyLadySauceM/Nagi/internal/agent/application"
	ac "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"

	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	"github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

type groupJobProcessor func(context.Context, conversation.Job) error

func (p groupJobProcessor) Process(ctx context.Context, job conversation.Job) error {
	return p(ctx, job)
}

func TestGroupWorkerDeliversIndependentQuestionDuringSearch(t *testing.T) {
	t.Run("unbound addressed questions", func(t *testing.T) { testGroupConcurrentDelivery(t, false, false, false, true) })
	t.Run("confirmed topics", func(t *testing.T) { testGroupConcurrentDelivery(t, false, false, false, false) })
	t.Run("confirmed quotes", func(t *testing.T) { testGroupConcurrentDelivery(t, true, false, false, false) })
	t.Run("distinct interactions for the same speaker", func(t *testing.T) { testGroupConcurrentDelivery(t, true, true, false, false) })
	t.Run("distinct replies of one round stay ordered", func(t *testing.T) { testGroupConcurrentDelivery(t, true, true, true, false) })
}

func testGroupConcurrentDelivery(t *testing.T, quote, sameSpeaker, sameRound, addressed bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, query, args...)
		must(err)
	}
	repo, err := conversationinfra.NewRepo(pool)
	must(err)
	outbound, err := outboundinfra.NewRepo(pool)
	must(err)
	const botID, groupID, slowSender int64 = 442001, 442002, 442003
	exec(`INSERT INTO bot_accounts (bot_id) VALUES ($1)`, botID)
	exec(`INSERT INTO scope_policies (bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read,message_interval_ms)
 VALUES($1,'group',$2,true,true,true,0)`, botID, groupID)
	newJob := func(sender int64, message string, anchor int64) conversation.IngestResult {
		t.Helper()
		segments := []ob.Segment{{Type: ob.SegText, Data: map[string]string{"text": message}}}
		if anchor != 0 {
			segments = append([]ob.Segment{{Type: ob.SegReply, Data: map[string]string{"id": strconv.FormatInt(anchor, 10)}}}, segments...)
		}
		job, err := repo.Ingest(ctx, conversation.IngestInput{BotID: botID, Kind: conversation.KindGroup, TargetID: groupID,
			SenderID: sender, PlatformMessageID: time.Now().UnixNano(), Text: message, Segments: segments, DirectText: addressed})
		must(err)
		return job
	}
	resolve := func() {
		t.Helper()
		routed, err := repo.RouteNext(ctx)
		must(err)
		if !routed {
			t.Fatal("expected the production router to claim the input")
		}
	}
	anchorsFor := func(sender int64, count int) []int64 {
		t.Helper()
		root := newJob(sender, "历史问题", 0)
		resolve()
		token := dbtest.Claim(t, pool, root.JobID)
		var sentIDs []string
		var platformIDs []int64
		for part := range count {
			reply, err := outbound.Reserve(ctx, domain.ReserveInput{ClaimToken: token, JobID: root.JobID,
				BotID: botID, ConversationID: root.ConversationID, Text: "历史回复"})
			must(err)
			must(outbound.MarkSending(ctx, reply.ID, token))
			platformID := 451000 + root.JobID*10 + int64(part)
			must(outbound.Settle(ctx, reply.ID, application.Outcome{Status: domain.StatusSent, PlatformMessageID: platformID}, token))
			sentIDs = append(sentIDs, reply.ID)
			platformIDs = append(platformIDs, platformID)
		}
		must(repo.CompleteJob(ctx, root.JobID, token))
		exec(`INSERT INTO intent_interactions(id,conversation_id,current_source_message_id,owner_sender_id,state,last_activity_at,hard_deadline)
 SELECT gen_random_uuid(),h.conversation_id,$1,$3,'open',h.created_at,h.created_at+interval '10 minutes'
 FROM messages h WHERE h.outbound_id=$2`, root.MessageID, sentIDs[0], sender)
		exec(`INSERT INTO intent_interaction_turns(source_message_id,root_message_id,reply_message_id,
 interaction_id,policy_instance,policy_version,opened_at,replied_at,expires_at)
 SELECT $1,$1,h.id,i.id,p.send_permit_instance,p.version,h.created_at,h.created_at,h.created_at+interval '90 seconds'
 FROM messages h JOIN scope_policies p ON p.bot_id=h.bot_id AND p.scope_type='group' AND p.scope_id=$3
 JOIN intent_interactions i ON i.current_source_message_id=$1
 WHERE h.outbound_id=$2`, root.MessageID, sentIDs[0], groupID)
		for _, id := range sentIDs[1:] {
			exec(`INSERT INTO intent_interaction_receipts(source_message_id,reply_message_id,replied_at)
 SELECT $1,id,created_at FROM messages WHERE outbound_id=$2`, root.MessageID, id)
		}
		return platformIDs
	}
	bind := func(job conversation.IngestResult) {
		t.Helper()
		exec(`INSERT INTO group_topics (id,conversation_id,version,expires_at)
 VALUES($1,$2,1,now()+interval '1 minute')`, job.JobID, job.ConversationID)
		exec(`UPDATE group_topic_routes SET status='resolved' WHERE id=$1`, job.MessageID)
		exec(`INSERT INTO group_topic_inputs (id,conversation_id,topic_id,version,route_id,action)
 VALUES(gen_random_uuid(),$1,$2,1,$3,'opened')`, job.ConversationID, job.JobID, job.MessageID)
	}
	speakers := [3]int64{slowSender, slowSender + 1, slowSender + 2}
	if sameSpeaker {
		speakers = [3]int64{slowSender, slowSender, slowSender}
	}
	var anchors [3]int64
	if sameRound {
		copy(anchors[:], anchorsFor(slowSender, 2))
	} else if quote {
		for i := range anchors {
			parts := 1
			if sameSpeaker && i == 1 {
				parts = 2
			}
			anchors[i] = anchorsFor(speakers[i], parts)[parts-1]
		}
	}
	input := func(sender int64, text string, anchor int64) conversation.IngestResult {
		t.Helper()
		job := newJob(sender, text, anchor)
		if quote || addressed {
			resolve()
		} else {
			bind(job)
		}
		exec(`INSERT INTO intent_decisions (job_id,provider,decision,reason_code) VALUES($1,'fixture','reply','explicit_mention')`, job.JobID)
		if addressed {
			exec(`INSERT INTO intent_decision_snapshots (decision_id,input)
 SELECT id, '{"IndependentQuestion":true}' FROM intent_decisions WHERE job_id=$1`, job.JobID)
		}
		return job
	}
	slowText, fastText, thirdText := "慢搜索", "简单问题", "另一个独立问题"
	if addressed {
		slowText, fastText, thirdText = "nagi你会吃饭嘛", "nagi 你知道原神吗", "Nagi，介绍一下海王星"
	}
	slow := input(speakers[0], slowText, anchors[0])
	fast := input(speakers[1], fastText, anchors[1])
	if sameRound {
		initial, err := repo.ClaimReadyJobs(ctx, 4)
		must(err)
		if len(initial) != 1 || initial[0].ID != slow.JobID {
			t.Fatalf("initial claim = %+v, want %d", initial, slow.JobID)
		}
		overlap, err := repo.ClaimReadyJobs(ctx, 4)
		must(err)
		if len(overlap) != 0 {
			t.Fatalf("two replies from one round permitted overlap: %+v", overlap)
		}
		must(repo.CompleteJob(ctx, slow.JobID, initial[0].ClaimToken))
		next, err := repo.ClaimReadyJobs(ctx, 4)
		must(err)
		if len(next) != 1 || next[0].ID != fast.JobID {
			t.Fatalf("next claim = %+v, want %d", next, fast.JobID)
		}
		return
	}
	third := input(speakers[2], thirdText, anchors[2])
	slowEntered := make(chan struct{})
	releaseSearch := make(chan struct{}, 1)
	slowSent := make(chan struct{})
	fastSent := make(chan struct{})
	releaseFast := make(chan struct{})
	var replier *agent.Replier
	if addressed {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		scopes, err := buildScope(pool)
		must(err)
		conv, err := buildConversation(pool, logger, false, false)
		must(err)
		wire := &consentWire{}
		wire.client = obapp.NewClientService(wire, time.Second, logger)
		must(wire.client.BindIdentity(ob.BotID(botID)))
		accounts := svc.NewAccounts()
		must(accounts.Add(svc.NewAccountConnection("fixture", botID, wire.client)))
		ledger, err := application.NewCoordinator(outbound)
		must(err)
		replier, err = agent.NewReplier(agent.Options{
			Runtime: interactionFixtureRuntime(func(_ context.Context, req ac.Request) (ac.Result, error) {
				return ac.Result{Text: fmt.Sprintf("独立回复 %d", req.MessageID), Model: "fixture"}, nil
			}), Scopes: scopes, Senders: accounts, Recorder: conv, Outbound: ledger, Logger: logger,
		})
		must(err)
	}
	processor := groupJobProcessor(func(ctx context.Context, job conversation.Job) error {
		switch job.ID {
		case slow.JobID:
			close(slowEntered)
			<-releaseSearch
		case fast.JobID:
			<-slowEntered
		default:
			return fmt.Errorf("unexpected job %d", job.ID)
		}
		if addressed {
			task := intent.Task{JobID: job.ID, BotID: job.BotID, Kind: string(job.Kind), TargetID: job.TargetID,
				ClaimToken: job.ClaimToken, ConversationID: job.ConversationID, ReplyPath: intent.ReplyPathOrdinary,
				IndependentQuestion: true, Segments: job.Message.Segments, Message: intent.Message{
					RowID: job.MessageID, MessageID: job.Message.PlatformMessageID, SenderID: job.Message.SenderID, Text: job.Message.Text,
				}}
			if err := replier.ExecuteReply(ctx, task, nil); err != nil {
				return err
			}
			if err := replier.ExecuteReply(ctx, task, nil); err != nil {
				return err
			}
			if job.ID == fast.JobID {
				close(fastSent)
			} else {
				close(slowSent)
			}
			<-releaseFast
			return nil
		}
		record, err := outbound.Reserve(ctx, domain.ReserveInput{ClaimToken: job.ClaimToken, JobID: job.ID,
			BotID: job.BotID, ConversationID: job.ConversationID, Text: "已回复"})
		if err != nil {
			return err
		}
		if err := outbound.MarkSending(ctx, record.ID, job.ClaimToken); err != nil {
			return err
		}
		if err := outbound.Settle(ctx, record.ID, application.Outcome{Status: domain.StatusSent, PlatformMessageID: job.ID}, job.ClaimToken); err != nil {
			return err
		}
		if job.ID == fast.JobID {
			close(fastSent)
			<-releaseFast
		}
		return nil
	})
	worker, err := conversationinfra.NewWorker(repo, processor, conversationinfra.WorkerOptions{Concurrency: 4, PollInterval: 10 * time.Millisecond},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	must(err)
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() {
		cancel()
		close(releaseFast)
		select {
		case releaseSearch <- struct{}{}:
		default:
		}
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	select {
	case <-fastSent:
	case <-ctx.Done():
		t.Fatal("the independent question did not deliver during the search")
	}

	extra, err := repo.ClaimReadyJobs(ctx, 1)
	must(err)
	if len(extra) != 0 {
		t.Fatalf("group exceeded its two processing slots: %+v", extra)
	}
	var slowState, thirdState string
	var fastHistory int
	must(pool.QueryRow(ctx, `SELECT (SELECT status FROM message_jobs WHERE id=$1), (SELECT status FROM message_jobs WHERE id=$3), count(*)
 FROM agent_outbound_messages o JOIN messages h ON h.outbound_id=o.id AND h.platform_message_id=o.platform_message_id
 WHERE o.job_id=$2 AND o.status='sent' AND h.sent_status='sent'`, slow.JobID, fast.JobID, third.JobID).Scan(&slowState, &thirdState, &fastHistory))
	if slowState != "processing" || thirdState != "pending" || fastHistory != 1 {
		t.Fatalf("slow status=%s, third status=%s, confirmed fast history=%d", slowState, thirdState, fastHistory)
	}
	if addressed {
		releaseSearch <- struct{}{}
		select {
		case <-slowSent:
		case <-ctx.Done():
			t.Fatal("the first question did not deliver after its generation resumed")
		}
		var delivered, correctlyQuoted int
		must(pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE o.payload#>>'{segments,0,type}'='reply'
			AND o.payload#>>'{segments,0,data,id}'=m.platform_message_id::text)
		FROM agent_outbound_messages o JOIN message_jobs j ON j.id=o.job_id JOIN messages m ON m.id=j.incoming_message_id
		WHERE j.id IN ($1,$2) AND o.status='sent'`, slow.JobID, fast.JobID).Scan(&delivered, &correctlyQuoted))
		if delivered != 2 || correctlyQuoted != 2 {
			t.Fatalf("delivered=%d correctly quoted=%d, want one reply per triggering message", delivered, correctlyQuoted)
		}
	}
}

func TestGroupWorkerSerializesUnconfirmedOrConflictingQuestions(t *testing.T) {
	for _, scenario := range []string{"unconfirmed", "same speaker", "same topic", "same anchor", "same addressed speaker", "quote earlier speaker"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			pool := isolatedE4WorkerPool(t, ctx)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			exec := func(query string, args ...any) {
				t.Helper()
				_, err := pool.Exec(ctx, query, args...)
				must(err)
			}
			repo, err := conversationinfra.NewRepo(pool)
			must(err)
			const bot, group, sender int64 = 443001, 443002, 443003
			ingest := func(id, speaker int64) conversation.IngestResult {
				t.Helper()
				input := conversation.IngestInput{BotID: bot, Kind: conversation.KindGroup, TargetID: group,
					SenderID: speaker, PlatformMessageID: id, Text: "合成群问题", DirectText: scenario == "same addressed speaker"}
				if scenario == "quote earlier speaker" && id == 602 {
					input.Segments = []ob.Segment{ob.Reply(601)}
				}
				if scenario == "same anchor" {
					input.Segments = []ob.Segment{{Type: ob.SegReply, Data: map[string]string{"id": "501"}}}
				}
				result, err := repo.Ingest(ctx, input)
				must(err)
				return result
			}
			first := ingest(601, sender)
			secondSender := sender + 1
			if scenario == "same speaker" || scenario == "same addressed speaker" {
				secondSender = sender
			}
			second := ingest(602, secondSender)
			if scenario != "unconfirmed" && scenario != "same addressed speaker" {
				for i, result := range []conversation.IngestResult{first, second} {
					topic, version := result.JobID, 1
					if scenario == "same topic" {
						topic, version = first.JobID, i+1
					}
					exec(`INSERT INTO group_topics(id,conversation_id,version,expires_at)
 VALUES ($1,$2,$3,now()+interval '1 minute') ON CONFLICT(id) DO UPDATE SET version=$3`, topic, result.ConversationID, version)
					exec(`UPDATE group_topic_routes SET status='resolved' WHERE id=$1`, result.MessageID)
					exec(`INSERT INTO group_topic_inputs(id,conversation_id,topic_id,version,route_id,action)
 VALUES(gen_random_uuid(),$1,$2,$3,$4,'opened')`, result.ConversationID, topic, version, result.MessageID)
				}
			}
			initial, err := repo.ClaimReadyJobs(ctx, 4)
			must(err)
			if len(initial) != 1 || initial[0].ID != first.JobID {
				t.Fatalf("initial claim = %+v, want %d", initial, first.JobID)
			}
			whileBusy, err := repo.ClaimReadyJobs(ctx, 4)
			must(err)
			if len(whileBusy) != 0 {
				t.Fatalf("conflicting job claimed while first was active: %+v", whileBusy)
			}
			must(repo.CompleteJob(ctx, first.JobID, initial[0].ClaimToken))
			next, err := repo.ClaimReadyJobs(ctx, 4)
			must(err)
			if len(next) != 1 || next[0].ID != second.JobID {
				t.Fatalf("next claim = %+v, want %d", next, second.JobID)
			}
		})
	}
}

func TestDirectGroupTextNeedsSemanticEvidenceToSendAhead(t *testing.T) {
	ctx := t.Context()
	pool := isolatedE4WorkerPool(t, ctx)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	repo, err := conversationinfra.NewRepo(pool)
	must(err)
	outbound, err := outboundinfra.NewRepo(pool)
	must(err)
	const bot, group int64 = 443004, 443005
	_, err = pool.Exec(ctx, `INSERT INTO bot_accounts (bot_id) VALUES ($1)`, bot)
	must(err)
	_, err = pool.Exec(ctx, `INSERT INTO scope_policies (bot_id,scope_type,scope_id,enabled,store_messages,message_interval_ms)
		VALUES($1,'group',$2,true,true,0)`, bot, group)
	must(err)
	for i, body := range []string{"Nagi，介绍一下最近的更新", "Nagi，解释他刚才那条"} {
		_, err := repo.Ingest(ctx, conversation.IngestInput{BotID: bot, Kind: conversation.KindGroup, TargetID: group,
			SenderID: bot + int64(i) + 10, PlatformMessageID: int64(i + 1), Text: body, DirectText: true, Segments: []ob.Segment{ob.Text(body)}})
		must(err)
	}
	earlier, err := repo.ClaimReadyJobs(ctx, 1)
	must(err)
	later, err := repo.ClaimReadyJobs(ctx, 1)
	must(err)
	if len(earlier) != 1 || len(later) != 1 {
		t.Fatalf("expected both messages to enter classification, got %d and %d claims", len(earlier), len(later))
	}
	record, err := outbound.Reserve(ctx, domain.ReserveInput{ClaimToken: later[0].ClaimToken, JobID: later[0].ID,
		BotID: bot, ConversationID: later[0].ConversationID, Text: "上下文相关回复"})
	must(err)
	var gate *domain.GateError
	if err := outbound.MarkSending(ctx, record.ID, later[0].ClaimToken); !errors.As(err, &gate) || gate.Reason != domain.GatePending || !gate.HandedOff {
		t.Fatalf("unconfirmed order did not hand off delivery: %v", err)
	}
	must(repo.CompleteJob(ctx, earlier[0].ID, earlier[0].ClaimToken))
	sent := 0
	worked, err := outbound.ResumeNext(ctx, func(_ context.Context, next domain.Record) (int64, error) {
		sent++
		if next.ID != record.ID {
			t.Errorf("resumed slot %s, want %s", next.ID, record.ID)
		}
		return 345, nil
	})
	must(err)
	if !worked || sent != 1 {
		t.Fatalf("worked=%t sent=%d, want one resumed delivery", worked, sent)
	}
}
