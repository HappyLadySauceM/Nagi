//go:build integration

// Integration test for the conversation repository, gated by NAGI_TEST_DSN.
// 会话仓库的集成测试，以 NAGI_TEST_DSN 为门控。
package infrastructure

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	otlptrace "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

// insertLedgerRecord writes one outbound ledger row for job-level tests that
// need a delivery outcome without running the agent.
// insertLedgerRecord 为需要投递结果的任务级测试写入一条出站台账记录，
// 无需运行 Agent。
func insertLedgerRecord(t *testing.T, pool *db.Pool, jobID int64, conversationID string, botID int64,
	sequence int, status string,
) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO agent_outbound_messages
			(id, job_id, conversation_id, bot_id, sequence, text_content, status, target_kind, target_id)
		SELECT $1, $2, $3, $4, $5, '台账记录', $6, c.kind, c.target_id FROM conversations c WHERE c.id = $3
	`, id, jobID, conversationID, botID, sequence, status); err != nil {
		t.Fatalf("insert ledger record: %v", err)
	}
	return id
}

// jobState reads the status, error code and attempt count of one job.
// jobState 读取单个任务的状态、错误码与尝试次数。
func jobState(t *testing.T, pool *db.Pool, jobID int64) (status, code string, attempts int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(),
		`SELECT status, COALESCE(last_error_code, ''), attempts FROM message_jobs WHERE id = $1`, jobID,
	).Scan(&status, &code, &attempts); err != nil {
		t.Fatalf("read job state: %v", err)
	}
	return status, code, attempts
}

// TestConversationIngestDedupAndJobCycle verifies conversation auto-creation,
// platform-event dedup, job creation and the complete-job lifecycle.
// TestConversationIngestDedupAndJobCycle 验证会话自动创建、平台事件去重、
// 任务创建与完成任务生命周期。
func TestConversationIngestDedupAndJobCycle(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	// Unique per run: the local test database persists data between runs.
	// 每次运行唯一：本地测试数据库在多次运行间持久化数据。
	base := time.Now().UnixNano()
	const botID, senderID = 991001, 991004
	groupID := base % 1_000_000_000
	platformMessageID := base
	received := time.Unix(0, base).UTC().Truncate(time.Microsecond)
	input := domain.IngestInput{
		BotID: botID, Kind: domain.KindGroup, TargetID: groupID,
		PlatformMessageID: platformMessageID, SenderID: senderID,
		Text: "集成测试消息",
		Segments: []obdomain.Segment{
			obdomain.Text("集成测试消息"),
			obdomain.At(991005),
		},
		TraceParent: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		TraceState:  "vendor=value",
		ReceivedAt:  received,
	}

	first, err := repo.Ingest(ctx, input)
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if first.Duplicate || first.MessageID == 0 || first.JobID == 0 || first.ConversationID == "" {
		t.Fatalf("first ingest result = %+v", first)
	}

	ingress, err := repo.JobIngress(ctx, botID, first.JobID)
	if err != nil || ingress == nil || ingress.Message.ID != first.MessageID ||
		ingress.Message.SenderID != senderID || ingress.Message.PlatformMessageID != platformMessageID ||
		ingress.TraceParent != input.TraceParent || ingress.Status != "pending" ||
		ingress.ReceivedAt == nil || !ingress.ReceivedAt.Equal(received) {
		t.Fatalf("job ingress = %+v, err = %v", ingress, err)
	}
	if other, err := repo.JobIngress(ctx, botID+1, first.JobID); err != nil || other != nil {
		t.Fatalf("other account ingress = %+v, err = %v", other, err)
	}

	second, err := repo.Ingest(ctx, input)
	if err != nil {
		t.Fatalf("duplicate ingest: %v", err)
	}
	if !second.Duplicate || second.MessageID != 0 || second.JobID != 0 {
		t.Fatalf("duplicate ingest result = %+v", second)
	}

	// Claim a batch large enough to include this job regardless of how many
	// pending jobs earlier runs left in the shared test database.
	// 批量认领足够多的任务，使本任务不会因共享测试库中早先遗留的待处理任务而被挤出。
	jobs, err := repo.ClaimReadyJobs(ctx, 500)
	if err != nil {
		t.Fatalf("claim ready jobs: %v", err)
	}
	var found *domain.Job
	for i := range jobs {
		if jobs[i].ID == first.JobID {
			found = &jobs[i]
		}
	}
	if found == nil {
		t.Fatalf("job %d not found in ready jobs (%d jobs)", first.JobID, len(jobs))
	}
	if found.Kind != domain.KindGroup || found.TargetID != groupID || found.BotID != botID {
		t.Fatalf("job context = %+v", found)
	}
	// The trace context must survive the ingest transaction byte for byte so
	// the worker can restore the exact parent.
	// 追踪上下文必须在入库事务中逐字节保留，供工作器还原精确的父级。
	if found.TraceParent != input.TraceParent || found.TraceState != input.TraceState {
		t.Fatalf("job trace context = %q / %q, want %q / %q",
			found.TraceParent, found.TraceState, input.TraceParent, input.TraceState)
	}
	if len(found.Message.Segments) != 2 || found.Message.Segments[0].Type != obdomain.SegText {
		t.Fatalf("job segments = %+v", found.Message.Segments)
	}

	msgs, err := repo.RecentMessages(ctx, first.ConversationID, 10)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("recent messages: len=%d err=%v", len(msgs), err)
	}
	if msgs[0].Text != "集成测试消息" || msgs[0].Direction != domain.Incoming {
		t.Fatalf("message = %+v", msgs[0])
	}

	conv, ok, err := repo.GetConversation(ctx, botID, domain.KindGroup, groupID)
	if err != nil || !ok || conv.ID != first.ConversationID {
		t.Fatalf("get conversation: ok=%v conv=%+v err=%v", ok, conv, err)
	}

	if err := repo.CompleteJob(ctx, first.JobID, dbtest.Claim(t, pool, first.JobID)); err != nil {
		t.Fatalf("complete job: %v", err)
	}
	jobs, err = repo.ClaimReadyJobs(ctx, 500)
	if err != nil {
		t.Fatalf("claim ready jobs after complete: %v", err)
	}
	for _, j := range jobs {
		if j.ID == first.JobID {
			t.Fatal("completed job must not be claimed again")
		}
	}
}

func TestQQIngressWorkerOTLP(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	logger := discardLogger()
	service, err := application.NewService(repo, logger)
	if err != nil {
		t.Fatal(err)
	}

	var spans []*otlptrace.Span
	var mu sync.Mutex
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/public/otel/v1/traces" {
			t.Errorf("unexpected OTLP request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		var payload collector.ExportTraceServiceRequest
		if err != nil || proto.Unmarshal(body, &payload) != nil {
			t.Error("invalid OTLP protobuf")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if requests.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, resource := range payload.GetResourceSpans() {
			for _, scope := range resource.GetScopeSpans() {
				spans = append(spans, scope.GetSpans()...)
			}
		}
	}))
	defer server.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_COMPRESSION", "none")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "")
	previous := otel.GetTracerProvider()
	telemetry, err := observability.Setup(context.Background(), observability.Config{
		BaseURL: server.URL, PublicKey: "fixture-public", SecretKey: "fixture-secret", Dashboard: true, ExportRawContent: true,
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = telemetry.Shutdown(shutdownCtx)
		otel.SetTracerProvider(previous)
		_, _ = observability.Setup(context.Background(), observability.Config{}, logger)
	}()

	const text = "来自 QQ 的测试消息"
	const untrusted = "forged observation"
	bot := obdomain.BotID(time.Now().UnixNano())
	event := groupEvent(200, bot)
	event.RawMessage = untrusted
	event.Segments = []obdomain.Segment{obdomain.Text(text)}
	const foreignParent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	event.Extra = map[string]any{"traceparent": foreignParent, "langfuse.observation.input": untrusted}
	parent := observability.TraceContext{TraceParent: foreignParent}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ingressCtx := parent.Restore(ctx)
	auth := &fakeAuthorizer{policies: map[string]scopedomain.Policy{
		scopedomainScopeKey(int64(bot), "group", int64(event.GroupID)): {Enabled: true, StoreMessages: true},
	}}
	ingress, err := NewIngress(service, auth, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := ingress.Handle(ingressCtx, bot, event); err != nil {
		t.Fatal(err)
	}
	event.Segments = []obdomain.Segment{obdomain.Text(untrusted)}
	if err := ingress.Handle(ingressCtx, bot, event); err != nil {
		t.Fatal(err)
	}
	if err := ingress.Handle(ingressCtx, bot+1, event); err != nil {
		t.Fatal(err)
	}

	var jobID int64
	var persisted string
	if err := pool.QueryRow(ctx, `SELECT j.id, j.traceparent FROM message_jobs j JOIN messages m ON j.incoming_message_id = m.id WHERE m.bot_id = $1`, int64(bot)).Scan(&jobID, &persisted); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE bot_id IN ($1, $2)`, int64(bot), int64(bot+1)).Scan(&count); err != nil || count != 1 {
		t.Fatalf("ingress rows = %d, err = %v", count, err)
	}
	worker, err := NewWorker(repo, newTrackingProcessor(nil), WorkerOptions{PollInterval: 5 * time.Millisecond}, logger)
	if err != nil {
		t.Fatal(err)
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- worker.Run(workerCtx) }()
	defer func() {
		if done != nil {
			stopWorker()
			<-done
		}
	}()
	waitFor(t, func() bool {
		status, _, _ := jobState(t, pool, jobID)
		return status == "done"
	})
	stopWorker()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	done = nil
	if err := telemetry.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if requests.Load() < 2 {
		t.Fatal("collector did not observe the transient-error retry")
	}
	stored := trace.SpanContextFromContext((observability.TraceContext{TraceParent: persisted}).Restore(ctx))
	foreign := trace.SpanContextFromContext(ingressCtx).TraceID()
	storedTraceID, storedSpanID := stored.TraceID(), stored.SpanID()
	seen := map[string]*otlptrace.Span{}
	for _, span := range spans {
		if bytes.Contains([]byte(span.String()), []byte(untrusted)) || bytes.Equal(span.GetTraceId(), foreign[:]) {
			t.Fatalf("untrusted payload or trace context reached OTLP span %s", span.GetName())
		}
		if !bytes.Equal(span.GetTraceId(), storedTraceID[:]) {
			continue
		}
		if seen[span.GetName()] != nil {
			t.Fatalf("span exported more than once: %s", span.GetName())
		}
		seen[span.GetName()] = span
	}
	receive, producer, consumer := seen["nagi.message.receive"], seen["nagi.message.persist"], seen["nagi.message.process"]
	if !stored.IsValid() || receive == nil || producer == nil || consumer == nil || len(receive.GetParentSpanId()) != 0 ||
		producer.GetKind() != otlptrace.Span_SPAN_KIND_PRODUCER || !bytes.Equal(producer.GetSpanId(), storedSpanID[:]) ||
		!bytes.Equal(producer.GetParentSpanId(), receive.GetSpanId()) ||
		consumer.GetKind() != otlptrace.Span_SPAN_KIND_CONSUMER || !bytes.Equal(consumer.GetParentSpanId(), producer.GetSpanId()) {
		t.Fatalf("broken OTLP ancestry for job %d: %v", jobID, seen)
	}
	for _, span := range []*otlptrace.Span{receive, consumer} {
		var input struct{ Text string }
		var traceName string
		for _, attr := range span.GetAttributes() {
			switch attr.GetKey() {
			case "langfuse.observation.input":
				if err := json.Unmarshal([]byte(attr.GetValue().GetStringValue()), &input); err != nil {
					t.Fatal(err)
				}
			case observability.TraceNameKey:
				traceName = attr.GetValue().GetStringValue()
			}
		}
		if input.Text != text || traceName != receive.GetName() {
			t.Fatalf("%s input text = %q, trace name = %q, want %q and %q", span.GetName(), input.Text, traceName, text, receive.GetName())
		}
	}
}

func TestClaimReadyJobsGroupWaitOrder(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, state := range []string{"open", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			base := time.Now().UnixNano()
			input := domain.IngestInput{BotID: 991001, Kind: domain.KindGroup, TargetID: base, PlatformMessageID: base, SenderID: 991004, Text: "A"}
			a, err := repo.Ingest(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			input.PlatformMessageID++
			input.Text = "B"
			b, err := repo.Ingest(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM message_jobs WHERE id IN ($1,$2)`, a.JobID, b.JobID) })
			claim := func(want int64) string {
				t.Helper()
				jobs, err := repo.ClaimReadyJobs(ctx, 500)
				if err != nil {
					t.Fatal(err)
				}
				for _, job := range jobs {
					if job.ConversationID == a.ConversationID {
						if job.ID != want {
							t.Fatalf("claimed %d, want %d", job.ID, want)
						}
						return job.ClaimToken
					}
				}
				if want != 0 {
					t.Fatalf("no group job claimed, want %d", want)
				}
				return ""
			}
			due := func() {
				t.Helper()
				if _, err := pool.Exec(ctx, `UPDATE message_jobs SET next_run_at=now() WHERE id=$1`, a.JobID); err != nil {
					t.Fatal(err)
				}
			}
			until := time.Now().Add(time.Hour)
			token := claim(a.JobID)
			if _, err := pool.Exec(ctx, `INSERT INTO intent_requests (id,bot_id,conversation_id,origin_job_id,scope_type,scope_id,wait_expires_at)
				VALUES (gen_random_uuid(),$1,$2,$3,'group',$4,$5)`, input.BotID, a.ConversationID, a.JobID, input.TargetID, until); err != nil {
				t.Fatal(err)
			}
			if err := repo.FailJob(ctx, a.JobID, "retry", time.Hour, 3, token); err != nil {
				t.Fatal(err)
			}
			claim(0)
			due()
			if err := repo.RescheduleJob(ctx, a.JobID, claim(a.JobID), until); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `UPDATE intent_requests SET state=$2 WHERE origin_job_id=$1`, a.JobID, state); err != nil {
				t.Fatal(err)
			}
			if err := repo.CompleteJob(ctx, b.JobID, claim(b.JobID)); err != nil {
				t.Fatal(err)
			}
			due()
			claim(a.JobID)
		})
	}
}

// TestClaimReadyJobsExclusiveAndRecovery verifies that a claimed job is not
// handed out twice, and that RecoverStaleJobs makes it claimable again.
// TestClaimReadyJobsExclusiveAndRecovery 验证任务不会被重复认领，
// 且 RecoverStaleJobs 能让遗留任务重新可认领。
func TestClaimReadyJobsExclusiveAndRecovery(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	base := time.Now().UnixNano()
	const botID, senderID = 992001, 992004
	ingest, err := repo.Ingest(ctx, domain.IngestInput{
		BotID: botID, Kind: domain.KindGroup, TargetID: base % 1_000_000_000,
		PlatformMessageID: base, SenderID: senderID, Text: "认领测试",
	})
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}

	contains := func(jobs []domain.Job, id int64) bool {
		for _, j := range jobs {
			if j.ID == id {
				return true
			}
		}
		return false
	}

	first, err := repo.ClaimReadyJobs(ctx, 50)
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	if !contains(first, ingest.JobID) {
		t.Fatalf("job %d not claimed on first pass", ingest.JobID)
	}

	second, err := repo.ClaimReadyJobs(ctx, 50)
	if err != nil {
		t.Fatalf("second claim: %v", err)
	}
	if contains(second, ingest.JobID) {
		t.Fatalf("processing job %d must not be claimed again", ingest.JobID)
	}

	if _, err := pool.Exec(context.Background(), "UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE status='processing'"); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecoverStaleJobs(ctx); err != nil {
		t.Fatalf("recover stale jobs: %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE message_jobs SET next_run_at=clock_timestamp() WHERE status='pending'"); err != nil {
		t.Fatal(err)
	}
	third, err := repo.ClaimReadyJobs(ctx, 50)
	if err != nil {
		t.Fatalf("claim after recovery: %v", err)
	}
	if !contains(third, ingest.JobID) {
		t.Fatalf("recovered job %d must be claimable again", ingest.JobID)
	}

	if err := repo.CompleteJob(ctx, ingest.JobID, dbtest.Claim(t, pool, ingest.JobID)); err != nil {
		t.Fatalf("complete job: %v", err)
	}
}

// TestClaimReadyJobsConcurrentExclusive verifies that concurrent claimers never
// receive the same job.
// TestClaimReadyJobsConcurrentExclusive 验证并发认领者不会拿到同一个任务。
func TestClaimReadyJobsConcurrentExclusive(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	base := time.Now().UnixNano()
	const botID, senderID, total = 992002, 992005, 8
	want := make(map[int64]bool, total)
	for i := 0; i < total; i++ {
		res, err := repo.Ingest(ctx, domain.IngestInput{
			BotID: botID, Kind: domain.KindGroup, TargetID: base%1_000_000_000 + int64(i),
			PlatformMessageID: base + int64(i), SenderID: senderID, Text: "并发认领",
		})
		if err != nil {
			t.Fatalf("ingest %d: %v", i, err)
		}
		want[res.JobID] = false
	}

	var (
		mu      sync.Mutex
		claimed = make(map[int64]int, total)
		issue   []string
	)
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				jobs, err := repo.ClaimReadyJobs(ctx, 2)
				if err != nil {
					mu.Lock()
					issue = append(issue, err.Error())
					mu.Unlock()
					return
				}
				if len(jobs) == 0 {
					return
				}
				for _, j := range jobs {
					mu.Lock()
					claimed[j.ID]++
					if claimed[j.ID] > 1 {
						issue = append(issue, fmt.Sprintf("job %d claimed twice", j.ID))
					}
					mu.Unlock()
					if err := repo.CompleteJob(ctx, j.ID, dbtest.Claim(t, pool, j.ID)); err != nil {
						mu.Lock()
						issue = append(issue, err.Error())
						mu.Unlock()
					}
				}
			}
		}()
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(issue) != 0 {
		t.Fatalf("claim issues: %v", issue)
	}
	for id := range want {
		if claimed[id] != 1 {
			t.Fatalf("job %d claimed %d times, want 1", id, claimed[id])
		}
	}
}

// TestClaimReadyJobsIsolatesPoisonSegments verifies that a message with corrupt
// segment JSON fails alone without blocking the rest of the batch.
// TestClaimReadyJobsIsolatesPoisonSegments 验证损坏的 segments 只让该任务失败，
// 不阻塞整批认领。
func TestClaimReadyJobsIsolatesPoisonSegments(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	base := time.Now().UnixNano()
	res, err := repo.Ingest(ctx, domain.IngestInput{
		BotID: 992003, Kind: domain.KindPrivate, TargetID: base % 1_000_000_000,
		PlatformMessageID: base, SenderID: 992006, Text: "毒丸测试",
	})
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	// Valid JSON with a shape decodeSegments rejects: a number where the
	// segment type string belongs.
	// 合法 JSON 但结构不符合 decodeSegments 约定：类型字段是数字。
	if _, err := pool.Exec(ctx,
		`UPDATE messages SET segments = '[{"type": 5}]'::jsonb WHERE id = $1`, res.MessageID,
	); err != nil {
		t.Fatalf("corrupt segments: %v", err)
	}

	if _, err := repo.ClaimReadyJobs(ctx, 50); err != nil {
		t.Fatalf("claim with poison row must not fail the batch: %v", err)
	}
	var status, code string
	if err := pool.QueryRow(ctx,
		`SELECT status, COALESCE(last_error_code, '') FROM message_jobs WHERE id = $1`, res.JobID,
	).Scan(&status, &code); err != nil {
		t.Fatalf("query job: %v", err)
	}
	if status != "failed" || code != "bad_message_data" {
		t.Fatalf("poison job status=%q code=%q, want failed/bad_message_data", status, code)
	}
}

// TestRecordOutgoingStoresPlatformMessageID verifies that the receipt id and
// sent status of a bot reply are persisted for later reply-to-bot matching.
// TestRecordOutgoingStoresPlatformMessageID 验证机器人回复的回执 ID 与发送状态
// 被持久化，供后续引用判定匹配。
func TestRecordOutgoingStoresPlatformMessageID(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	base := time.Now().UnixNano()
	const botID, senderID, receiptID = 992004, 992007, 424242
	res, err := repo.Ingest(ctx, domain.IngestInput{
		BotID: botID, Kind: domain.KindGroup, TargetID: base % 1_000_000_000,
		PlatformMessageID: base, SenderID: senderID, Text: "回执测试",
	})
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if err := repo.RecordOutgoing(ctx, res.ConversationID, botID, "测试回复", receiptID, "sent", ""); err != nil {
		t.Fatalf("record outgoing: %v", err)
	}

	var id, platformID int64
	var direction, sentStatus, text string
	if err := pool.QueryRow(ctx, `
		SELECT id, COALESCE(platform_message_id, 0), direction, COALESCE(sent_status, ''), text_content
		FROM messages WHERE conversation_id = $1 AND direction = 'outgoing'
	`, res.ConversationID).Scan(&id, &platformID, &direction, &sentStatus, &text); err != nil {
		t.Fatalf("query outgoing message: %v", err)
	}
	if platformID != receiptID || sentStatus != "sent" || text != "测试回复" || direction != "outgoing" {
		t.Fatalf("outgoing message id=%d platform=%d status=%q text=%q direction=%q",
			id, platformID, sentStatus, text, direction)
	}

	// The recorded reply must surface in recent history as a bot message so
	// cooldown and reply-to-bot rules can use it.
	// 已记录回复必须出现在最近历史中且标记为机器人消息。
	msgs, err := repo.RecentMessages(ctx, res.ConversationID, 10)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("recent messages: len=%d err=%v", len(msgs), err)
	}
	if msgs[1].Direction != domain.Outgoing || msgs[1].PlatformMessageID != receiptID {
		t.Fatalf("history message = %+v", msgs[1])
	}
}

// ingestAndClaim creates one job and claims it so it is in the processing state.
// The job is removed when the test ends: a leftover pending job would change the
// ready set every other test in this shared database sees.
// ingestAndClaim 创建一个任务并认领，使其处于处理中状态。
// 测试结束后删除该任务：遗留的待处理任务会改变共享测试库中其他测试看到的就绪集合。
func ingestAndClaim(t *testing.T, repo *Repo, botID, senderID int64, text string) domain.IngestResult {
	t.Helper()
	base := time.Now().UnixNano()
	res, err := repo.Ingest(context.Background(), domain.IngestInput{
		BotID: botID, Kind: domain.KindGroup, TargetID: base % 1_000_000_000,
		PlatformMessageID: base, SenderID: senderID, Text: text,
	})
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	t.Cleanup(func() {
		if _, err := repo.pool.Exec(context.Background(),
			`DELETE FROM message_jobs WHERE id = $1`, res.JobID,
		); err != nil {
			t.Logf("cleanup job %d: %v", res.JobID, err)
		}
	})
	jobs, err := repo.ClaimReadyJobs(context.Background(), 500)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	for _, job := range jobs {
		if job.ID == res.JobID {
			return res
		}
	}
	t.Fatalf("job %d was not claimed", res.JobID)
	return domain.IngestResult{}
}

// TestFailJobDoesNotRetryDeliveredJob verifies a job with a delivered record
// fails immediately as partial instead of being requeued.
// TestFailJobDoesNotRetryDeliveredJob 验证已有投递记录的任务直接以 partial
// 失败，而不是重新排队。
func TestFailJobDoesNotRetryDeliveredJob(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	const botID = 994001
	res := ingestAndClaim(t, repo, botID, 994002, "部分成功")
	insertLedgerRecord(t, pool, res.JobID, res.ConversationID, botID, 1, "sent")

	if err := repo.FailJob(context.Background(), res.JobID, "process_error", 5*time.Second, 5, dbtest.Claim(t, pool, res.JobID)); err != nil {
		t.Fatalf("fail job: %v", err)
	}
	status, code, attempts := jobState(t, pool, res.JobID)
	if status != "failed" || code != "partial" || attempts != 1 {
		t.Fatalf("job = %s/%s/%d, want failed/partial/1", status, code, attempts)
	}

	jobs, err := repo.ClaimReadyJobs(context.Background(), 500)
	if err != nil {
		t.Fatalf("claim after failure: %v", err)
	}
	for _, job := range jobs {
		if job.ID == res.JobID {
			t.Fatal("a partially delivered job must never be requeued")
		}
	}
}

// TestFailJobRetriesWithoutDelivery verifies the ordinary retry path is intact.
// TestFailJobRetriesWithoutDelivery 验证没有投递记录时保留原有重试行为。
func TestFailJobRetriesWithoutDelivery(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	res := ingestAndClaim(t, repo, 994003, 994004, "普通失败")

	if err := repo.FailJob(context.Background(), res.JobID, "process_error", 5*time.Second, 5, dbtest.Claim(t, pool, res.JobID)); err != nil {
		t.Fatalf("fail job: %v", err)
	}
	status, code, attempts := jobState(t, pool, res.JobID)
	if status != "pending" || code != "process_error" || attempts != 1 {
		t.Fatalf("job = %s/%s/%d, want pending/process_error/1", status, code, attempts)
	}
}

// TestRecoverStaleJobsPartitionsByLedger verifies startup recovery converts
// sending records to unknown, fails delivered jobs and requeues the rest.
// TestRecoverStaleJobsPartitionsByLedger 验证启动恢复把 sending 记录改为
// unknown、让已投递任务失败，其余任务重新排队。
func TestRecoverStaleJobsPartitionsByLedger(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	const botID = 994005
	sendingJob := ingestAndClaim(t, repo, botID, 994006, "发送中重启")
	sendingRecord := insertLedgerRecord(t, pool, sendingJob.JobID, sendingJob.ConversationID, botID, 1, "sending")
	deliveredJob := ingestAndClaim(t, repo, botID, 994007, "已投递重启")
	deliveredRecord := insertLedgerRecord(t, pool, deliveredJob.JobID, deliveredJob.ConversationID, botID, 1, "sent")
	cleanJob := ingestAndClaim(t, repo, botID, 994008, "未发送重启")

	if _, err := pool.Exec(context.Background(), "UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE status='processing'"); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecoverStaleJobs(context.Background()); err != nil {
		t.Fatalf("recover stale jobs: %v", err)
	}

	assertLedger := func(id, wantStatus, wantCode string) {
		t.Helper()
		var status, code string
		if err := pool.QueryRow(context.Background(),
			`SELECT status, COALESCE(error_code, '') FROM agent_outbound_messages WHERE id = $1`, id,
		).Scan(&status, &code); err != nil {
			t.Fatalf("read ledger %s: %v", id, err)
		}
		if status != wantStatus || code != wantCode {
			t.Fatalf("ledger %s = %s/%s, want %s/%s", id, status, code, wantStatus, wantCode)
		}
	}
	assertLedger(sendingRecord, "unknown", "lease_expired")
	assertLedger(deliveredRecord, "sent", "")

	if status, code, _ := jobState(t, pool, sendingJob.JobID); status != "failed" || code != "partial" {
		t.Fatalf("sending job = %s/%s, want failed/partial", status, code)
	}
	if status, code, _ := jobState(t, pool, deliveredJob.JobID); status != "failed" || code != "partial" {
		t.Fatalf("delivered job = %s/%s, want failed/partial", status, code)
	}
	if status, code, _ := jobState(t, pool, cleanJob.JobID); status != "pending" || code != "lease_expired" {
		t.Fatalf("clean job = %s/%s, want pending/empty", status, code)
	}
}

// TestFailJobDoesNotRetryInFlightSend verifies an unsettled sending record also
// blocks retries: its outcome is unknown, so replaying it could duplicate a
// message that is already visible.
// TestFailJobDoesNotRetryInFlightSend 验证未落定的 sending 记录同样阻止重试：
// 其结果不明，重放可能重复已对用户可见的消息。
func TestFailJobDoesNotRetryInFlightSend(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	const botID = 994009
	res := ingestAndClaim(t, repo, botID, 994010, "发送中失败")
	insertLedgerRecord(t, pool, res.JobID, res.ConversationID, botID, 1, "sending")

	if err := repo.FailJob(context.Background(), res.JobID, "panic", 5*time.Second, 5, dbtest.Claim(t, pool, res.JobID)); err != nil {
		t.Fatalf("fail job: %v", err)
	}
	if status, code, _ := jobState(t, pool, res.JobID); status != "failed" || code != "partial" {
		t.Fatalf("job = %s/%s, want failed/partial", status, code)
	}
}

func TestRecoveryDoesNotReplayFailedPlatformAttempt(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	job := ingestAndClaim(t, repo, 994015, 994016, "明确失败后崩溃")
	insertLedgerRecord(t, pool, job.JobID, job.ConversationID, 994015, 1, "failed")
	if _, err := pool.Exec(context.Background(), "UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE status='processing'"); err != nil {
		t.Fatal(err)
	}
	if err = repo.RecoverStaleJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := jobState(t, pool, job.JobID); status != "failed" {
		t.Fatalf("attempted job replayed: %s", status)
	}
}

func TestReconcileOutgoingUsesEffectiveDefaultPolicy(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cases := []struct {
		name               string
		defaultEnabled     bool
		defaultStore       bool
		independent        bool
		independentEnabled bool
		independentStore   bool
		want               int
	}{
		{"default permits", true, true, false, false, false, 1},
		{"default denies", false, true, false, false, false, 0},
		{"independent denies", true, true, true, false, true, 0},
		{"independent forbids storage", true, true, true, true, false, 0},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			botID := int64(991670 + i)
			targetID := int64(900 + i)
			input, err := repo.Ingest(ctx, domain.IngestInput{BotID: botID, Kind: domain.KindPrivate, TargetID: targetID, SenderID: 991686, PlatformMessageID: time.Now().UnixNano(), Text: "history repair"})
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Exec(ctx, "DELETE FROM scope_policies WHERE bot_id=$1", botID)
			if _, err := pool.Exec(ctx, "INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages) VALUES($1,'private',0,$2,$3)", botID, tc.defaultEnabled, tc.defaultStore); err != nil {
				t.Fatal(err)
			}
			if tc.independent {
				if _, err := pool.Exec(ctx, "INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages) VALUES($1,'private',$2,$3,$4)", botID, targetID, tc.independentEnabled, tc.independentStore); err != nil {
					t.Fatal(err)
				}
			}
			recordID := insertLedgerRecord(t, pool, input.JobID, input.ConversationID, botID, 1, "sent")
			if err := repo.ReconcileOutgoing(ctx); err != nil {
				t.Fatal(err)
			}
			if err := repo.ReconcileOutgoing(ctx); err != nil {
				t.Fatal(err)
			}
			var count int
			if err := pool.QueryRow(ctx, "SELECT count(*) FROM messages WHERE outbound_id=$1", recordID).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != tc.want {
				t.Fatalf("reconciled count=%d want=%d", count, tc.want)
			}
		})
	}
}

func TestReplyActivityExcludesFailedAndCountsUncertainDeliveryOnce(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const botID = 991690
	input, err := repo.Ingest(ctx, domain.IngestInput{BotID: botID, Kind: domain.KindPrivate, TargetID: time.Now().UnixNano() % 1_000_000_000, SenderID: 991691, PlatformMessageID: time.Now().UnixNano(), Text: "delivery activity"})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, "DELETE FROM message_jobs WHERE id=$1", input.JobID)
	if err := repo.RecordOutgoing(ctx, input.ConversationID, botID, "failed", 0, "failed", ""); err != nil {
		t.Fatal(err)
	}
	last, count, err := repo.BotReplyMeta(ctx, input.ConversationID)
	if err != nil || !last.IsZero() || count != 0 {
		t.Fatalf("failed send consumed activity: %v %d %v", last, count, err)
	}
	unknown := insertLedgerRecord(t, pool, input.JobID, input.ConversationID, botID, 1, "unknown")
	last, count, err = repo.BotReplyMeta(ctx, input.ConversationID)
	if err != nil || last.IsZero() || count != 1 {
		t.Fatalf("uncertain delivery was not counted: %v %d %v", last, count, err)
	}
	claim := dbtest.Claim(t, pool, input.JobID)
	if _, err := pool.Exec(ctx, "UPDATE agent_outbound_messages SET claim_token=$2::uuid WHERE id=$1", unknown, claim); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecordOutgoing(ctx, input.ConversationID, botID, "unknown", 0, "unknown", unknown, claim); err != nil {
		t.Fatal(err)
	}
	_, count, err = repo.BotReplyMeta(ctx, input.ConversationID)
	if err != nil || count != 1 {
		t.Fatalf("ledger and history double counted: %d %v", count, err)
	}
	insertLedgerRecord(t, pool, input.JobID, input.ConversationID, botID, 2, "sent")
	insertLedgerRecord(t, pool, input.JobID, input.ConversationID, botID, 3, "prepared")
	failed := insertLedgerRecord(t, pool, input.JobID, input.ConversationID, botID, 4, "failed")
	if _, err := pool.Exec(ctx, "UPDATE agent_outbound_messages SET updated_at=now()+interval '1 hour' WHERE id=$1", failed); err != nil {
		t.Fatal(err)
	}
	last, count, err = repo.BotReplyMeta(ctx, input.ConversationID)
	if err != nil || count != 3 || last.After(time.Now().Add(time.Minute)) {
		t.Fatalf("failed/inflight activity incorrect: %v %d %v", last, count, err)
	}
	if err := repo.RecordOutgoing(ctx, input.ConversationID, botID, "legacy sent", 778899, "sent", ""); err != nil {
		t.Fatal(err)
	}
	_, count, err = repo.BotReplyMeta(ctx, input.ConversationID)
	if err != nil || count != 4 {
		t.Fatalf("legacy sent activity lost: %d %v", count, err)
	}
}

// TestPurgeBeforeDeletesExpiredMessagesAndJobs verifies the retention sweep
// removes an expired message together with its job, while fresh rows survive.
// TestPurgeBeforeDeletesExpiredMessagesAndJobs 验证留存清理会连同任务一起删除
// 过期消息，而未过期消息保持不动。
func TestPurgeBeforeDeletesExpiredMessagesAndJobs(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	base := time.Now().UnixNano()
	const botID, senderID = 991003, 991007
	target := base % 1_000_000_000
	old, err := repo.Ingest(ctx, domain.IngestInput{
		BotID: botID, Kind: domain.KindGroup, TargetID: target,
		PlatformMessageID: base, SenderID: senderID, Text: "过期消息",
		Segments: []obdomain.Segment{obdomain.Text("过期消息")},
	})
	if err != nil {
		t.Fatalf("ingest expired: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE messages SET created_at = now() - interval '40 days' WHERE id = $1`, old.MessageID,
	); err != nil {
		t.Fatalf("age message: %v", err)
	}
	cutoff := time.Now().AddDate(0, 0, -30)
	if _, err := repo.PurgeBefore(ctx, cutoff, 100_000); err != nil {
		t.Fatalf("purge: %v", err)
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE id = $1)`, old.MessageID).Scan(&exists); err != nil {
		t.Fatalf("read message: %v", err)
	}
	if exists {
		t.Fatal("expired message survived the sweep")
	}
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM message_jobs WHERE id = $1)`, old.JobID).Scan(&exists); err != nil {
		t.Fatalf("read job: %v", err)
	}
	if exists {
		t.Fatal("expired job survived the sweep")
	}

	fresh, err := repo.Ingest(ctx, domain.IngestInput{
		BotID: botID, Kind: domain.KindGroup, TargetID: target,
		PlatformMessageID: base + 1, SenderID: senderID, Text: "新消息",
		Segments: []obdomain.Segment{obdomain.Text("新消息")},
	})
	if err != nil {
		t.Fatalf("ingest fresh: %v", err)
	}
	if _, err := repo.PurgeBefore(ctx, cutoff, 100_000); err != nil {
		t.Fatalf("second purge: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE id = $1)`, fresh.MessageID).Scan(&exists); err != nil {
		t.Fatalf("read fresh message: %v", err)
	}
	if !exists {
		t.Fatal("fresh message was deleted")
	}
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM message_jobs WHERE id = $1)`, fresh.JobID).Scan(&exists); err != nil {
		t.Fatalf("read fresh job: %v", err)
	}
	if !exists {
		t.Fatal("fresh job was deleted")
	}
}

// TestDecodeSegmentsAcceptsOutboundWireShape covers ledger payloads that store
// node.content as a JSON array instead of the inbound text form; the two write
// paths must decode into the same segment shape.
// TestDecodeSegmentsAcceptsOutboundWireShape 覆盖台账把 node.content 存为数组的情形；
// 两条写入路径必须解码成同一种消息段形态。
func TestDecodeSegmentsAcceptsOutboundWireShape(t *testing.T) {
	raw := []byte(`[{"type":"node","data":{"user_id":"1","nickname":"a","content":[{"type":"text","data":{"text":"hi"}}]}},{"type":"text","data":{"text":"hello"}}]`)
	segs, err := decodeSegments(raw)
	if err != nil {
		t.Fatalf("decode outbound wire shape: %v", err)
	}
	if len(segs) != 2 || segs[1].Type != obdomain.SegText || segs[1].Data["text"] != "hello" {
		t.Fatalf("segments = %#v", segs)
	}
	if segs[0].Data["content"] != `[{"type":"text","data":{"text":"hi"}}]` {
		t.Fatalf("node content = %q", segs[0].Data["content"])
	}
	wired := obdomain.WireSegments(segs)
	data, ok := wired[0]["data"].(map[string]any)
	if !ok {
		t.Fatalf("wire data = %#v", wired[0]["data"])
	}
	if _, ok := data["content"].([]map[string]any); !ok {
		t.Fatalf("node content not restored to array: %#v", data["content"])
	}
}

// TestTranscriptPersistenceChecksCurrentPolicy exercises the atomic authorization check on the real database.
// TestTranscriptPersistenceChecksCurrentPolicy 在真实数据库验证转写落库时的原子授权检查。
func TestTranscriptPersistenceChecksCurrentPolicy(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	base := time.Now().UnixNano() % 1_000_000_000
	for i, tc := range []struct {
		name           string
		enabled, store bool
		mode           string
		allowed        bool
	}{{"allowed", true, true, "intent_based", true}, {"disabled", false, true, "intent_based", false}, {"storage-revoked", true, false, "intent_based", false}, {"observe", true, true, "observe_only", false}} {
		t.Run(tc.name, func(t *testing.T) {
			target := base + int64(i) + 1
			bot := base + 100
			input := domain.IngestInput{BotID: bot, Kind: domain.KindGroup, TargetID: target, PlatformMessageID: target, SenderID: 991004, Text: "original voice", Segments: []obdomain.Segment{{Type: obdomain.SegRecord, Data: map[string]string{"file": "record"}}}}
			got, err := repo.Ingest(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			claim := uuid.NewString()
			if _, err = pool.Exec(ctx, `UPDATE message_jobs SET status='processing',claim_token=$2,lease_expires_at=clock_timestamp()+interval '60 seconds' WHERE id=$1`, got.JobID, claim); err != nil {
				t.Fatal(err)
			}
			if _, err = pool.Exec(ctx, `INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,reply_mode) VALUES($1,'group',$2,$3,$4,$5)`, bot, target, tc.enabled, tc.store, tc.mode); err != nil {
				t.Fatal(err)
			}
			err = repo.SaveTranscript(ctx, got.JobID, claim, "derived transcription")
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed=%v err=%v", tc.allowed, err)
			}
			var text string
			if err = pool.QueryRow(ctx, `SELECT text_content FROM messages WHERE id=$1`, got.MessageID).Scan(&text); err != nil {
				t.Fatal(err)
			}
			want := "original voice"
			if tc.allowed {
				want = "derived transcription"
			}
			if text != want {
				t.Fatalf("stored %q, expected %q", text, want)
			}
			var encoded []byte
			if err = pool.QueryRow(ctx, `SELECT segments FROM messages WHERE id=$1`, got.MessageID).Scan(&encoded); err != nil {
				t.Fatal(err)
			}
			segments, err := decodeSegments(encoded)
			if err != nil {
				t.Fatal(err)
			}
			if (segments[0].Data[media.TranscriptMarker] == "true") != tc.allowed {
				t.Fatal("transcription status differs from persisted success")
			}

			if err = repo.CompleteJob(ctx, got.JobID, claim); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestIngressCannotForgeTranscriptStatus prevents user metadata from suppressing ASR.
// TestIngressCannotForgeTranscriptStatus 验证入站消息不能伪造转写成功状态。
func TestIngressCannotForgeTranscriptStatus(t *testing.T) {
	b, err := encodeSegments([]obdomain.Segment{{Type: obdomain.SegRecord, Data: map[string]string{"file": "voice", media.TranscriptMarker: "true"}}})
	if err != nil {
		t.Fatal(err)
	}
	segments, err := decodeSegments(b)
	if err != nil || segments[0].Data[media.TranscriptMarker] != "" {
		t.Fatal("incoming transcription status was trusted")
	}
}

// TestMessageByIDScopedToBot verifies the narrow source lookup returns only the
// exact message of its bot and reports missing rows after retention deletion.
// TestMessageByIDScopedToBot 验证窄来源查询只返回自身机器人的确切消息，
// 并在留存删除后报告未找到。
func TestMessageByIDScopedToBot(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	const botID = 993001
	platformID := time.Now().UnixNano()
	result, err := repo.Ingest(ctx, domain.IngestInput{
		BotID: botID, Kind: domain.KindGroup, TargetID: 993002,
		PlatformMessageID: platformID, SenderID: 993004, Text: "来源原文",
	})
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if result.Duplicate || result.MessageID == 0 {
		t.Fatalf("ingest did not create a fresh message: %+v", result)
	}
	msg, found, err := repo.MessageByID(ctx, botID, result.MessageID)
	if err != nil || !found || msg.Text != "来源原文" || msg.BotID != botID || msg.ConversationID != result.ConversationID {
		t.Fatalf("source message = %+v found=%v err=%v", msg, found, err)
	}
	if _, found, err := repo.MessageByID(ctx, botID+1, result.MessageID); err != nil || found {
		t.Fatalf("cross-bot source leaked: found=%v err=%v", found, err)
	}
	if _, found, err := repo.MessageByID(ctx, botID, result.MessageID+999999); err != nil || found {
		t.Fatalf("missing source must be unavailable: found=%v err=%v", found, err)
	}
}

func TestHistoryImagesUsesPersistedCurrentScope(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	bot, target, mid := int64(991075), int64(7125), time.Now().UnixNano()
	in := domain.IngestInput{BotID: bot, Kind: domain.KindGroup, TargetID: target, PlatformMessageID: mid, SenderID: 991076, Text: "普通图片", Segments: []obdomain.Segment{obdomain.Text("普通图片"), {Type: obdomain.SegImage, Data: map[string]string{"file": "fixture-image"}}}}
	stored, err := repo.Ingest(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read) VALUES($1,'group',$2,true,true,true) ON CONFLICT(bot_id,scope_type,scope_id) DO UPDATE SET allow_history_read=true`, bot, target); err != nil {
		t.Fatal(err)
	}
	parts, err := repo.HistoryImages(ctx, bot, stored.ConversationID, "group", target, mid)
	if err != nil || len(parts) != 2 || parts[1].Data["file"] != "fixture-image" {
		t.Fatalf("persisted picture: %v %v", parts, err)
	}
	if _, err := repo.HistoryImages(ctx, bot, stored.ConversationID, "group", target+1, mid); err == nil {
		t.Fatal("unmatched scope supplied an attachment")
	}
	if _, err := pool.Exec(ctx, `UPDATE scope_policies SET allow_history_read=false WHERE bot_id=$1 AND scope_type='group' AND scope_id=$2`, bot, target); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.HistoryImages(ctx, bot, stored.ConversationID, "group", target, mid); err == nil {
		t.Fatal("disabled history supplied an attachment")
	}
}
