//go:build integration

// Repository integration tests for wait-request coordination, gated by NAGI_TEST_DSN.
// 等待请求协调的仓储集成测试，以 NAGI_TEST_DSN 为门控。
package infrastructure

import (
	"context"
	"fmt"
	"io/fs"
	"testing"
	"time"

	"errors"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"github.com/HappyLadySauceM/Nagi/pkg/db/migrations"
	"github.com/jackc/pgx/v5/pgconn"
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
		Kind: "private", ScopeID: jobID, SceneID: "C01", ReasonCode: string(domain.WaitObserveHumanAnswer), TotalScore: 60,
		Scores:           map[string]int{"addressing": 20, "intent": 25, "context": 0, "value": 15, "penalty": 0, "total": 60},
		MergedMessageIDs: []int64{messageID},
		LastMessageID:    messageID,
	}, time.Now().Add(10*time.Second))
	if err != nil || !ok {
		t.Fatalf("create request: err=%v ok=%v", err, ok)
	}
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), `DELETE FROM intent_requests WHERE origin_job_id=$1`, jobID)
		if err != nil {
			t.Error(err)
		}
	})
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
	open, found, err := repo.OpenRequest(ctx, record.BotID, "private", record.ScopeID, record.ThreadKey, record.OriginSenderID)
	if err != nil || !found || open.ID != record.ID || open.MergedMessageIDs[0] != messageID || open.Scores["total"] != 60 || open.ReasonCode != string(domain.WaitObserveHumanAnswer) {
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
	if err := repo.RescheduleRequest(ctx, record.ID, 1, time.Now().Add(5*time.Second), 555002, domain.WaitCollectFragments); err != nil {
		t.Fatalf("reschedule request: %v", err)
	}
	open, found, err = repo.OpenRequest(ctx, record.BotID, "private", record.ScopeID, record.ThreadKey, record.OriginSenderID)
	if err != nil || !found {
		t.Fatalf("open after merge: found=%v err=%v", found, err)
	}
	if len(open.MergedMessageIDs) != 2 || open.LastMessageID != 555002 || open.Reevaluations != 1 || open.EvidenceCursor != 555002 || open.ReasonCode != string(domain.WaitCollectFragments) {
		t.Fatalf("merged request = %+v", open)
	}
	if err := repo.FinishRequest(ctx, record.ID, domain.RequestStateCancelled, domain.RequestReasonTimeout); err != nil {
		t.Fatalf("finish request: %v", err)
	}
	if origin, found, err := repo.OriginRequest(ctx, record.OriginJobID); err != nil || !found || origin.State != domain.RequestStateCancelled || origin.ID != record.ID {
		t.Fatalf("cancelled origin = %+v found=%v err=%v", origin, found, err)
	}
	if _, found, _ := repo.OpenRequest(ctx, record.BotID, "private", record.ScopeID, record.ThreadKey, record.OriginSenderID); found {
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
	if _, found, _ := repo.OpenRequest(ctx, record.BotID, "private", record.ScopeID, record.ThreadKey, record.OriginSenderID); found {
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
	if _, found, err := repo.OpenRequest(ctx, record.BotID, "private", record.ScopeID, record.ThreadKey, record.OriginSenderID); err != nil || found {
		t.Fatalf("stale request still open: found=%v err=%v", found, err)
	}
}

func TestWaitThreadEvidence(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	repo, err := NewRequestsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	job, bot, conv := seedJob(t, pool)
	var first, platform int64
	if err := pool.QueryRow(ctx, `SELECT m.id,m.platform_message_id FROM messages m JOIN message_jobs j ON j.incoming_message_id=m.id WHERE j.id=$1`, job).Scan(&first, &platform); err != nil {
		t.Fatal(err)
	}
	insert := func(sender int64, direction, status, control, wire string) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO messages (conversation_id,bot_id,sender_id,direction,sent_status,control_kind,text_content,segments) VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,'answer',$7) RETURNING id`, conv, bot, sender, direction, status, control, wire).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	record := domain.RequestRecord{BotID: bot, ConversationID: conv, OriginJobID: job, Kind: "private", ScopeID: platform, OriginSenderID: 17, ThreadKey: fmt.Sprintf("topic:%d", job), EvidenceCursor: first, MergedMessageIDs: []int64{first}}
	record, _, err = repo.CreateRequest(ctx, record, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	insert(bot, "outgoing", "failed", "", `[]`)
	insert(bot, "outgoing", "sent", "memory_consent_reply", `[]`)
	sent := insert(bot, "outgoing", "sent", "", `[]`)
	beforeRival, err := repo.WaitMessages(ctx, record, record.EvidenceCursor, time.Now(), 1000)
	if err != nil || len(beforeRival) != 1 || beforeRival[0].RowID != sent || !beforeRival[0].IsBot || beforeRival[0].Text != "answer" {
		t.Fatalf("single wait evidence=%+v err=%v", beforeRival, err)
	}
	record.EvidenceCursor = sent
	otherJob, _, _ := seedJob(t, pool)
	other := record
	other.OriginJobID = otherJob
	other.ThreadKey = "sender:19"
	other.OriginSenderID = 19
	other.MergedMessageIDs = nil
	t.Cleanup(func() {
		_, err := pool.Exec(ctx, `DELETE FROM intent_requests WHERE origin_job_id IN ($1,$2)`, job, otherJob)
		if err != nil {
			t.Error(err)
		}
	})
	other, _, err = repo.CreateRequest(ctx, other, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(row, sender int64, want string) {
		t.Helper()
		key, err := repo.LookupThreadKey(ctx, domain.Task{BotID: bot, ConversationID: conv, Message: domain.Message{RowID: row, SenderID: sender}})
		if err != nil || key != want {
			t.Fatalf("key[%d]=%q want %q: %v", row, key, want, err)
		}
	}
	unassigned := insert(21, "incoming", "", "", `[]`)
	lookup(unassigned, 21, "sender:21")
	foreign := insert(19, "incoming", "", "", `[]`)
	lookup(foreign, 19, other.ThreadKey)
	quote := fmt.Sprintf(`[{"type":"reply","data":{"id":"%d"}}]`, platform)
	reply := insert(19, "incoming", "", "", quote)
	lookup(reply, 19, record.ThreadKey)
	routed := insert(19, "incoming", "", "", quote)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO group_topics(id,conversation_id,version,expires_at) VALUES ($1,$2,1,now())`, []any{otherJob, conv}},
		{`INSERT INTO group_topic_routes(id,conversation_id,deadline,status) VALUES ($1,$2,now(),'resolved')`, []any{routed, conv}},
		{`INSERT INTO group_topic_inputs(id,conversation_id,topic_id,version,route_id,action) VALUES(gen_random_uuid(),$1,$2,1,$3,'opened')`, []any{conv, otherJob, routed}},
	} {
		if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	lookup(routed, 19, fmt.Sprintf("topic:%d", otherJob))
	insert(bot, "outgoing", "failed", "", `[]`)
	insert(bot, "outgoing", "sent", "memory_consent_reply", `[]`)
	insert(bot, "outgoing", "sent", "", `[{"type":"text","data":{"text":"answer"}}]`)
	asOf := time.Now().UTC().Truncate(time.Microsecond)
	owner := insert(17, "incoming", "", "", `[]`)
	future := insert(17, "incoming", "", "", `[]`)
	if _, err := pool.Exec(ctx, `UPDATE messages SET created_at=CASE WHEN id=$1 THEN $3::timestamptz + interval '1 second' ELSE $3 END WHERE id IN ($1,$2,$4)`, future, owner, asOf, reply); err != nil {
		t.Fatal(err)
	}
	got, err := repo.WaitMessages(ctx, record, record.EvidenceCursor, asOf, 1000)
	if err != nil || len(got) != 2 || got[0].RowID != reply || got[0].SenderID != 19 || len(got[0].Segments) != 1 || got[0].Segments[0].Data["id"] != fmt.Sprint(platform) || got[1].RowID != owner {
		t.Fatalf("wait delta=%+v err=%v", got, err)
	}
	got, err = repo.WaitMessages(ctx, other, other.EvidenceCursor, asOf, 1000)
	if err != nil || len(got) != 1 || got[0].RowID != foreign {
		t.Fatalf("rival delta=%+v err=%v", got, err)
	}
	record.EvidenceCursor = reply
	got, err = repo.WaitMessages(ctx, record, record.EvidenceCursor, asOf, 1)
	if err != nil || len(got) != 1 || got[0].RowID != owner {
		t.Fatalf("same-time increment=%+v err=%v", got, err)
	}
	siblingJob, _, _ := seedJob(t, pool)
	sibling := record
	sibling.OriginJobID = siblingJob
	sibling.OriginSenderID = 22
	sibling.MergedMessageIDs = []int64{foreign}
	sibling, _, err = repo.CreateRequest(ctx, sibling, time.Now())
	if err != nil || sibling.ID == record.ID {
		t.Fatalf("same topic owner collision: %+v %v", sibling, err)
	}
	t.Cleanup(func() {
		_, err := pool.Exec(ctx, `DELETE FROM intent_requests WHERE origin_job_id=$1`, siblingJob)
		if err != nil {
			t.Error(err)
		}
	})
	open, found, err := repo.OpenRequest(ctx, record.BotID, record.Kind, record.ScopeID, record.ThreadKey, sibling.OriginSenderID)
	if err != nil || !found || open.ID != sibling.ID {
		t.Fatalf("wrong owner request: %+v %v %v", open, found, err)
	}
	sibling.EvidenceCursor = first
	got, err = repo.WaitMessages(ctx, sibling, sibling.EvidenceCursor, asOf, 6)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range got {
		if m.RowID == reply {
			t.Fatal("sibling saw reply addressed to first request")
		}
	}
	var latest []int64
	for i := 0; i < domain.GroupRecentLimit+3; i++ {
		latest = append(latest, insert(17, "incoming", "", "", `[]`))
	}
	got, err = repo.WaitMessages(ctx, record, record.EvidenceCursor, time.Now(), 1000)
	if err != nil || len(got) != domain.GroupRecentLimit+1 {
		t.Fatalf("latest window=%+v err=%v", got, err)
	}
	for i, m := range got {
		if m.RowID != latest[i+2] {
			t.Fatalf("window[%d]=%d want %d", i, m.RowID, latest[i+2])
		}
	}

	verifyThreadMigration(t, pool, record, sibling, first)

}

func TestQuietObservationRequiresCurrentTopicAndEmptyWindow(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	repo, err := NewRequestsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	job, bot, conv := seedJob(t, pool)
	var origin int64
	if err := pool.QueryRow(ctx, `SELECT incoming_message_id FROM message_jobs WHERE id=$1`, job).Scan(&origin); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO group_topics(id,conversation_id,version,expires_at) VALUES ($1,$2,1,$3)`, job, conv, now.Add(time.Minute))
	exec(`INSERT INTO group_topic_routes(id,conversation_id,deadline,status) VALUES ($1,$2,$3,'resolved')`, origin, conv, now)
	exec(`INSERT INTO group_topic_inputs(id,conversation_id,topic_id,version,route_id,action) VALUES(gen_random_uuid(),$1,$2,1,$3,'opened')`, conv, job, origin)
	exec(`WITH d AS (INSERT INTO intent_decisions(job_id,provider,decision,reason_code) VALUES ($1,'test','defer','wait_score') RETURNING id) INSERT INTO intent_decision_snapshots(decision_id,semantic) SELECT id,'{"Available":true,"PrimaryScene":"C01"}' FROM d`, job)
	r, _, err := repo.CreateRequest(ctx, domain.RequestRecord{OriginJobID: job, BotID: bot, ConversationID: conv, Kind: "group", ScopeID: job, ThreadKey: fmt.Sprintf("topic:%d", job), ReasonCode: string(domain.WaitObserveHumanAnswer)}, now)
	if err != nil {
		t.Fatal(err)
	}
	check := func(at time.Time, want bool) {
		t.Helper()
		cls, err := repo.QuietObservation(ctx, r, at)
		if err != nil || cls.Available != want {
			t.Fatalf("available=%v want %v err=%v", cls.Available, want, err)
		}
	}
	check(now.Add(-time.Millisecond), false)
	check(now, true)
	at := now.Add(time.Second)
	var later int64
	if err := pool.QueryRow(ctx, `INSERT INTO messages(conversation_id,bot_id,sender_id,direction,created_at) VALUES($1,$2,42,'incoming',$3) RETURNING id`, conv, bot, at).Scan(&later); err != nil {
		t.Fatal(err)
	}
	check(now, true)
	check(at, false)
	otherJob, _, _ := seedJob(t, pool)
	exec(`INSERT INTO group_topics(id,conversation_id,version,expires_at) VALUES ($1,$2,1,$3)`, otherJob, conv, now.Add(time.Minute))
	exec(`INSERT INTO group_topic_routes(id,conversation_id,deadline,status) VALUES ($1,$2,$3,'pending')`, later, conv, at)
	check(at, false)
	exec(`UPDATE group_topic_routes SET status='resolved' WHERE id=$1`, later)
	exec(`INSERT INTO group_topic_inputs(id,conversation_id,topic_id,version,route_id,action) VALUES(gen_random_uuid(),$1,$2,1,$3,'opened')`, conv, otherJob, later)
	check(at, true)
	exec(`UPDATE messages SET segments='[{"type":"reply","data":{"id":"123"}}]' WHERE id=$1`, later)
	check(at, false)
	exec(`UPDATE messages SET segments='[]' WHERE id=$1`, later)
	exec(`UPDATE group_topic_inputs SET topic_id=$2,version=2 WHERE route_id=$1`, later, job)
	check(at, false)
	exec(`UPDATE group_topics SET closed=true WHERE id=$1`, job)
	check(now, false)
}

func TestMergeSchedulesParkedOriginOnce(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	record, job, _ := seedRequest(t, pool, 7001)
	repo, err := NewRequestsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().UTC().Truncate(time.Microsecond).Add(time.Minute)
	merge := func(id int64, at time.Time) {
		t.Helper()
		if err := repo.MergeMessage(ctx, record.ID, id, at); err != nil {
			t.Fatal(err)
		}
	}
	assertSchedule := func(request, queue time.Time, count int) {
		t.Helper()
		var reqAt, jobAt time.Time
		var n int
		err := pool.QueryRow(ctx, `SELECT r.wait_expires_at,j.next_run_at,jsonb_array_length(r.merged_message_ids) FROM intent_requests r JOIN message_jobs j ON j.id=r.origin_job_id WHERE r.id=$1`, record.ID).Scan(&reqAt, &jobAt, &n)
		if err != nil || !reqAt.Equal(request) || !jobAt.Equal(queue) || n != count {
			t.Fatalf("request=%v queue=%v messages=%d err=%v", reqAt, jobAt, n, err)
		}
	}
	merge(7002, deadline)
	merge(7002, deadline.Add(time.Second))
	assertSchedule(deadline, deadline, 2)
	if _, err := pool.Exec(ctx, `UPDATE message_jobs SET last_error_code='retry' WHERE id=$1`, job); err != nil {
		t.Fatal(err)
	}
	later := deadline.Add(time.Minute)
	merge(7003, later)
	assertSchedule(later, deadline, 3)
}

// verifyThreadMigration exercises the rollback guard and legacy backfill inside a rolled-back transaction.
// verifyThreadMigration 在最终回滚的事务中验证降级冲突保护与旧请求回填。
func verifyThreadMigration(t *testing.T, pool *db.Pool, record, sibling domain.RequestRecord, originRow int64) {
	t.Helper()
	ctx := context.Background()
	const migration = "20261203072641_intent_request_threads"
	down, err := fs.ReadFile(migrations.FS, migration+".down.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, err := fs.ReadFile(migrations.FS, migration+".up.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SAVEPOINT before_downgrade`); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, string(down))
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("expected downgrade conflict: %v", err)
	}
	if _, err = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT before_downgrade`); err != nil {
		t.Fatal(err)
	}
	var key string
	if err = tx.QueryRow(ctx, `SELECT thread_key FROM intent_requests WHERE id=$1`, sibling.ID).Scan(&key); err != nil || key != sibling.ThreadKey {
		t.Fatalf("failed rollback changed sibling: %q %v", key, err)
	}
	if _, err = tx.Exec(ctx, `UPDATE intent_requests SET state='done' WHERE state='open' AND id<>$1`, record.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, string(down)); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, string(up)); err != nil {
		t.Fatal(err)
	}
	var cursor int64
	if err = tx.QueryRow(ctx, `SELECT thread_key,evidence_cursor FROM intent_requests WHERE id=$1`, record.ID).Scan(&key, &cursor); err != nil || key != fmt.Sprintf("sender:%d", record.OriginSenderID) || cursor != originRow {
		t.Fatalf("legacy backfill: %q %d err=%v", key, cursor, err)
	}
}
