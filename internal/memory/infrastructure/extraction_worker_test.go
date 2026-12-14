//go:build integration

package infrastructure

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

// TestExtractionRepositoryClaimAndFinalize exercises the real database scan,
// job creation, bounded claim, authorization recheck and atomic candidate
// insertion path.
// TestExtractionRepositoryClaimAndFinalize 验证真实数据库上的扫描、建任务、有界认领、
// 授权复核与候选原子落库链路。
func TestExtractionRepositoryClaimAndFinalize(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	const botID = 997001
	const groupID = 997002
	if _, err := pool.Exec(ctx, `INSERT INTO bot_accounts (bot_id, nickname) VALUES ($1, 'extraction-worker-test') ON CONFLICT DO NOTHING`, botID); err != nil {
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
	policy := scopedomain.Default(scopedomain.ScopeGroup, groupID)
	policy.Enabled = true
	policy.StoreMessages = true
	policy.AllowMemoryWrite = true
	if err := scopeRepo.Upsert(ctx, botID, policy); err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	eventID, authorized, err := scopeRepo.ResolveMemoryAuthorization(ctx, botID, scopedomain.ScopeGroup, groupID)
	if err != nil || !authorized || eventID == 0 {
		t.Fatalf("resolve event: id=%d authorized=%v err=%v", eventID, authorized, err)
	}
	messageIDs := make([]int64, 0, 2)
	for _, fixture := range []struct{ text, segments string }{
		{"本群读书会常备乌龙茶", `[{"type":"text","data":{"text":"本群读书会常备乌龙茶"}}]`},
		{"@qxc 最喜欢玩三角洲，你知道嘛", `[{"type":"at","data":{"qq":"997004"}},{"type":"text","data":{"text":" 最喜欢玩三角洲，你知道嘛"}}]`},
	} {
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO messages (conversation_id, bot_id, direction, platform_message_id, sender_id, text_content, segments, memory_authorization_event_id) VALUES ($1,$2,'incoming',$3,997003,$4,$5::jsonb,$6) RETURNING id`, conversationID, botID, time.Now().UnixNano(), fixture.text, fixture.segments, eventID).Scan(&id); err != nil {
			t.Fatalf("seed message: %v", err)
		}
		messageIDs = append(messageIDs, id)
	}
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM memories WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_jobs WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_cursors WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM messages WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM conversations WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_policies WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_memory_authorization_events WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM bot_accounts WHERE bot_id=$1`, botID)
	}()

	scopes, err := repo.ListAuthorizedScopes(ctx, 100)
	if err != nil {
		t.Fatalf("list scopes: %v", err)
	}
	var scope domain.ExtractionScope
	foundScope := false
	for _, item := range scopes {
		if item.BotID == botID && item.ConversationID == conversationID.String() {
			scope = item
			foundScope = true
		}
	}
	if !foundScope || scope.AuthorizationEventID != eventID {
		t.Fatalf("scope = %+v found=%v, want event %d", scope, foundScope, eventID)
	}
	messages, err := repo.ListUnregisteredMessages(ctx, botID, conversationID.String(), eventID, 10)
	if err != nil || len(messages) != 2 {
		t.Fatalf("unregistered messages = %d err=%v", len(messages), err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO system_settings (id,payload,version) VALUES (1,'{"Extraction":{"Enabled":false}}',100)`); err != nil {
		t.Fatalf("seed extraction settings: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM system_settings WHERE id=1 AND version BETWEEN 100 AND 103`)
	}()
	if created, err := repo.CreateExtractionJobs(ctx, scope, messages, 0, 100); err != nil || created != 0 {
		t.Fatalf("paused settings allowed job creation: %d err=%v", created, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE system_settings SET payload='{"Extraction":{"Enabled":true}}',version=101 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if created, err := repo.CreateExtractionJobs(ctx, scope, messages, 0, 101); err != nil || created != 2 {
		t.Fatalf("create jobs = %d err=%v", created, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE system_settings SET payload='{"Extraction":{"Enabled":false}}',version=102 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	options := domain.ExtractionClaimOptions{SettingsRevision: 101, MaxMessages: 10, MaxRunes: 4000, Lease: time.Minute, MaxAttempts: 1}
	if _, found, err := repo.ClaimReadyExtractionBatch(ctx, options); err != nil || found {
		t.Fatalf("stale enabled replica claimed after pause: found=%v err=%v", found, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE system_settings SET payload='{"Extraction":{"Enabled":true}}',version=103 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE memory_extraction_jobs SET attempts=2,round_attempts=2 WHERE bot_id=$1`, botID); err != nil {
		t.Fatal(err)
	}
	options.SettingsRevision = 103
	if _, found, err := repo.ClaimReadyExtractionBatch(ctx, options); err != nil || found {
		t.Fatalf("exhausted automatic retries were claimed: found=%v err=%v", found, err)
	}
	for _, messageID := range messageIDs {
		var jobID, status, reason string
		if err := pool.QueryRow(ctx, `SELECT id::text,status,last_error_code FROM memory_extraction_jobs WHERE message_id=$1`, messageID).Scan(&jobID, &status, &reason); err != nil || status != "failed" || reason != "attempts_exhausted" {
			t.Fatalf("exhausted retry = %s/%s err=%v", status, reason, err)
		}
		if retried, err := repo.RetryExtractionJob(ctx, jobID, 1); err != nil || !retried {
			t.Fatalf("manual retry = %v err=%v", retried, err)
		}
	}
	batch, found, err := repo.ClaimReadyExtractionBatch(ctx, options)
	if err != nil || !found {
		t.Fatalf("claim batch found=%v err=%v", found, err)
	}
	if len(batch.Jobs) != 2 || len(batch.Messages) != 2 || batch.Scope.AuthorizationEventID != eventID {
		t.Fatalf("batch = %+v", batch)
	}
	source := batch.Messages[0]
	subjectID := strconv.FormatInt(groupID, 10)
	candidate := domain.Memory{
		BotID: botID, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(groupID, 10),
		Content: "读书会常备乌龙茶", SourceMessageID: source.ID, SourceSenderID: source.SenderID,
		Source: "message:" + strconv.FormatInt(source.ID, 10), Origin: domain.OriginExtraction,
		SubjectType: domain.SubjectGroup, SubjectID: subjectID,
		Learning:   &domain.LearningProposal{Category: "读书会准备", Kind: domain.EvidenceFact, Action: "remember", Evidence: source.Text},
		Confidence: 0.9, Status: domain.StatusCandidate,
	}
	other := candidate
	other.SourceMessageID = batch.Messages[1].ID
	other.Source = "message:" + strconv.FormatInt(other.SourceMessageID, 10)
	other.Content = "发言人喜欢玩三角洲"
	other.SubjectType, other.SubjectID = domain.SubjectUser, strconv.FormatInt(other.SourceSenderID, 10)
	other.Learning = &domain.LearningProposal{Category: "游戏偏好", Kind: domain.EvidenceSelfReport,
		Action: "remember", Evidence: "最喜欢玩三角洲", Verified: true, Explicit: true}
	result, err := repo.FinalizeExtractionBatch(ctx, batch, []domain.Memory{candidate, other})
	if err != nil || result.Created != 1 || result.Suppressed != 1 {
		t.Fatalf("finalize result = %+v err=%v", result, err)
	}
	var mistaken int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM memories WHERE source_message_id=$1`, other.SourceMessageID).Scan(&mistaken); err != nil || mistaken != 0 {
		t.Fatalf("third-party preference candidates=%d err=%v", mistaken, err)
	}
	var status string
	var origin string
	var sourceMessageID int64
	if err := pool.QueryRow(ctx, `SELECT status, origin, source_message_id FROM memories WHERE bot_id=$1 AND content=$2`, botID, candidate.Content).Scan(&status, &origin, &sourceMessageID); err != nil {
		t.Fatalf("read candidate: %v", err)
	}
	if status != "active" || origin != "extraction" || sourceMessageID != source.ID {
		t.Fatalf("candidate row status=%s origin=%s source=%d", status, origin, sourceMessageID)
	}
	var done int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM memory_extraction_jobs WHERE bot_id=$1 AND status='done'`, botID).Scan(&done); err != nil || done != 2 {
		t.Fatalf("done jobs = %d err=%v", done, err)
	}
}

// TestExtractionClaimCancelsRevokedConversation verifies a claimed candidate
// page is not returned after the scope's memory-write authorization is revoked.
// TestExtractionClaimCancelsRevokedConversation 验证撤权后不会返回可认领批次，
// 且待处理任务被取消。
func TestExtractionClaimCancelsRevokedConversation(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	const botID = 997101
	const groupID = 997102
	if _, err := pool.Exec(ctx, `INSERT INTO bot_accounts (bot_id, nickname) VALUES ($1, 'extraction-revoke-test') ON CONFLICT DO NOTHING`, botID); err != nil {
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
	policy := scopedomain.Default(scopedomain.ScopeGroup, groupID)
	policy.Enabled = true
	policy.StoreMessages = true
	policy.AllowMemoryWrite = true
	if err := scopeRepo.Upsert(ctx, botID, policy); err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	eventID, _, err := scopeRepo.ResolveMemoryAuthorization(ctx, botID, scopedomain.ScopeGroup, groupID)
	if err != nil || eventID == 0 {
		t.Fatalf("resolve event: id=%d err=%v", eventID, err)
	}
	var messageID int64
	if err := pool.QueryRow(ctx, `INSERT INTO messages (conversation_id, bot_id, direction, platform_message_id, sender_id, text_content, segments, memory_authorization_event_id) VALUES ($1,$2,'incoming',9971001,997103,'待撤权消息','[]'::jsonb,$3) RETURNING id`, conversationID, botID, eventID).Scan(&messageID); err != nil {
		t.Fatalf("seed message: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM memories WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_jobs WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM messages WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM conversations WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_policies WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_memory_authorization_events WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM bot_accounts WHERE bot_id=$1`, botID)
	}()
	if _, err := pool.Exec(ctx, `INSERT INTO memory_extraction_jobs (id, bot_id, conversation_id, scope_type, scope_id, message_id, authorization_event_id, status, next_run_at) VALUES ($1,$2,$3::uuid,'group',$4,$5,$6,'pending',now())`, uuid.New(), botID, conversationID, groupID, messageID, eventID); err != nil {
		t.Fatalf("seed job: %v", err)
	}
	policy.AllowMemoryWrite = false
	if err := scopeRepo.Upsert(ctx, botID, policy); err != nil {
		t.Fatalf("revoke policy: %v", err)
	}
	_, found, err := repo.ClaimReadyExtractionBatch(ctx, domain.ExtractionClaimOptions{MaxMessages: 10, MaxRunes: 4000, Lease: time.Minute})
	if err != nil || found {
		t.Fatalf("claim after revoke found=%v err=%v", found, err)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM memory_extraction_jobs WHERE bot_id=$1`, botID).Scan(&status); err != nil {
		t.Fatalf("read job: %v", err)
	}
	if status != "cancelled" {
		t.Fatalf("job status = %s, want cancelled", status)
	}
}

// TestExtractionClaimKeepsConversationBoundary verifies one claim never mixes
// two conversations even when both are authorized under the same template.
// TestExtractionClaimKeepsConversationBoundary 验证即使两个会话继承同一模板，
// 一次认领也不会跨会话混合消息。
func TestExtractionClaimKeepsConversationBoundary(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	const botID = 997301
	scopeRepo, err := scopeinfra.NewRepo(pool)
	if err != nil {
		t.Fatalf("new scope repo: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO bot_accounts (bot_id, nickname) VALUES ($1, 'extraction-boundary-test') ON CONFLICT DO NOTHING`, botID); err != nil {
		t.Fatalf("seed bot: %v", err)
	}
	template := scopedomain.Default(scopedomain.ScopeGroup, 0)
	template.Enabled = true
	template.StoreMessages = true
	template.AllowMemoryWrite = true
	if err := scopeRepo.Upsert(ctx, botID, template); err != nil {
		t.Fatalf("seed template: %v", err)
	}
	eventID, authorized, err := scopeRepo.ResolveMemoryAuthorization(ctx, botID, scopedomain.ScopeGroup, 980001)
	if err != nil || !authorized || eventID == 0 {
		t.Fatalf("resolve template event: event=%d authorized=%v err=%v", eventID, authorized, err)
	}
	conversations := make([]uuid.UUID, 0, 2)
	messages := make([]domain.ExtractionSourceMessage, 0, 2)
	for index, groupID := range []int64{980001, 980002} {
		conversationID := uuid.New()
		conversations = append(conversations, conversationID)
		if _, err := pool.Exec(ctx, `INSERT INTO conversations (id, bot_id, kind, target_id, last_message_at) VALUES ($1,$2,'group',$3,now())`, conversationID, botID, groupID); err != nil {
			t.Fatalf("seed conversation %d: %v", index, err)
		}
		var messageID int64
		if err := pool.QueryRow(ctx, `INSERT INTO messages (conversation_id, bot_id, direction, platform_message_id, sender_id, text_content, segments, memory_authorization_event_id) VALUES ($1,$2,'incoming',$3,997503,'boundary','[]'::jsonb,$4) RETURNING id`, conversationID, botID, time.Now().UnixNano()+int64(index), eventID).Scan(&messageID); err != nil {
			t.Fatalf("seed message %d: %v", index, err)
		}
		messages = append(messages, domain.ExtractionSourceMessage{ID: messageID, BotID: botID, ConversationID: conversationID.String(), ScopeType: "group", ScopeID: groupID, SenderID: 997503, Text: "boundary", AuthorizationEventID: eventID})
	}
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_jobs WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_cursors WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM messages WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM conversations WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_policies WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_memory_authorization_events WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM bot_accounts WHERE bot_id=$1`, botID)
	}()
	for _, message := range messages {
		scope := domain.ExtractionScope{BotID: botID, ConversationID: message.ConversationID, ScopeType: "group", ScopeID: message.ScopeID, AuthorizationEventID: eventID}
		if _, err := repo.CreateExtractionJobs(ctx, scope, []domain.ExtractionSourceMessage{message}, 0); err != nil {
			t.Fatalf("create job: %v", err)
		}
	}
	batch, found, err := repo.ClaimReadyExtractionBatch(ctx, domain.ExtractionClaimOptions{MaxMessages: 10, MaxRunes: 4000, Lease: time.Minute})
	if err != nil || !found {
		t.Fatalf("claim first batch found=%v err=%v", found, err)
	}
	if len(batch.Jobs) != 1 || len(batch.Messages) != 1 {
		t.Fatalf("first batch jobs=%d messages=%d, want one conversation", len(batch.Jobs), len(batch.Messages))
	}
	firstConversation := batch.Messages[0].ConversationID
	if err := repo.CancelExtractionBatch(ctx, batch, "test_cleanup"); err != nil {
		t.Fatalf("cancel first batch: %v", err)
	}
	second, found, err := repo.ClaimReadyExtractionBatch(ctx, domain.ExtractionClaimOptions{MaxMessages: 10, MaxRunes: 4000, Lease: time.Minute})
	if err != nil || !found {
		t.Fatalf("claim second batch found=%v err=%v", found, err)
	}
	if len(second.Messages) != 1 || second.Messages[0].ConversationID == firstConversation {
		t.Fatalf("second batch = %+v, first conversation=%s", second.Messages, firstConversation)
	}
	_ = repo.CancelExtractionBatch(ctx, second, "test_cleanup")
}

// TestExtractionJobWaitsForBatchWindow verifies a single sparse message waits
// for MaxWait before it becomes claimable, then is processed as a partial batch.
// TestExtractionJobWaitsForBatchWindow 验证单条稀疏消息等待 MaxWait 后才可认领，
// 之后按不足批处理。
func TestExtractionJobWaitsForBatchWindow(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	const botID = 997401
	const groupID = 997402
	if _, err := pool.Exec(ctx, `INSERT INTO bot_accounts (bot_id, nickname) VALUES ($1, 'extraction-wait-test') ON CONFLICT DO NOTHING`, botID); err != nil {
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
	policy := scopedomain.Default(scopedomain.ScopeGroup, groupID)
	policy.Enabled = true
	policy.StoreMessages = true
	policy.AllowMemoryWrite = true
	if err := scopeRepo.Upsert(ctx, botID, policy); err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	eventID, authorized, err := scopeRepo.ResolveMemoryAuthorization(ctx, botID, scopedomain.ScopeGroup, groupID)
	if err != nil || !authorized || eventID == 0 {
		t.Fatalf("resolve event: event=%d authorized=%v err=%v", eventID, authorized, err)
	}
	var messageID int64
	if err := pool.QueryRow(ctx, `INSERT INTO messages (conversation_id, bot_id, direction, platform_message_id, sender_id, text_content, segments, memory_authorization_event_id) VALUES ($1,$2,'incoming',9974101,997403,'sparse','[]'::jsonb,$3) RETURNING id`, conversationID, botID, eventID).Scan(&messageID); err != nil {
		t.Fatalf("seed message: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_jobs WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_cursors WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM messages WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM conversations WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_policies WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_memory_authorization_events WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM bot_accounts WHERE bot_id=$1`, botID)
	}()
	scope := domain.ExtractionScope{BotID: botID, ConversationID: conversationID.String(), ScopeType: "group", ScopeID: groupID, AuthorizationEventID: eventID}
	if _, err := repo.CreateExtractionJobs(ctx, scope, []domain.ExtractionSourceMessage{{ID: messageID, BotID: botID, ConversationID: conversationID.String(), ScopeType: "group", ScopeID: groupID, SenderID: 997403, Text: "sparse", AuthorizationEventID: eventID}}, 150*time.Millisecond); err != nil {
		t.Fatalf("create job: %v", err)
	}
	if _, found, err := repo.ClaimReadyExtractionBatch(ctx, domain.ExtractionClaimOptions{MaxMessages: 10, MaxRunes: 4000, Lease: time.Minute}); err != nil || found {
		t.Fatalf("early claim found=%v err=%v, want not due", found, err)
	}
	time.Sleep(220 * time.Millisecond)
	batch, found, err := repo.ClaimReadyExtractionBatch(ctx, domain.ExtractionClaimOptions{MaxMessages: 10, MaxRunes: 4000, Lease: time.Minute})
	if err != nil || !found || len(batch.Messages) != 1 {
		t.Fatalf("late claim found=%v batch=%+v err=%v", found, batch, err)
	}
	_ = repo.CancelExtractionBatch(ctx, batch, "test_cleanup")
}

// TestFailExtractionBatchCountsFirstAttempt verifies max attempts includes the
// first model call: a one-attempt policy marks the job failed immediately.
// TestFailExtractionBatchCountsFirstAttempt 验证最大尝试次数包含首次调用：
// maxAttempts=1 时首次失败即置 failed。
func TestFailExtractionBatchCountsFirstAttempt(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	const botID = 997501
	const groupID = 997502
	if _, err := pool.Exec(ctx, `INSERT INTO bot_accounts (bot_id, nickname) VALUES ($1, 'extraction-fail-test') ON CONFLICT DO NOTHING`, botID); err != nil {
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
	policy := scopedomain.Default(scopedomain.ScopeGroup, groupID)
	policy.Enabled = true
	policy.StoreMessages = true
	policy.AllowMemoryWrite = true
	if err := scopeRepo.Upsert(ctx, botID, policy); err != nil {
		t.Fatalf("seed policy: %v", err)
	}
	eventID, _, err := scopeRepo.ResolveMemoryAuthorization(ctx, botID, scopedomain.ScopeGroup, groupID)
	if err != nil || eventID == 0 {
		t.Fatalf("resolve event: id=%d err=%v", eventID, err)
	}
	var messageID int64
	if err := pool.QueryRow(ctx, `INSERT INTO messages (conversation_id, bot_id, direction, platform_message_id, sender_id, text_content, segments, memory_authorization_event_id) VALUES ($1,$2,'incoming',9975001,997503,'失败测试','[]'::jsonb,$3) RETURNING id`, conversationID, botID, eventID).Scan(&messageID); err != nil {
		t.Fatalf("seed message: %v", err)
	}
	jobID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO memory_extraction_jobs (id, bot_id, conversation_id, scope_type, scope_id, message_id, authorization_event_id, status, claim_token, lease_expires_at) VALUES ($1,$2,$3::uuid,'group',$4,$5,$6,'processing',$7,now()+interval '2 minutes')`, jobID, botID, conversationID, groupID, messageID, eventID, uuid.NewString()); err != nil {
		t.Fatalf("seed job: %v", err)
	}
	var claimToken string
	if err := pool.QueryRow(ctx, `SELECT claim_token::text FROM memory_extraction_jobs WHERE id=$1::uuid`, jobID).Scan(&claimToken); err != nil {
		t.Fatalf("read claim token: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_jobs WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM messages WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM conversations WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_policies WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_memory_authorization_events WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM bot_accounts WHERE bot_id=$1`, botID)
	}()
	if err := repo.FailExtractionBatch(ctx, domain.ExtractionBatch{
		Scope:      domain.ExtractionScope{BotID: botID, ConversationID: conversationID.String(), ScopeType: "group", ScopeID: groupID, AuthorizationEventID: eventID},
		Jobs:       []domain.ExtractionJob{{ID: jobID}},
		ClaimToken: claimToken,
	}, "model_timeout", []time.Duration{time.Second}, 1); err != nil {
		t.Fatalf("fail batch: %v", err)
	}
	var status string
	var attempts int
	if err := pool.QueryRow(ctx, `SELECT status, attempts FROM memory_extraction_jobs WHERE id=$1::uuid`, jobID).Scan(&status, &attempts); err != nil {
		t.Fatalf("read job: %v", err)
	}
	if status != "failed" || attempts != 1 {
		t.Fatalf("job status=%s attempts=%d, want failed/1", status, attempts)
	}
}

// TestListAuthorizedScopesUsesRemovedGenerationAfterIndependentDelete verifies
// that deleting an independent policy and falling back to a template uses the
// new removed generation, matching ResolveMemoryAuthorization.
// TestListAuthorizedScopesUsesRemovedGenerationAfterIndependentDelete 验证独立策略
// 删除后回落到模板时使用新的 removed 代际，与 ResolveMemoryAuthorization 一致。
func TestListAuthorizedScopesUsesRemovedGenerationAfterIndependentDelete(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	const botID = 998001
	const groupID = 998002
	if _, err := pool.Exec(ctx, `INSERT INTO bot_accounts (bot_id, nickname) VALUES ($1, 'extraction-removed-scope-test') ON CONFLICT DO NOTHING`, botID); err != nil {
		t.Fatalf("seed bot: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_jobs WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM messages WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM conversations WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_policies WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_memory_authorization_events WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM bot_accounts WHERE bot_id=$1`, botID)
	}()
	scopeRepo, err := scopeinfra.NewRepo(pool)
	if err != nil {
		t.Fatalf("new scope repo: %v", err)
	}
	template := scopedomain.Default(scopedomain.ScopeGroup, 0)
	template.Enabled = true
	template.StoreMessages = true
	template.AllowMemoryWrite = true
	if err := scopeRepo.Upsert(ctx, botID, template); err != nil {
		t.Fatalf("template upsert: %v", err)
	}
	independent := scopedomain.Default(scopedomain.ScopeGroup, groupID)
	independent.Enabled = true
	independent.StoreMessages = true
	independent.AllowMemoryWrite = false
	if err := scopeRepo.Upsert(ctx, botID, independent); err != nil {
		t.Fatalf("independent upsert: %v", err)
	}
	if _, err := scopeRepo.Delete(ctx, botID, scopedomain.ScopeGroup, groupID); err != nil {
		t.Fatalf("delete independent policy: %v", err)
	}
	removedEvent, authorized, err := scopeRepo.ResolveMemoryAuthorization(ctx, botID, scopedomain.ScopeGroup, groupID)
	if err != nil || !authorized || removedEvent == 0 {
		t.Fatalf("resolve removed generation: event=%d authorized=%v err=%v", removedEvent, authorized, err)
	}
	conversationID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO conversations (id, bot_id, kind, target_id, last_message_at) VALUES ($1,$2,'group',$3,now())`, conversationID, botID, groupID); err != nil {
		t.Fatalf("seed conversation: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO messages (conversation_id, bot_id, direction, platform_message_id, sender_id, text_content, segments, memory_authorization_event_id) VALUES ($1,$2,'incoming',$3,998003,'removed generation message','[]'::jsonb,$4)`, conversationID, botID, time.Now().UnixNano(), removedEvent); err != nil {
		t.Fatalf("seed message: %v", err)
	}
	scopes, err := repo.ListAuthorizedScopes(ctx, 100)
	if err != nil {
		t.Fatalf("list scopes: %v", err)
	}
	var found bool
	for _, scope := range scopes {
		if scope.BotID == botID && scope.ConversationID == conversationID.String() {
			found = true
			if scope.AuthorizationEventID != removedEvent {
				t.Fatalf("scope event=%d, want removed generation %d", scope.AuthorizationEventID, removedEvent)
			}
		}
	}
	if !found {
		t.Fatalf("conversation not found in authorized scopes; scopes=%+v", scopes)
	}
	messages, err := repo.ListUnregisteredMessages(ctx, botID, conversationID.String(), removedEvent, 10)
	if err != nil || len(messages) != 1 {
		t.Fatalf("removed-generation messages=%d err=%v, want 1", len(messages), err)
	}
}

// TestClaimMarksSourceMissingAndSkipsBlockedConversation verifies a purged
// source cannot keep its conversation at the head of the claim queue and is
// recorded as source_missing instead of remaining pending forever.
// TestClaimMarksSourceMissingAndSkipsBlockedConversation 验证来源被清理后不会占住
// 认领队首，并记录 source_missing，而不是永久保持 pending。
func TestClaimMarksSourceMissingAndSkipsBlockedConversation(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatalf("new repo: %v", err)
	}
	ctx := context.Background()
	const botID = 998101
	const blockedGroupID = 998102
	const readyGroupID = 998103
	if _, err := pool.Exec(ctx, `INSERT INTO bot_accounts (bot_id, nickname) VALUES ($1, 'extraction-source-missing-test') ON CONFLICT DO NOTHING`, botID); err != nil {
		t.Fatalf("seed bot: %v", err)
	}
	defer func() {
		_, _ = pool.Exec(ctx, `DELETE FROM memory_extraction_jobs WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM messages WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM conversations WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_policies WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM scope_memory_authorization_events WHERE bot_id=$1`, botID)
		_, _ = pool.Exec(ctx, `DELETE FROM bot_accounts WHERE bot_id=$1`, botID)
	}()
	scopeRepo, err := scopeinfra.NewRepo(pool)
	if err != nil {
		t.Fatalf("new scope repo: %v", err)
	}
	template := scopedomain.Default(scopedomain.ScopeGroup, 0)
	template.Enabled = true
	template.StoreMessages = true
	template.AllowMemoryWrite = true
	if err := scopeRepo.Upsert(ctx, botID, template); err != nil {
		t.Fatalf("template upsert: %v", err)
	}
	eventID, authorized, err := scopeRepo.ResolveMemoryAuthorization(ctx, botID, scopedomain.ScopeGroup, blockedGroupID)
	if err != nil || !authorized || eventID == 0 {
		t.Fatalf("resolve event: id=%d authorized=%v err=%v", eventID, authorized, err)
	}
	type seeded struct {
		conversationID uuid.UUID
		groupID        int64
		messageID      int64
	}
	seededConversations := make([]seeded, 0, 2)
	for index, item := range []struct {
		groupID int64
		text    string
		oldest  bool
	}{
		{blockedGroupID, "blocked source will be deleted", true},
		{readyGroupID, "ready source", false},
	} {
		conversationID := uuid.New()
		lastMessageAt := "now()"
		if item.oldest {
			lastMessageAt = "now() - interval '1 hour'"
		}
		if _, err := pool.Exec(ctx, `INSERT INTO conversations (id, bot_id, kind, target_id, last_message_at) VALUES ($1,$2,'group',$3,`+lastMessageAt+`)`, conversationID, botID, item.groupID); err != nil {
			t.Fatalf("seed conversation %d: %v", index, err)
		}
		var messageID int64
		if err := pool.QueryRow(ctx, `INSERT INTO messages (conversation_id, bot_id, direction, platform_message_id, sender_id, text_content, segments, memory_authorization_event_id) VALUES ($1,$2,'incoming',$3,998103,$4,'[]'::jsonb,$5) RETURNING id`, conversationID, botID, time.Now().UnixNano()+int64(index), item.text, eventID).Scan(&messageID); err != nil {
			t.Fatalf("seed message %d: %v", index, err)
		}
		scope := domain.ExtractionScope{BotID: botID, ConversationID: conversationID.String(), ScopeType: "group", ScopeID: item.groupID, AuthorizationEventID: eventID}
		created, err := repo.CreateExtractionJobs(ctx, scope, []domain.ExtractionSourceMessage{{ID: messageID, BotID: botID, ConversationID: conversationID.String(), ScopeType: "group", ScopeID: item.groupID, SenderID: 998103, Text: item.text, AuthorizationEventID: eventID}}, 0)
		if err != nil || created != 1 {
			t.Fatalf("create job %d: created=%d err=%v", index, created, err)
		}
		seededConversations = append(seededConversations, seeded{conversationID: conversationID, groupID: item.groupID, messageID: messageID})
	}
	if _, err := pool.Exec(ctx, `DELETE FROM messages WHERE id=$1`, seededConversations[0].messageID); err != nil {
		t.Fatalf("delete blocked message: %v", err)
	}
	batch, found, err := repo.ClaimReadyExtractionBatch(ctx, domain.ExtractionClaimOptions{MaxMessages: 10, MaxRunes: 4000, Lease: time.Minute})
	if err != nil || !found {
		t.Fatalf("claim batch found=%v err=%v", found, err)
	}
	if len(batch.Messages) != 1 || batch.Messages[0].ConversationID != seededConversations[1].conversationID.String() {
		t.Fatalf("claimed batch=%+v, want ready conversation %s", batch, seededConversations[1].conversationID)
	}
	var status, code string
	if err := pool.QueryRow(ctx, `SELECT status, COALESCE(last_error_code, '') FROM memory_extraction_jobs WHERE bot_id=$1 AND conversation_id=$2::uuid`, botID, seededConversations[0].conversationID).Scan(&status, &code); err != nil {
		t.Fatalf("read blocked job: %v", err)
	}
	if status != "failed" || code != "source_missing" {
		t.Fatalf("blocked job status=%s code=%s, want failed/source_missing", status, code)
	}
	_ = repo.CancelExtractionBatch(ctx, batch, "test_cleanup")
}

func TestExplicitLearningIsClaimedBeforeRecentAndRebuildJobs(t *testing.T) {
	f := newMaintenanceFixture(t, 998838)
	repo, err := NewRepo(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	old := f.message(t, "之前的历史消息")
	latest := f.message(t, "已经明确的本人近况")
	incoming := seedPersonalRecallJob(t, f.pool, f.conversation.String(), f.bot, f.user)
	var explicit int64
	must(f.pool.QueryRow(f.ctx, `UPDATE messages SET memory_authorization_event_id=$2,text_content='更正一下，我周四有空'
	 WHERE id=(SELECT incoming_message_id FROM message_jobs WHERE id=$1) RETURNING id`, incoming.ID, f.event).Scan(&explicit))
	t.Cleanup(func() {
		_, err := f.pool.Exec(context.Background(), `DELETE FROM memory_extraction_jobs WHERE bot_id=$1`, f.bot)
		if err != nil {
			t.Error(err)
		}
	})
	_, err = f.pool.Exec(f.ctx, `UPDATE messages SET created_at=clock_timestamp()-interval '1 hour' WHERE id=$1`, old)
	must(err)
	seeds := []struct {
		row     int64
		due     string
		retries int
	}{
		{old, "-1 hour", 1}, {latest, "-30 minutes", 0}, {explicit, "+30 minutes", 0},
	}
	for _, seed := range seeds {
		_, err := f.pool.Exec(f.ctx, `INSERT INTO memory_extraction_jobs(id,bot_id,conversation_id,scope_type,scope_id,message_id,
		 authorization_event_id,next_run_at,manual_retries) VALUES(gen_random_uuid(),$1,$2,'group',$3,$4,$5,clock_timestamp()+$6::interval,$7)`,
			f.bot, f.conversation, f.group, seed.row, f.event, seed.due, seed.retries)
		must(err)
	}
	request := contracts.LearningRequest{BotID: f.bot, TargetID: f.group, UserID: f.user, JobID: incoming.ID,
		Kind: "group", ConversationID: f.conversation.String(), ClaimToken: incoming.Claim}
	for range 2 {
		queued, err := repo.QueueCurrentLearning(f.ctx, request)
		if err != nil || !queued {
			t.Fatalf("promote authored request: queued=%t err=%v", queued, err)
		}
	}
	options := domain.ExtractionClaimOptions{MaxMessages: 1, MaxRunes: 1000, Lease: time.Minute}
	for _, want := range []int64{explicit, latest, old} {
		batch, found, err := repo.ClaimReadyExtractionBatch(f.ctx, options)
		if err != nil || !found || len(batch.Messages) != 1 || batch.Messages[0].ID != want {
			t.Fatalf("claim priority: want=%d found=%t err=%v job=%+v", want, found, err, batch.Jobs)
		}
		if want == explicit && (len(batch.Messages[0].PriorAuthorText) != 1 || batch.Messages[0].PriorAuthorText[0] != "已经明确的本人近况") {
			t.Fatalf("explicit request did not carry only recent authorized personal context: %+v", batch.Messages[0].PriorAuthorText)
		}
		must(repo.CancelExtractionBatch(f.ctx, batch, "test_cleanup"))
	}
	if batch, found, err := repo.ClaimReadyExtractionBatch(f.ctx, options); err != nil || found {
		t.Fatalf("repeat request or scan created a duplicate: found=%t err=%v batch=%+v", found, err, batch)
	}
}
