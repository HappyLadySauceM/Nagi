//go:build integration

package infrastructure

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	auditdomain "github.com/HappyLadySauceM/Nagi/internal/audit/domain"
	auditinfra "github.com/HappyLadySauceM/Nagi/internal/audit/infrastructure"
	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentapp "github.com/HappyLadySauceM/Nagi/internal/intent/application"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestLiveRecoveryUsesDurableFacts(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Open(t)
	r, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, window, status, code   string
		replyStarted, interruptFirst bool
		replayRetired                bool
		wantReply                    bool
	}{
		{name: "before-registration", window: "unregistered", status: "pending", code: "lease_expired"},
		{name: "before-semantic-boundary", window: "registered", status: "pending", code: "lease_expired"},
		{name: "start-committed", window: "started", status: "failed", code: "semantic_result_unknown"},
		{name: "interrupted-before-job-recovery", window: "started", status: "failed", code: "semantic_result_unknown", interruptFirst: true},
		{name: "branch-only", window: "branch", status: "failed", code: "semantic_result_unknown"},
		{name: "result-durable", window: "result", status: "pending", code: "decision_resume", interruptFirst: true, wantReply: true},
		{name: "decision-durable", window: "completed", status: "pending", code: "decision_resume", wantReply: true},
		{name: "decision-durable-but-replay-retired", window: "completed", status: "pending", code: "decision_resume", replayRetired: true, wantReply: true},
		{name: "reply-already-started", window: "completed", status: "pending", code: "decision_resume", replyStarted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job, bot, conv := seedJob(t, pool)
			task := domain.Task{JobID: job, BotID: bot, ConversationID: conv, ClaimToken: dbtest.Claim(t, pool, job)}
			var run string
			var previousID int64
			if tc.window != "unregistered" {
				id, created, err := r.StartDecisionRun(ctx, task)
				if err != nil || !created {
					t.Fatalf("start %q %v %v", id, created, err)
				}
				run = id
			}
			if tc.window != "unregistered" && tc.window != "registered" {
				if err := r.AppendDecisionStep(ctx, task, run, 4, "semantic_started", contracts.LiveDecisionFacts{}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.window == "branch" || tc.window == "result" || tc.window == "completed" {
				facts := contracts.LiveDecisionFacts{Branch: "accepted", LatencyMS: 13}
				if err := r.AppendDecisionStep(ctx, task, run, 5, "semantic", facts); err != nil {
					t.Fatal(err)
				}
			}
			if tc.window == "result" || tc.window == "completed" {
				decision := domain.FinalDecision{RunID: run, Decision: domain.DecisionReply, ReasonCode: "explicit_mention", Snapshot: &domain.DecisionSnapshot{Version: domain.SnapshotVersion, FlowVersion: domain.FlowVersion, RunID: run, Input: domain.SnapshotInput{Task: task, IntentAsked: true, GenerationEligible: true}}, Steps: []domain.Step{
					{Index: 0, Phase: domain.StepRules, NodeID: domain.NodeRules, NodeVersion: 1, Status: domain.NodeStatusExecuted},
				}}
				if err := r.SaveDecisionRecovery(ctx, task, decision); err != nil {
					t.Fatal(err)
				}
				if tc.window == "completed" {
					if err := r.RecordDecisionRun(ctx, job, decision, task.ClaimToken); err != nil {
						t.Fatal(err)
					}
					if err := pool.QueryRow(ctx, `SELECT decision_id FROM intent_decision_runs WHERE id=$1`, run).Scan(&previousID); err != nil {
						t.Fatal(err)
					}
					if tc.replayRetired {
						if _, err := pool.Exec(ctx, `UPDATE intent_decision_snapshots SET missing_fields='["retired_intent_policy"]' WHERE decision_id=$1`, previousID); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			if tc.replyStarted {
				if opened, err := r.BeginDecisionReply(ctx, task, run); err != nil || !opened {
					t.Fatalf("original reply boundary %v %v", opened, err)
				}
			}
			if _, err := pool.Exec(ctx, `UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, job); err != nil {
				t.Fatal(err)
			}
			if tc.interruptFirst {
				if err := r.InterruptExpiredDecisionRuns(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if err := jobs.RecoverStaleJobs(ctx, conversation.RecoveryPolicy{MaxAttempts: 5}); err != nil {
				t.Fatal(err)
			}
			if err := r.InterruptExpiredDecisionRuns(ctx); err != nil {
				t.Fatal(err)
			}
			var status, code string
			if err := pool.QueryRow(ctx, `SELECT status,last_error_code FROM message_jobs WHERE id=$1`, job).Scan(&status, &code); err != nil || status != tc.status || code != tc.code {
				t.Fatalf("job %d recovery %q %q %v", job, status, code, err)
			}
			if tc.status == "failed" {
				var state, reason string
				if err := pool.QueryRow(ctx, `SELECT r.state,e.data->>'ReasonCode' FROM intent_decision_runs r JOIN intent_run_events e ON e.run_id=r.id AND e.kind='end' WHERE r.id=$1`, run).Scan(&state, &reason); err != nil || state != "interrupted" || reason != tc.code {
					t.Fatalf("run %s end %q %q %v", run, state, reason, err)
				}
				t.Logf("job=%d original_run=%s original_claim=%s status=%s reason=%s", job, run, task.ClaimToken, state, reason)
				return
			}
			claimed, err := jobs.ClaimReadyJobs(ctx, 100)
			if err != nil {
				t.Fatal(err)
			}
			resumed := task
			resumed.ClaimToken = ""
			for _, item := range claimed {
				if item.ID == job {
					resumed.ClaimToken = item.ClaimToken
				}
			}
			if resumed.ClaimToken == "" || resumed.ClaimToken == task.ClaimToken {
				t.Fatalf("expected new claim for job %d", job)
			}
			defer func() {
				if err := jobs.CompleteJob(ctx, job, resumed.ClaimToken); err != nil {
					t.Error(err)
				}
			}()
			if run != "" {
				if err := r.AppendDecisionStep(ctx, task, run, 6, "cooldown_resolved", contracts.LiveDecisionFacts{}); err == nil {
					t.Fatal("old claim appended a decision step")
				}
			}
			decision, ok, err := r.LoadDecisionRecovery(ctx, resumed)
			if tc.replyStarted {
				if !ok || !errors.Is(err, contracts.ErrReplyResultUnknown) {
					t.Fatalf("started reply recovery %v %v", ok, err)
				}
				return
			}
			if err != nil || ok != (tc.code == "decision_resume") {
				t.Fatalf("load recovery %v %v", ok, err)
			}
			if !ok {
				newRun, owned, err := r.StartDecisionRun(ctx, resumed)
				if err != nil || !owned || newRun == run {
					t.Fatalf("new run %s %v %v", newRun, owned, err)
				}
				t.Logf("job=%d original_run=%s original_claim=%s new_run=%s new_claim=%s", job, run, task.ClaimToken, newRun, resumed.ClaimToken)
				return
			}
			if decision.RunID != run || decision.Decision != domain.DecisionReply {
				t.Fatalf("unexpected recovered decision %+v", decision)
			}
			var decisionID int64
			var count, ends int
			if err := pool.QueryRow(ctx, `SELECT r.decision_id,(SELECT count(*) FROM intent_decisions WHERE job_id=r.job_id),(SELECT count(*) FROM intent_run_events WHERE run_id=r.id AND kind='end') FROM intent_decision_runs r WHERE r.id=$1`, run).Scan(&decisionID, &count, &ends); err != nil || decisionID <= 0 || count != 1 || ends != 1 || (previousID != 0 && previousID != decisionID) {
				t.Fatalf("decision identity %d %d %d %v", decisionID, count, ends, err)
			}
			if opened, err := r.BeginDecisionReply(ctx, resumed, run); err != nil || opened != tc.wantReply {
				t.Fatalf("resumed reply boundary %v %v", opened, err)
			}
			if opened, err := r.BeginDecisionReply(ctx, resumed, run); err != nil || opened {
				t.Fatalf("repeated reply boundary %v %v", opened, err)
			}
			t.Logf("job=%d original_run=%s original_claim=%s new_claim=%s decision=%d previous_decision=%d reply_opened=%v", job, run, task.ClaimToken, resumed.ClaimToken, decisionID, previousID, tc.wantReply)
		})
	}
}

type recoveryProcessor func(context.Context, conversation.Job) error

func (f recoveryProcessor) Process(ctx context.Context, job conversation.Job) error {
	return f(ctx, job)
}

type recoveryExecutor func(context.Context, domain.Task, []domain.Message) error

func (f recoveryExecutor) ExecuteReply(ctx context.Context, task domain.Task, history []domain.Message) error {
	return f(ctx, task, history)
}

func TestWorkerFinalizesInterruptedReply(t *testing.T) {
	pool := dbtest.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := conversationinfra.NewRepo(pool)
	must(err)
	journal, err := NewDecisionsRepo(pool)
	must(err)
	audit, err := auditinfra.NewAIRecorder(pool)
	must(err)
	ledger, err := outboundinfra.NewRepo(pool)
	must(err)
	scopeRepo, err := scopeinfra.NewRepo(pool)
	must(err)
	scopes, err := scopeapp.NewService(scopeRepo)
	must(err)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range []struct {
		name, before, status, code, delivery string
		wantCalls                            int32
	}{
		{name: "started without evidence", before: "started", status: "failed", code: contracts.ReplyResultUnknownCode},
		{name: "generation alone does not prove completion", before: "generated", status: "failed", code: contracts.ReplyResultUnknownCode},
		{name: "worker completed before job finalization", before: "audited", status: "done", code: "decision_resume"},
		{name: "completion audit belongs to another attempt", before: "audit-mismatch", status: "failed", code: contracts.ReplyResultUnknownCode},
		{name: "cross-target send cannot prove source completion", before: "cross-target", status: "failed", code: "partial", delivery: "sent"},
		{name: "authorization revoked before start", before: "denied", status: "done", code: "decision_resume"},
		{name: "unstarted reply delivers normally", status: "done", code: "decision_resume", delivery: "sent", wantCalls: 1},
		{name: "completed send is preserved", before: "sent", status: "failed", code: "partial", delivery: "sent"},
		{name: "in-flight send freezes", before: "sending", status: "failed", code: "partial", delivery: "unknown"},
		{name: "unknown send stays frozen", before: "unknown", status: "failed", code: "partial", delivery: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			platform, bot := time.Now().UnixNano(), int64(992002)
			peer := platform % 1_000_000_000
			inserted, err := jobs.Ingest(ctx, conversation.IngestInput{Kind: conversation.KindPrivate, BotID: bot, TargetID: peer,
				SenderID: peer, PlatformMessageID: platform, Text: "恢复前待处理的私聊"})
			must(err)
			job, conv := inserted.JobID, inserted.ConversationID
			task := domain.Task{JobID: job, BotID: bot, ConversationID: conv, Kind: "private", ClaimToken: dbtest.Claim(t, pool, job),
				TargetID: peer, Message: domain.Message{RowID: inserted.MessageID, MessageID: platform, SenderID: peer}}
			mustExec := func(query string, args ...any) {
				t.Helper()
				_, err := pool.Exec(ctx, query, args...)
				must(err)
			}
			mustExec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read,reply_mode) VALUES($1,'private',$2,$3,true,true,'intent_based')`, bot, task.TargetID, tc.before != "denied")
			run, owned, err := journal.StartDecisionRun(ctx, task)
			if err != nil || !owned {
				t.Fatalf("start decision: %v, %v", owned, err)
			}
			decision := domain.FinalDecision{RunID: run, Decision: domain.DecisionReply, ReasonCode: "explicit_mention",
				Snapshot: &domain.DecisionSnapshot{Version: domain.SnapshotVersion, FlowVersion: domain.FlowVersion, RunID: run,
					Input: domain.SnapshotInput{DialogueVersion: domain.DialogueVersion, Task: task, GenerationEligible: true}},
			}
			must(journal.RecordDecisionRun(ctx, job, decision, task.ClaimToken))
			var calls, sends atomic.Int32
			deliver := func(ctx context.Context, task domain.Task, status string) error {
				input := outbound.ReserveInput{JobID: job, ClaimToken: task.ClaimToken, BotID: bot, ConversationID: conv, Text: "answer", ToolCallID: "final"}
				if tc.before == "cross-target" {
					input.TargetKind, input.TargetID, input.ToolCallID = "group", task.TargetID, "explicit:fixture"
				}
				slot, err := ledger.Reserve(ctx, input)
				if err != nil {
					return err
				}
				if err := ledger.MarkSending(ctx, slot.ID, task.ClaimToken); err != nil {
					return err
				}
				sends.Add(1)
				if status == "sending" {
					return nil
				}
				var id int64
				if status == "sent" {
					id = job
				}
				return ledger.Settle(ctx, slot.ID, outboundapp.Outcome{Status: outbound.Status(status), PlatformMessageID: id}, task.ClaimToken)
			}
			switch tc.before {
			case "started", "generated", "audited", "audit-mismatch", "cross-target", "sent", "sending", "unknown":
				opened, err := journal.BeginDecisionReply(ctx, task, run)
				if err != nil || !opened {
					t.Fatalf("original reply opened=%v err=%v", opened, err)
				}
			}
			switch tc.before {
			case "sent", "sending", "unknown":
				must(deliver(ctx, task, tc.before))
			case "cross-target":
				must(deliver(ctx, task, "sent"))
				mustExec(`UPDATE message_jobs SET last_error_code='decision_resume' WHERE id=$1`, job)
				if _, found, err := journal.LoadDecisionRecovery(ctx, task); !found || !errors.Is(err, contracts.ErrReplyResultUnknown) {
					t.Fatalf("cross-target delivery was accepted: found=%v err=%v", found, err)
				}
			}
			if tc.before == "generated" || tc.before == "audited" || tc.before == "audit-mismatch" {
				auditClaim := task.ClaimToken
				if tc.before == "audit-mismatch" {
					auditClaim = "00000000-0000-0000-0000-000000000001"
				}
				a, err := audit.StartRun(ctx, auditdomain.AIRun{OperationID: fmt.Sprintf("job:%d:claim:%s", job, auditClaim), JobID: job, BotID: bot, ConversationID: conv})
				must(err)
				w, err := audit.RecordEvent(ctx, auditdomain.AIEvent{RunID: a.ID, OperationID: "worker.process", Stage: "worker.process"})
				must(err)
				g, err := audit.RecordEvent(ctx, auditdomain.AIEvent{RunID: a.ID, OperationID: "agent.generation:1", Stage: "agent.generation", Sequence: 1})
				must(err)
				must(audit.FinishEvent(ctx, g.ID, "succeeded", "", nil))
				if tc.before != "generated" {
					must(audit.FinishEvent(ctx, w.ID, "done", "", nil))
				}
			}
			priorSends := sends.Load()
			mustExec(`UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, job)
			decider, err := intentapp.NewDecider(intentapp.Options{Scopes: scopes, Recorder: journal, Logger: logger,
				Dynamic: func() intentapp.RuntimeConfig {
					return intentapp.RuntimeConfig{Enabled: true, AIEnabled: true, GroupParticipation: true, Engine: domain.EngineConfig{AllowProactive: true}}
				},
				Executor: recoveryExecutor(func(ctx context.Context, task domain.Task, _ []domain.Message) error {
					calls.Add(1)
					return deliver(ctx, task, "sent")
				}),
			})
			must(err)
			processor := recoveryProcessor(func(ctx context.Context, fresh conversation.Job) error {
				if fresh.ID != job {
					return nil
				}
				if _, found, err := journal.LoadDecisionRecovery(ctx, task); found || err != nil {
					return fmt.Errorf("stale recovery found=%v err=%v", found, err)
				}
				if opened, err := journal.BeginDecisionReply(ctx, task, run); opened || !errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("stale reply opened=%v err=%v", opened, err)
				}
				resumed := task
				resumed.ClaimToken = fresh.ClaimToken
				return decider.ProcessTask(ctx, resumed)
			})
			worker, err := conversationinfra.NewWorker(jobs, processor, conversationinfra.WorkerOptions{
				Concurrency: 1, PollInterval: 5 * time.Millisecond, RetryBackoff: time.Millisecond, Audit: audit,
			}, logger)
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
			var status, code string
			for {
				must(pool.QueryRow(ctx, `SELECT status,COALESCE(last_error_code,'') FROM message_jobs WHERE id=$1`, job).Scan(&status, &code))
				if status == "done" || status == "failed" {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(5 * time.Millisecond):
				}
			}
			if status != tc.status || code != tc.code || calls.Load() != tc.wantCalls || sends.Load() != priorSends+tc.wantCalls {
				t.Fatalf("job=%s/%s calls=%d sends=%d, want %s/%s calls=%d sends=%d", status, code, calls.Load(), sends.Load(), tc.status, tc.code, tc.wantCalls, priorSends+tc.wantCalls)
			}
			var delivery string
			var count int
			must(pool.QueryRow(ctx, `SELECT COALESCE(min(status),''),count(*) FROM agent_outbound_messages WHERE job_id=$1`, job).Scan(&delivery, &count))
			if delivery != tc.delivery || count != int(sends.Load()) {
				t.Fatalf("delivery=%s count=%d", delivery, count)
			}
			if tc.code == contracts.ReplyResultUnknownCode {
				var runStatus, runCode, eventStatus, eventCode string
				must(pool.QueryRow(ctx, `SELECT a.status,a.error_code,e.status,e.error_code FROM ai_audit_runs a JOIN ai_audit_events e ON e.run_id=a.id AND e.stage='worker.process' WHERE a.job_id=$1 ORDER BY a.started_at DESC LIMIT 1`, job).Scan(&runStatus, &runCode, &eventStatus, &eventCode))
				if runStatus != "failed" || runCode != tc.code || eventStatus != "failed" || eventCode != tc.code {
					t.Fatalf("audit run=%s/%s event=%s/%s", runStatus, runCode, eventStatus, eventCode)
				}
			}
		})
	}
}

func TestLiveRecoveryClassifierSkipped(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.Open(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := conversationinfra.NewRepo(pool)
	must(err)
	journal, err := NewDecisionsRepo(pool)
	must(err)
	scopeRepo, err := scopeinfra.NewRepo(pool)
	must(err)
	scopes, err := scopeapp.NewService(scopeRepo)
	must(err)
	for _, tc := range []struct {
		mode, skip string
		enabled    bool
	}{
		{mode: "mention_only", skip: "mention_only", enabled: true},
		{mode: "intent_based", skip: "intent_disabled"},
	} {
		t.Run(tc.skip, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now()
			task := domain.Task{BotID: 992002, Kind: "group", TargetID: now.UnixNano()}
			msg := conversation.IngestInput{BotID: task.BotID, Kind: conversation.KindGroup, TargetID: task.TargetID,
				SenderID: 992001, PlatformMessageID: now.UnixNano(), Text: "今天天气不错"}
			ingested, err := jobs.Ingest(ctx, msg)
			must(err)
			task.JobID, task.ConversationID = ingested.JobID, ingested.ConversationID
			task.ClaimToken = dbtest.Claim(t, pool, task.JobID)
			task.Message = domain.Message{Text: msg.Text, SenderID: msg.SenderID, CreatedAt: now}
			_, err = pool.Exec(ctx, `INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,reply_mode)
			 VALUES($1,'group',$2,true,true,$3)`, task.BotID, task.TargetID, tc.mode)
			must(err)
			decider, err := intentapp.NewDecider(intentapp.Options{
				Scopes: scopes, Recorder: journal, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Semantic: recoveryClassifier(func(context.Context, domain.Input) (domain.Classification, error) {
					t.Fatal("skipped classifier was called")
					return domain.Classification{}, nil
				}),
				Executor: recoveryExecutor(func(context.Context, domain.Task, []domain.Message) error {
					t.Fatal("silent decision started a reply")
					return nil
				}),
				Dynamic: func() intentapp.RuntimeConfig {
					return intentapp.RuntimeConfig{Enabled: true, AIEnabled: tc.enabled}
				},
			})
			must(err)
			if err := decider.ProcessTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			var outcome, skip string
			var asked, eligible, started bool
			var classify int
			must(pool.QueryRow(ctx, `SELECT d.decision,ds.reason_code,COALESCE((s.input->>'IntentAsked')::boolean,false),
			 COALESCE((s.input->>'GenerationEligible')::boolean,false),r.reply_started,
			 (SELECT count(*) FROM intent_run_events e WHERE e.run_id=r.id AND e.sequence=4)
			 FROM intent_decision_runs r JOIN intent_decisions d ON d.id=r.decision_id
			 JOIN intent_decision_snapshots s ON s.decision_id=d.id JOIN intent_decision_steps ds ON ds.decision_id=d.id AND ds.phase='classify'
			 WHERE r.job_id=$1 AND r.state='completed'`, task.JobID).Scan(&outcome, &skip, &asked, &eligible, &started, &classify))
			if outcome != string(domain.DecisionSilent) || skip != tc.skip || asked || eligible || started || classify != 0 {
				t.Fatalf("outcome=%s skip=%s asked=%v eligible=%v reply_started=%v classify_events=%d", outcome, skip, asked, eligible, started, classify)
			}
		})
	}
}

func TestLiveRecoverySkippedRunAuthority(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.Open(t)
	journal, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	job, bot, conv := seedJob(t, pool)
	task := domain.Task{JobID: job, BotID: bot, ConversationID: conv, ClaimToken: dbtest.Claim(t, pool, job)}
	run, owned, err := journal.StartDecisionRun(ctx, task)
	if err != nil || !owned {
		t.Fatalf("start decision: owned=%v err=%v", owned, err)
	}
	decision := domain.FinalDecision{RunID: run, Decision: domain.DecisionSilent, ReasonCode: domain.ReasonNotAddressed,
		Snapshot: &domain.DecisionSnapshot{RunID: run, Version: domain.SnapshotVersion, FlowVersion: domain.FlowVersion}}
	if err := journal.SaveDecisionRecovery(ctx, task, decision); err == nil {
		t.Fatal("accepted plan without same-run rules or score")
	}
	must(journal.AppendDecisionStep(ctx, task, run, 5, domain.StepRules, contracts.LiveDecisionFacts{}))
	if err := journal.SaveDecisionRecovery(ctx, task, decision); err == nil {
		t.Fatal("accepted plan without same-run score")
	}
	must(journal.AppendDecisionStep(ctx, task, run, 6, domain.StepScore, contracts.LiveDecisionFacts{
		Decision: string(decision.Decision), ReasonCode: decision.ReasonCode,
	}))
	otherJob, _, otherConv := seedJob(t, pool)
	otherTask := domain.Task{JobID: otherJob, BotID: bot, ConversationID: otherConv, ClaimToken: dbtest.Claim(t, pool, otherJob)}
	otherRun, owned, err := journal.StartDecisionRun(ctx, otherTask)
	if err != nil || !owned {
		t.Fatalf("start other decision: owned=%v err=%v", owned, err)
	}
	must(journal.AppendDecisionStep(ctx, otherTask, otherRun, 4, "semantic_started", contracts.LiveDecisionFacts{}))
	must(journal.AppendDecisionStep(ctx, otherTask, otherRun, 5, domain.StepRules, contracts.LiveDecisionFacts{}))
	must(journal.AppendDecisionStep(ctx, otherTask, otherRun, 6, domain.StepScore, contracts.LiveDecisionFacts{
		Decision: string(decision.Decision), ReasonCode: decision.ReasonCode,
	}))
	for _, tc := range []struct {
		name   string
		change func(*domain.Task, *domain.FinalDecision)
	}{
		{"wrong claim", func(task *domain.Task, _ *domain.FinalDecision) { task.ClaimToken = otherTask.ClaimToken }},
		{"wrong bot", func(task *domain.Task, _ *domain.FinalDecision) { task.BotID++ }},
		{"wrong conversation", func(task *domain.Task, _ *domain.FinalDecision) { task.ConversationID = otherConv }},
		{"foreign run", func(task *domain.Task, _ *domain.FinalDecision) { *task = otherTask }},
		{"missing snapshot", func(_ *domain.Task, d *domain.FinalDecision) { d.Snapshot = nil }},
		{"foreign snapshot", func(_ *domain.Task, d *domain.FinalDecision) { d.Snapshot.RunID = otherRun }},
		{"different score decision", func(_ *domain.Task, d *domain.FinalDecision) { d.Decision = domain.DecisionReply }},
		{"different score reason", func(_ *domain.Task, d *domain.FinalDecision) { d.ReasonCode = "different_reason" }},
		{"classification requested", func(_ *domain.Task, d *domain.FinalDecision) { d.Snapshot.Input.IntentAsked = true }},
		{"uncertain semantic start", func(task *domain.Task, d *domain.FinalDecision) {
			*task, d.RunID, d.Snapshot.RunID = otherTask, otherRun, otherRun
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidateTask, candidate, snapshot := task, decision, *decision.Snapshot
			candidate.Snapshot = &snapshot
			tc.change(&candidateTask, &candidate)
			if err := journal.SaveDecisionRecovery(ctx, candidateTask, candidate); err == nil {
				t.Fatal("conflicting plan was accepted")
			}
		})
	}
	must(journal.SaveDecisionRecovery(ctx, task, decision))
	must(journal.SaveDecisionRecovery(ctx, task, decision))
	changed := decision
	changed.Provider = "different_provider"
	if err := journal.SaveDecisionRecovery(ctx, task, changed); err == nil {
		t.Fatal("different payload replaced the saved plan")
	}
	_, err = pool.Exec(ctx, `UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, job)
	must(err)
	must(jobs.RecoverStaleJobs(ctx, conversation.RecoveryPolicy{MaxAttempts: 5}))
	resumed := task
	resumed.ClaimToken = dbtest.Claim(t, pool, job)
	recovered, found, err := journal.LoadDecisionRecovery(ctx, resumed)
	if err != nil || !found || recovered.RunID != run || recovered.Decision != decision.Decision || recovered.ReasonCode != decision.ReasonCode || resumed.ClaimToken == task.ClaimToken {
		t.Fatalf("skip recovery: decision=%+v found=%v err=%v", recovered, found, err)
	}
	if recovered.Snapshot == nil || recovered.Snapshot.Input.IntentAsked || recovered.Snapshot.Input.GenerationEligible {
		t.Fatalf("recovered unexpected snapshot: %+v", recovered.Snapshot)
	}
	for _, claimTask := range []domain.Task{task, resumed} {
		if err := journal.SaveDecisionRecovery(ctx, claimTask, decision); err == nil {
			t.Fatal("expired or replacement claim wrote the original plan")
		}
	}
	if opened, err := journal.BeginDecisionReply(ctx, resumed, run); err != nil || opened {
		t.Fatalf("recovered silent decision opened reply: opened=%v err=%v", opened, err)
	}
}

type recoveryClassifier func(context.Context, domain.Input) (domain.Classification, error)

func (f recoveryClassifier) Decide(ctx context.Context, in domain.Input) (domain.Classification, error) {
	return f(ctx, in)
}

func TestLiveSemanticCommitConfirmation(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Open(t)
	r, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	job, bot, conv := seedJob(t, pool)
	task := domain.Task{JobID: job, BotID: bot, ConversationID: conv, ClaimToken: dbtest.Claim(t, pool, job)}
	run, owned, err := r.StartDecisionRun(ctx, task)
	if err != nil || !owned {
		t.Fatalf("start %v %v", owned, err)
	}
	commitErr := errors.New("fixture commit acknowledgement unavailable")
	facts := contracts.LiveDecisionFacts{}
	if err := r.confirmDecisionStep(ctx, task, run, 4, "semantic_started", facts, commitErr); !errors.Is(err, commitErr) {
		t.Fatalf("uncommitted step: %v", err)
	}
	if err := r.AppendDecisionStep(ctx, task, run, 4, "semantic_started", facts); err != nil {
		t.Fatal(err)
	}
	if err := r.confirmDecisionStep(ctx, task, run, 4, "semantic_started", facts, commitErr); err != nil {
		t.Fatalf("committed step: %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM intent_run_events WHERE run_id=$1 AND sequence=4", run).Scan(&count); err != nil || count != 1 {
		t.Fatalf("step count %d %v", count, err)
	}
	t.Logf("job=%d original_run=%s original_claim=%s uncommitted=unconfirmed committed=confirmed steps=%d", job, run, task.ClaimToken, count)
}

func TestLiveCompletedDecisionStopsGenericRetry(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Open(t)
	r, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	job, bot, conv := seedJob(t, pool)
	task := domain.Task{JobID: job, BotID: bot, ConversationID: conv, ClaimToken: dbtest.Claim(t, pool, job)}
	run, owned, err := r.StartDecisionRun(ctx, task)
	if err != nil || !owned {
		t.Fatalf("start %v %v", owned, err)
	}
	decision := domain.FinalDecision{RunID: run, Decision: domain.DecisionReply, ReasonCode: "always_reply"}
	if err := r.RecordDecisionRun(ctx, job, decision, task.ClaimToken); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []struct {
		name string
		task domain.Task
		want error
	}{
		{name: "wrong claim", task: domain.Task{JobID: job, BotID: bot, ConversationID: conv, ClaimToken: "00000000-0000-0000-0000-000000000001"}, want: sql.ErrNoRows},
		{name: "wrong bot", task: domain.Task{JobID: job, BotID: bot + 1, ConversationID: conv, ClaimToken: task.ClaimToken}},
	} {
		t.Run(kind.name, func(t *testing.T) {
			if opened, err := r.BeginDecisionReply(ctx, kind.task, run); opened || !errors.Is(err, kind.want) {
				t.Fatalf("reply opened=%v err=%v, want rejection with %v", opened, err, kind.want)
			}
		})
	}
	if opened, err := r.BeginDecisionReply(ctx, task, run); err != nil || !opened {
		t.Fatalf("reply opened=%v %v", opened, err)
	}
	if opened, err := r.BeginDecisionReply(ctx, task, run); err != nil || opened {
		t.Fatalf("repeated reply opened=%v %v", opened, err)
	}
	if err := jobs.FailJob(ctx, job, "process_error", 0, 5, task.ClaimToken); err != nil {
		t.Fatal(err)
	}
	var state, code string
	var attempts int
	if err := pool.QueryRow(ctx, "SELECT status,last_error_code,attempts FROM message_jobs WHERE id=$1", job).Scan(&state, &code, &attempts); err != nil || state != "failed" || code != "process_error" || attempts != 1 {
		t.Fatalf("job state %s %s %d %v", state, code, attempts, err)
	}
}
