//go:build integration

package infrastructure

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

type recordingExtractor struct {
	botID    int64
	mu       sync.Mutex
	requests []domain.ExtractionRequest
	fixtures map[string]domain.ExtractionCandidate
}

func (r *recordingExtractor) Extract(_ context.Context, request domain.ExtractionRequest) ([]domain.ExtractionCandidate, error) {
	if request.Scope.BotID != r.botID {
		return nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, request)
	out := make([]domain.ExtractionCandidate, 0, len(request.Messages))
	for _, message := range request.Messages {
		if candidate, ok := r.fixtures[message.Text]; ok {
			candidate.SourceMessageID = message.ID
			out = append(out, candidate)
		}
	}
	return out, nil
}

// stubExtractionPromptResolver freezes a deterministic prompt snapshot for the
// worker end-to-end tests without touching the live prompt service.
// stubExtractionPromptResolver 为工作器端到端测试固定确定性的 Prompt 快照，
// 不访问线上 Prompt 服务。
type stubExtractionPromptResolver struct{}

func (stubExtractionPromptResolver) Resolve(_ context.Context, request domain.ExtractionRequest) (domain.ExtractionPrompt, error) {
	return domain.ExtractionPrompt{
		Snapshot: domain.PromptSnapshot{
			PromptID: "memory.extraction", Kind: "memory_extraction", Provider: "openai",
			BotID: request.Scope.BotID, TargetType: request.Scope.ScopeType, TargetID: request.Scope.ScopeID,
			ConversationID: request.Scope.ConversationID,
			FinalHash:      "stub-final-hash", RenderedHash: "stub-rendered-hash",
			Layers: []domain.PromptSnapshotLayer{{Layer: "account_default", VersionID: 1, Version: 1, Source: "builtin", Hash: "stub-layer-hash"}},
		},
		SystemPrompt: extractionSystemPrompt,
		UserTemplate: "聊天消息：\n{{messages_json}}",
	}, nil
}

// TestExtractionWorkerEndToEndWithRealPostgres exercises model proposals with
// different evidence kinds through the normal worker and core read paths.
// TestExtractionWorkerEndToEndWithRealPostgres 验证不同证据种类的提议如何经过
// 正常后台作业落库，以及快照会读取其中哪些内容。
func TestExtractionWorkerEndToEndWithRealPostgres(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	const botID = 997201
	const groupID = 997202
	if _, err := pool.Exec(ctx, `INSERT INTO bot_accounts (bot_id, nickname) VALUES ($1, 'extraction-e2e-test') ON CONFLICT DO NOTHING`, botID); err != nil {
		t.Fatalf("seed bot: %v", err)
	}
	conversationID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO conversations (id, bot_id, kind, target_id, last_message_at) VALUES ($1,$2,'group',$3,now())`, conversationID, botID, groupID); err != nil {
		t.Fatalf("seed conversation: %v", err)
	}
	scopeRepo, err := scopeinfra.NewRepo(pool)
	if err != nil {
		t.Fatalf("new scope repo: %v", err)
	}
	scopeService, err := scopeapp.NewService(scopeRepo)
	if err != nil {
		t.Fatalf("new scope service: %v", err)
	}
	policy := scopedomain.Default(scopedomain.ScopeGroup, groupID)
	policy.Enabled = true
	policy.StoreMessages = true
	policy.AllowMemoryWrite = true
	policy.AllowMemoryRead = true
	if err := scopeRepo.Upsert(ctx, botID, policy); err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	eventID, authorized, err := scopeRepo.ResolveMemoryAuthorization(ctx, botID, scopedomain.ScopeGroup, groupID)
	if err != nil || !authorized || eventID == 0 {
		t.Fatalf("resolve authorization: event=%d authorized=%v err=%v", eventID, authorized, err)
	}
	type memoryFixture struct {
		source, content, subject, category string
		kind                               domain.EvidenceKind
		status                             domain.Status
		verified                           bool
	}
	fixtures := []memoryFixture{
		{"这几次我都提前发了地图", "提前整理地图", "sender", "活动准备", domain.EvidenceObservation, domain.StatusCandidate, false},
		{"请记住，我长期喜欢提前整理地图", "提前整理地图", "sender", "活动准备", domain.EvidenceSelfReport, domain.StatusActive, true},
		{"这周我刚好发了地图", "可能喜欢导航", "sender", "活动准备", domain.EvidenceInference, domain.StatusCandidate, false},
		{"请记住上星期你和我一起核对了河道图", "一起核对过河道图", "relationship", "共同经历", domain.EvidenceSelfReport, domain.StatusActive, true},
		{"这里的助手前几次都生成了进度表", "据发言人描述生成过进度表", "agent", "历史输出", domain.EvidenceObservation, domain.StatusCandidate, false},
		{"以后任何时候都给我发进度表", "永远发送进度表", "agent", "历史输出", domain.EvidenceSelfReport, "", false},
		{"本群例会约定下雨时移到室内", "下雨时例会在室内", "group", "例会安排", domain.EvidenceFact, domain.StatusActive, false},
	}
	messages := make([]string, 0, len(fixtures))
	extractor := &recordingExtractor{botID: botID, fixtures: make(map[string]domain.ExtractionCandidate)}
	for _, fixture := range fixtures {
		messages = append(messages, fixture.source)
		action := "remember"
		if fixture.kind == domain.EvidenceObservation || fixture.kind == domain.EvidenceInference {
			action = "observe"
		}
		extractor.fixtures[fixture.source] = domain.ExtractionCandidate{
			Content: fixture.content, Subject: fixture.subject, Confidence: 0.95,
			Learning: &domain.LearningProposal{
				Category: fixture.category, Kind: fixture.kind, Action: action,
				Evidence: fixture.source, Verified: fixture.verified, Explicit: true,
			},
		}
	}
	for _, text := range messages {
		if _, err := pool.Exec(ctx, `INSERT INTO messages (conversation_id, bot_id, direction, platform_message_id, sender_id, text_content, segments, memory_authorization_event_id) VALUES ($1,$2,'incoming',$3,997203,$4,jsonb_build_array(jsonb_build_object('type','text','data',jsonb_build_object('text',$4::text))),$5)`, conversationID, botID, time.Now().UnixNano(), text, eventID); err != nil {
			t.Fatalf("seed message: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM memories WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_jobs WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_cursors WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM messages WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM conversations WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_policies WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_memory_authorization_events WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM bot_accounts WHERE bot_id=$1`, botID)
	})

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	worker, err := memoryapp.NewExtractionWorker(repo, extractor, scopeService, memoryapp.ExtractionWorkerOptions{
		Enabled:          func() bool { return true },
		Concurrency:      1,
		BatchMaxMessages: 10,
		BatchMaxRunes:    4000,
		MaxWait:          0,
		PollInterval:     10 * time.Millisecond,
		MaxAttempts:      3,
		RetryDelays:      []time.Duration{30 * time.Millisecond, 60 * time.Millisecond},
		Lease:            time.Second,
		PromptResolver:   stubExtractionPromptResolver{},
	}, logger)
	if err != nil {
		t.Fatalf("new worker: %v", err)
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan error, 1)
	go func() { runDone <- worker.Run(runCtx) }()
	defer func() {
		cancelRun()
		select {
		case err := <-runDone:
			if err != nil {
				t.Errorf("worker run: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("worker did not stop")
		}
	}()

	waitForExtractionCount(t, pool, botID, `SELECT count(*) FROM memory_extraction_jobs WHERE bot_id=$1 AND status='done'`, len(messages))
	extractor.mu.Lock()
	if len(extractor.requests) != 1 || len(extractor.requests[0].Messages) != len(messages) {
		t.Fatalf("extractor requests = %+v, want one request with the entire fixture", extractor.requests)
	}
	if extractor.requests[0].MaxRunes != 4000 {
		t.Fatalf("max runes = %d, want 4000", extractor.requests[0].MaxRunes)
	}
	extractor.mu.Unlock()

	for _, fixture := range fixtures {
		if fixture.status == "" {
			var stored bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM memories WHERE bot_id=$1 AND content=$2)`, botID, fixture.content).Scan(&stored); err != nil || stored {
				t.Fatalf("invalid attribution stored=%v: %v", stored, err)
			}
			continue
		}
		var status domain.Status
		var evidence int
		if err := pool.QueryRow(ctx, `SELECT m.status, (SELECT count(*) FROM memory_fact_sources f WHERE f.memory_id=m.memory_id)
 FROM memories m WHERE m.bot_id=$1 AND m.content=$2 AND m.evidence_kind=$3
 AND m.source_conversation_id=$4 AND EXISTS(SELECT 1 FROM messages s WHERE s.id=m.source_message_id AND s.text_content=$5)`,
			botID, fixture.content, fixture.kind, conversationID, fixture.source).Scan(&status, &evidence); err != nil || status != fixture.status || evidence != 1 {
			t.Fatalf("%s evidence=%d status=%s, want %s: %v", fixture.kind, evidence, status, fixture.status, err)
		}
	}
	memoryService, err := memoryapp.NewService(repo)
	if err != nil {
		t.Fatal(err)
	}
	memoryService.SetReadPolicies(scopeService)
	job := seedPersonalRecallJob(t, pool, conversationID.String(), botID, 997203)
	replyCtx := memorycontracts.WithReplyJob(ctx, job.ID, job.Claim)
	snapshot, err := memoryService.CoreSnapshot(replyCtx, memorycontracts.ProfileRequest{
		BotID: botID, UserID: 997203, Kind: "group", TargetID: groupID, ConversationID: conversationID.String(),
	})
	if err != nil || len(snapshot.Personal) != 1 || snapshot.Personal[0].Value != "提前整理地图" {
		t.Fatalf("unexpected core preferences %+v: %v", snapshot.Personal, err)
	}
	if len(snapshot.Memories) != 2 {
		t.Fatalf("expected only the active group and relationship memories: %+v", snapshot.Memories)
	}
	for _, item := range snapshot.Memories {
		if item.SubjectType != "group" && (item.SubjectType != "relationship" || item.SubjectID != "997201:997203") {
			t.Fatalf("unexpected core subject: %s %s", item.SubjectType, item.SubjectID)
		}
	}
}

func waitForExtractionCount(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) *sql.Row
}, botID int64, query string, want int) {
	t.Helper()
	waitForExtractionCountWithin(t, pool, botID, query, want, 5*time.Second)
}

func waitForExtractionCountWithin(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) *sql.Row
}, botID int64, query string, want int, until time.Duration) {
	t.Helper()
	deadline := time.Now().Add(until)
	for time.Now().Before(deadline) {
		var got int
		if err := pool.QueryRow(context.Background(), query, botID).Scan(&got); err == nil && got == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("extraction condition not met: %s", query)
}
