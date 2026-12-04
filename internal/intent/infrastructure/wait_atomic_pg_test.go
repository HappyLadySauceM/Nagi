//go:build integration

package infrastructure

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestWaitTerminalAtomicRecovery(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.Open(t)
	job, bot, conv := seedJob(t, pool)
	task := domain.Task{JobID: job, BotID: bot, ConversationID: conv, ClaimToken: dbtest.Claim(t, pool, job)}
	var sender, target, row int64
	if err := pool.QueryRow(ctx, `SELECT m.sender_id,c.target_id,m.id FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id JOIN conversations c ON c.id=m.conversation_id WHERE j.id=$1`, job).Scan(&sender, &target, &row); err != nil {
		t.Fatal(err)
	}
	requests, err := NewRequestsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	request, ok, err := requests.CreateRequest(ctx, domain.RequestRecord{OriginJobID: job, BotID: bot, ConversationID: conv, OriginSenderID: sender, Kind: "private", ScopeID: target, ThreadKey: fmt.Sprintf("sender:%d", sender), MergedMessageIDs: []int64{row}, ReasonCode: string(domain.WaitObserveHumanAnswer)}, time.Now())
	if err != nil || !ok {
		t.Fatalf("create request: %v %v", ok, err)
	}
	repo, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	run, ok, err := repo.StartDecisionRun(ctx, task)
	if err != nil || !ok {
		t.Fatalf("start run: %v %v", ok, err)
	}
	if err := repo.AppendDecisionStep(ctx, task, run, 4, "classify", contracts.LiveDecisionFacts{}); err != nil {
		t.Fatal(err)
	}
	decision := domain.FinalDecision{RunID: run, Decision: domain.DecisionReply, ReasonCode: "reply_score", WaitFinish: request.Finish(domain.RequestStateDone, domain.RequestReasonReply), Snapshot: &domain.DecisionSnapshot{Version: domain.SnapshotVersion, FlowVersion: domain.FlowVersion, RunID: run, Input: domain.SnapshotInput{Task: task, IntentAsked: true, GenerationEligible: true}}}
	if err := repo.SaveDecisionRecovery(ctx, task, decision); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, state, reason string, version int64, count int) {
		t.Helper()
		var gotState, gotReason string
		var gotVersion int64
		var decisions, ends int
		err := pool.QueryRow(ctx, `SELECT state,reason_code,state_version,(SELECT count(*) FROM intent_decisions WHERE job_id=$2),(SELECT count(*) FROM intent_run_events WHERE run_id=$3 AND kind='end') FROM intent_requests WHERE id=$1`, request.ID, job, run).Scan(&gotState, &gotReason, &gotVersion, &decisions, &ends)
		if err != nil || gotState != state || gotReason != reason || gotVersion != version || decisions != count || ends != count {
			t.Fatalf("request=%s/%s v%d decisions=%d ends=%d: %v", gotState, gotReason, gotVersion, decisions, ends, err)
		}
	}
	check(t, request.State, request.ReasonCode, request.StateVersion, 0)
	stale := decision
	stale.WaitFinish = request.Finish(domain.RequestStateDone, domain.RequestReasonReply)
	stale.WaitFinish.Version--
	if err := repo.RecordDecisionRun(ctx, job, stale, task.ClaimToken); err == nil {
		t.Fatal("stale request version committed")
	}
	check(t, request.State, request.ReasonCode, request.StateVersion, 0)
	for _, fault := range []struct{ table, condition string }{
		{"intent_requests", fmt.Sprintf("origin_job_id<>%d OR state='open'", job)},
		{"intent_decisions", fmt.Sprintf("job_id<>%d", job)},
	} {
		t.Run(fault.table, func(t *testing.T) {
			const name = "wait_atomic_injected_failure"
			if _, err := pool.Exec(ctx, fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s) NOT VALID", fault.table, name, fault.condition)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := pool.Exec(ctx, "ALTER TABLE "+fault.table+" DROP CONSTRAINT "+name); err != nil {
					t.Error(err)
				}
			})
			err := repo.RecordDecisionRun(ctx, job, decision, task.ClaimToken)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != name {
				t.Fatalf("expected injected check failure: %v", err)
			}
			check(t, request.State, request.ReasonCode, request.StateVersion, 0)
			if opened, err := repo.BeginDecisionReply(ctx, task, run); err != nil || opened {
				t.Fatalf("reply after rollback: %v %v", opened, err)
			}
		})
	}
	fresh, err := db.Connect(ctx, dbtest.DSN(t), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fresh.Close)
	restarted, err := NewDecisionsRepo(fresh)
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := conversationinfra.NewRepo(fresh)
	if err != nil {
		t.Fatal(err)
	}
	expire := func() {
		t.Helper()
		if _, err := fresh.Exec(ctx, `UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, job); err != nil {
			t.Fatal(err)
		}
		if err := jobs.RecoverStaleJobs(ctx); err != nil {
			t.Fatal(err)
		}
		if err := restarted.InterruptExpiredDecisionRuns(ctx); err != nil {
			t.Fatal(err)
		}
	}
	jobState := func(wantStatus, wantCode string) {
		t.Helper()
		var status, code string
		if err := fresh.QueryRow(ctx, `SELECT status,last_error_code FROM message_jobs WHERE id=$1`, job).Scan(&status, &code); err != nil || status != wantStatus || code != wantCode {
			t.Fatalf("job=%s/%s: %v", status, code, err)
		}
	}
	// A returned write error follows the worker failure path before crash recovery takes over.
	// 落库错误先经工作器失败处理；新租约再次中断后，由启动恢复接手。
	if err := jobs.FailJob(ctx, job, "decision_resume", 0, 5, task.ClaimToken); err != nil {
		t.Fatal(err)
	}
	jobState("pending", "decision_resume")
	task.ClaimToken = dbtest.Claim(t, fresh, job)
	expire()
	jobState("pending", "decision_resume")
	oldClaim := task.ClaimToken
	task.ClaimToken = dbtest.Claim(t, fresh, job)
	if task.ClaimToken == oldClaim {
		t.Fatal("claim not rotated")
	}
	recovered, ok, err := restarted.LoadDecisionRecovery(ctx, task)
	if err != nil || !ok || recovered.RunID != run || recovered.Decision != domain.DecisionReply {
		t.Fatalf("recovered run=%s decision=%s ok=%v: %v", recovered.RunID, recovered.Decision, ok, err)
	}
	check(t, domain.RequestStateDone, domain.RequestReasonReply, request.StateVersion+1, 1)
	ledger, err := outboundinfra.NewRepo(fresh)
	if err != nil {
		t.Fatal(err)
	}
	var sends atomic.Int32
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || string(body) != "reply" {
			t.Errorf("unexpected platform request: method=%s body=%q err=%v", r.Method, body, err)
		}
		sends.Add(1)
		fmt.Fprint(w, -job)
	}))
	t.Cleanup(platform.Close)
	for attempt := 0; attempt < 2; attempt++ {
		opened, err := restarted.BeginDecisionReply(ctx, task, run)
		if err != nil {
			t.Fatal(err)
		}
		if !opened {
			continue
		}
		slot, err := ledger.Reserve(ctx, outbounddomain.ReserveInput{ClaimToken: task.ClaimToken, JobID: job, BotID: bot, ConversationID: conv, Text: "reply", ToolCallID: "final"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = outboundapp.Deliver(ctx, ledger, slot.ID, func(call context.Context) (int64, error) {
			req, err := http.NewRequestWithContext(call, http.MethodPost, platform.URL, strings.NewReader(slot.Text))
			if err != nil {
				return 0, err
			}
			resp, err := platform.Client().Do(req)
			if err != nil {
				return 0, err
			}
			defer resp.Body.Close()
			var receipt int64
			_, err = fmt.Fscan(resp.Body, &receipt)
			return receipt, err
		}, task.ClaimToken)
		if err != nil {
			t.Fatal(err)
		}
	}
	expire()
	jobState("failed", "partial")
	var total, delivered int
	if err := fresh.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE status='sent' AND platform_message_id=$2) FROM agent_outbound_messages WHERE job_id=$1`, job, -job).Scan(&total, &delivered); err != nil || total != 1 || delivered != 1 || sends.Load() != 1 {
		t.Fatalf("platform calls=%d ledger=%d confirmed=%d: %v", sends.Load(), total, delivered, err)
	}
	check(t, domain.RequestStateDone, domain.RequestReasonReply, request.StateVersion+1, 1)
}
