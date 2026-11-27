//go:build integration

// Repository integration tests for wait-request coordination, gated by NAGI_TEST_DSN.
// 等待请求协调的仓储集成测试，以 NAGI_TEST_DSN 为门控。
package infrastructure

import (
	"context"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func seedRequest(t *testing.T, pool *db.Pool, messageID int64) (domain.RequestRecord, int64, string) {
	t.Helper()
	jobID, botID, conversationID := seedJob(t, pool)
	repo, err := NewRequestsRepo(pool)
	if err != nil {
		t.Fatalf("new requests repo: %v", err)
	}
	record, ok, err := repo.CreateRequest(context.Background(), domain.RequestRecord{
		BotID: botID, ConversationID: conversationID, OriginJobID: jobID,
		Kind: "private", ScopeID: 992001, SceneID: "C01", TotalScore: 60,
		Scores:           map[string]int{"addressing": 20, "intent": 25, "context": 0, "value": 15, "penalty": 0, "total": 60},
		MergedMessageIDs: []int64{messageID},
		LastMessageID:    messageID,
	}, time.Now().Add(10*time.Second))
	if err != nil || !ok {
		t.Fatalf("create request: err=%v ok=%v", err, ok)
	}
	return record, jobID, conversationID
}

// TestRequestLifecycle covers create, open lookup, merge, reschedule and
// terminal transitions including the partial-unique rebirth after cancel.
// TestRequestLifecycle 覆盖创建、未决查询、合并、重排队与终态迁移，
// 包括取消后部分唯一索引释放后的重建。
func TestRequestLifecycle(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	const messageID = 555001
	record, _, _ := seedRequest(t, pool, messageID)
	repo, err := NewRequestsRepo(pool)
	if err != nil {
		t.Fatalf("new requests repo: %v", err)
	}
	open, found, err := repo.OpenRequest(ctx, record.BotID, "private", record.ScopeID)
	if err != nil || !found || open.ID != record.ID || open.MergedMessageIDs[0] != messageID || open.Scores["total"] != 60 {
		t.Fatalf("open request = %+v found=%v err=%v", open, found, err)
	}
	// A second create for the same scope must return the existing row.
	// 同一作用域的第二次创建必须返回已有行。
	duplicate, found, err := repo.CreateRequest(ctx, domain.RequestRecord{
		BotID: record.BotID, ConversationID: record.ConversationID, OriginJobID: record.OriginJobID,
		Kind: "private", ScopeID: record.ScopeID,
	}, time.Now().Add(time.Second))
	if err != nil || !found || duplicate.ID != record.ID {
		t.Fatalf("duplicate create = %+v found=%v err=%v", duplicate, found, err)
	}
	if err := repo.MergeMessage(ctx, record.ID, 555002, time.Now().Add(3*time.Second)); err != nil {
		t.Fatalf("merge message: %v", err)
	}
	if err := repo.RescheduleRequest(ctx, record.ID, 1, time.Now().Add(5*time.Second)); err != nil {
		t.Fatalf("reschedule request: %v", err)
	}
	open, found, err = repo.OpenRequest(ctx, record.BotID, "private", record.ScopeID)
	if err != nil || !found {
		t.Fatalf("open after merge: found=%v err=%v", found, err)
	}
	if len(open.MergedMessageIDs) != 2 || open.LastMessageID != 555002 || open.Reevaluations != 1 {
		t.Fatalf("merged request = %+v", open)
	}
	if err := repo.FinishRequest(ctx, record.ID, domain.RequestStateCancelled, domain.RequestReasonTimeout); err != nil {
		t.Fatalf("finish request: %v", err)
	}
	if _, found, _ := repo.OpenRequest(ctx, record.BotID, "private", record.ScopeID); found {
		t.Fatal("cancelled request still open")
	}
	// The partial unique index is released: a fresh request fits again.
	// 部分唯一索引已释放：可以再次创建新请求。每个来源任务只能有一个请求，
	// 因此重建使用新的来源任务。
	rebornJobID, _, rebornConversation := seedJob(t, pool)
	reborn, found, err := repo.CreateRequest(ctx, domain.RequestRecord{
		BotID: record.BotID, ConversationID: rebornConversation, OriginJobID: rebornJobID,
		Kind: "private", ScopeID: record.ScopeID,
	}, time.Now().Add(time.Second))
	if err != nil || !found || reborn.ID == record.ID {
		t.Fatalf("reborn create = %+v found=%v err=%v", reborn, found, err)
	}
	if err := repo.FinishRequest(ctx, reborn.ID, domain.RequestStateDone, domain.RequestReasonReply); err != nil {
		t.Fatalf("finish reborn: %v", err)
	}
	if err := repo.FinishRequest(ctx, reborn.ID, "bogus", ""); err == nil {
		t.Fatal("invalid terminal state accepted")
	}
}

// TestCancelByMessageIDs cancels merged requests and their pending origin jobs.
// TestCancelByMessageIDs 取消并入了指定消息的请求及其 pending 来源任务。
func TestCancelByMessageIDs(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	const messageID = 556001
	record, jobID, _ := seedRequest(t, pool, messageID)
	repo, err := NewRequestsRepo(pool)
	if err != nil {
		t.Fatalf("new requests repo: %v", err)
	}
	cancelled, err := repo.CancelByMessageIDs(ctx, []int64{messageID}, domain.RequestReasonRecalled)
	if err != nil || len(cancelled) != 1 || cancelled[0] != record.ID {
		t.Fatalf("cancelled = %v err=%v", cancelled, err)
	}
	var jobStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM message_jobs WHERE id=$1`, jobID).Scan(&jobStatus); err != nil {
		t.Fatalf("load job: %v", err)
	}
	if jobStatus != "cancelled" {
		t.Fatalf("origin job status = %s, want cancelled", jobStatus)
	}
	if _, found, _ := repo.OpenRequest(ctx, record.BotID, "private", record.ScopeID); found {
		t.Fatal("recalled request still open")
	}
}

// TestCancelStaleForScope cancels requests whose origin job is terminal.
// TestCancelStaleForScope 取消来源任务已终止的请求。
func TestCancelStaleForScope(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	const messageID = 557001
	record, jobID, _ := seedRequest(t, pool, messageID)
	repo, err := NewRequestsRepo(pool)
	if err != nil {
		t.Fatalf("new requests repo: %v", err)
	}
	if cancelled, err := repo.CancelStaleForScope(ctx, record.BotID, "private", record.ScopeID); err != nil || cancelled {
		t.Fatalf("premature stale cancel = %v err=%v", cancelled, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE message_jobs SET status='failed', last_error_code='test' WHERE id=$1`, jobID); err != nil {
		t.Fatalf("fail origin job: %v", err)
	}
	cancelled, err := repo.CancelStaleForScope(ctx, record.BotID, "private", record.ScopeID)
	if err != nil || !cancelled {
		t.Fatalf("stale cancel = %v err=%v", cancelled, err)
	}
	if _, found, err := repo.OpenRequest(ctx, record.BotID, "private", record.ScopeID); err != nil || found {
		t.Fatalf("stale request still open: found=%v err=%v", found, err)
	}
}
