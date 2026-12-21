//go:build integration

// Integration test for the decision recorder and read model, gated by NAGI_TEST_DSN.
// 决策记录器与读模型的集成测试，以 NAGI_TEST_DSN 为门控。
package infrastructure

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/pkg/db"

	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

// seedJob inserts one inbound message and returns its job id together with the
// account and conversation it belongs to.
// seedJob 插入一条入站消息，返回任务 id 及其所属账号与会话。
func seedJob(t *testing.T, pool *db.Pool) (jobID, botID int64, conversationID string) {
	t.Helper()
	repo, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatalf("new conversation repo: %v", err)
	}
	base := time.Now().UnixNano()
	const senderID = 992001
	result, err := repo.Ingest(context.Background(), conversationdomain.IngestInput{
		BotID:             992002,
		Kind:              conversationdomain.KindPrivate,
		TargetID:          base % 1_000_000_000,
		PlatformMessageID: base,
		SenderID:          senderID,
		Text:              "决策记录集成测试",
	})
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	return result.JobID, 992002, result.ConversationID
}

// TestRecordPersistsStepsAndReadModel verifies that a decision and its steps are
// written together and that the read model joins account, conversation and steps.
// TestRecordPersistsStepsAndReadModel 验证决策与其步骤一起写入，
// 且读模型能联表取出账号、会话与步骤。
func TestRecordPersistsStepsAndReadModel(t *testing.T) {
	pool := dbtest.Open(t)
	jobID, botID, conversationID := seedJob(t, pool)
	repo, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatalf("new decisions repo: %v", err)
	}
	ctx := context.Background()

	decision := domain.FinalDecision{
		Decision:   domain.DecisionReply,
		ReasonCode: "explicit_mention",
		Provider:   "systemone",
		Model:      "fixture-systemone",
		Scores:     map[string]float64{"total": 85},
		LatencyMS:  12,
		SceneID:    "A01",
		Steps: []domain.Step{
			{Index: 0, Phase: domain.StepPreprocess, NodeID: domain.NodePreprocess, NodeVersion: 1, Status: domain.NodeStatusExecuted, Detail: map[string]any{"Explicit": true}},
			{Index: 1, Phase: domain.StepRules, NodeID: domain.NodeRules, NodeVersion: 1, Status: domain.NodeStatusExecuted, ReasonCode: "scene_directed"},
			{Index: 2, Phase: domain.StepFinal, NodeID: domain.NodeDecision, NodeVersion: 1, Status: domain.NodeStatusExecuted, ReasonCode: "scene_directed", Detail: map[string]any{"Decision": "reply"}},
		},
		Snapshot: &domain.DecisionSnapshot{
			Version: domain.SnapshotVersion, FlowVersion: domain.FlowVersion, RunID: "run-integration-1",
			Input:          domain.SnapshotInput{Task: domain.Task{JobID: jobID, BotID: botID}, Now: time.Now().UTC()},
			Classification: domain.Classification{Available: true, PrimaryScene: "A01", Target: domain.TargetSelfAgent},
			Prompt:         domain.BuiltinPrompt(domain.PromptProviderSystemOne),
			HardRule:       domain.HardRule{RuleID: "R08", Action: domain.DecisionReply, ReasonCode: "scene_directed"},
		},
	}
	if _, err := pool.Exec(ctx, "UPDATE message_jobs SET attempts=2 WHERE id=$1", jobID); err != nil {
		t.Fatal(err)
	}
	if err := repo.Record(ctx, jobID, decision, dbtest.Claim(t, pool, jobID)); err != nil {
		t.Fatalf("record: %v", err)
	}

	list, err := repo.List(ctx, contracts.DecisionQuery{BotID: botID, Limit: 10})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) == 0 {
		t.Fatalf("list returned no decisions")
	}
	latest := list[0]
	if latest.JobID != jobID || latest.ConversationID != conversationID {
		t.Fatalf("list row = %+v, want job %d conversation %s", latest, jobID, conversationID)
	}
	if latest.ReasonCode != "explicit_mention" {
		t.Fatalf("list row metadata = %+v", latest)
	}

	detail, err := repo.Get(ctx, latest.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(detail.Steps) != 3 {
		t.Fatalf("steps = %d, want 3", len(detail.Steps))
	}
	if detail.Steps[1].Phase != domain.StepRules || detail.Steps[1].ReasonCode != "scene_directed" || detail.Steps[1].NodeID != domain.NodeRules {
		t.Fatalf("rules step = %+v", detail.Steps[1])
	}
	if detail.Scores["total"] != 85 {
		t.Fatalf("scores = %+v", detail.Scores)
	}
	if detail.SnapshotStatus != domain.SnapshotStatusComplete || detail.RunID != "run-integration-1" || detail.FlowVersion != domain.FlowVersion {
		t.Fatalf("snapshot metadata = %+v", detail)
	}
	snapshot, err := repo.Snapshot(ctx, latest.ID)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if snapshot.RunID != "run-integration-1" || snapshot.Classification.PrimaryScene != "A01" {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if snapshot.HardRule.RuleID != "R08" {
		t.Fatalf("snapshot hard rule = %+v", snapshot.HardRule)
	}
}

// TestListFiltersByConversation verifies the conversation filter and that a
// missing decision reports the not-found error.
// TestListFiltersByConversation 验证会话过滤，以及不存在的决策返回未找到错误。
func TestListFiltersByConversation(t *testing.T) {
	pool := dbtest.Open(t)
	jobID, botID, conversationID := seedJob(t, pool)
	repo, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatalf("new decisions repo: %v", err)
	}
	ctx := context.Background()
	if err := repo.Record(ctx, jobID, domain.FinalDecision{
		Decision: domain.DecisionSilent, ReasonCode: "cooldown", Steps: []domain.Step{{Index: 0, Phase: domain.StepFinal}},
	}, dbtest.Claim(t, pool, jobID)); err != nil {
		t.Fatalf("record: %v", err)
	}

	hit, err := repo.List(ctx, contracts.DecisionQuery{BotID: botID, ConversationID: conversationID, Limit: 5})
	if err != nil {
		t.Fatalf("list by conversation: %v", err)
	}
	if len(hit) != 1 || hit[0].ConversationID != conversationID {
		t.Fatalf("conversation filter = %+v", hit)
	}
	miss, err := repo.List(ctx, contracts.DecisionQuery{BotID: botID, ConversationID: "00000000-0000-0000-0000-000000000000", Limit: 5})
	if err != nil {
		t.Fatalf("list miss: %v", err)
	}
	if len(miss) != 0 {
		t.Fatalf("expected no rows for other conversation, got %+v", miss)
	}
	if _, err := repo.Get(ctx, 1<<60); err == nil {
		t.Fatalf("get missing decision should fail")
	}
}

func TestDecisionTransactionRollsBackIfLeaseExpiresDuringWrite(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	jobID, _, _ := seedJob(t, pool)
	token := dbtest.Claim(t, pool, jobID)
	repo, _ := NewDecisionsRepo(pool)
	_, err := pool.Exec(ctx, `CREATE FUNCTION nagi_test_expire_decision() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE id=NEW.job_id; RETURN NEW; END $$; CREATE TRIGGER nagi_test_expire_decision AFTER INSERT ON intent_decisions FOR EACH ROW EXECUTE FUNCTION nagi_test_expire_decision()`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DROP TRIGGER IF EXISTS nagi_test_expire_decision ON intent_decisions; DROP FUNCTION IF EXISTS nagi_test_expire_decision()"); err != nil {
			t.Error(err)
		}
	})
	err = repo.Record(ctx, jobID, domain.FinalDecision{Decision: domain.DecisionSilent, ReasonCode: "expiry", Steps: []domain.Step{{Index: 0, Phase: domain.StepFinal}}}, token)
	if err == nil {
		t.Fatal("expired decision transaction committed")
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM intent_decisions WHERE job_id=$1", jobID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial decision persisted: %d %v", count, err)
	}
}

func TestPromptsRepoPublishAndRollback(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewPromptsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	promptID := domain.BuiltinPromptID + ".test." + time.Now().Format("150405.000000000")
	content := domain.BuiltinPrompt(domain.PromptProviderSystemOne)
	first, err := repo.CreateDraft(ctx, promptID, "本地 Prompt", domain.PromptProviderSystemOne, content, "v1", domain.PromptSourceLocal, "")
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}
	if first.Version != 1 || first.Status != domain.PromptStatusDraft {
		t.Fatalf("first draft = %+v", first)
	}
	if _, found, err := repo.Active(ctx, promptID, domain.PromptProviderSystemOne); err != nil || found {
		t.Fatalf("unexpected active before publish: found=%v err=%v", found, err)
	}
	if err := repo.Publish(ctx, first.ID); err != nil {
		t.Fatalf("publish: %v", err)
	}
	active, found, err := repo.Active(ctx, promptID, domain.PromptProviderSystemOne)
	if err != nil || !found || active.Version != 1 || active.Status != domain.PromptStatusPublished {
		t.Fatalf("active after publish = %+v found=%v err=%v", active, found, err)
	}
	second, err := repo.CreateDraft(ctx, promptID, "本地 Prompt", domain.PromptProviderSystemOne, content, "v2", domain.PromptSourceLocal, "")
	if err != nil || second.Version != 2 {
		t.Fatalf("second draft = %+v err=%v", second, err)
	}
	if err := repo.Publish(ctx, second.ID); err != nil {
		t.Fatalf("publish second: %v", err)
	}
	active, found, err = repo.Active(ctx, promptID, domain.PromptProviderSystemOne)
	if err != nil || !found || active.Version != 2 {
		t.Fatalf("active after second = %+v found=%v err=%v", active, found, err)
	}
	if err := repo.Rollback(ctx, promptID, 1); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	active, found, err = repo.Active(ctx, promptID, domain.PromptProviderSystemOne)
	if err != nil || !found || active.Version != 1 {
		t.Fatalf("active after rollback = %+v found=%v err=%v", active, found, err)
	}
}

// TestStatsReadsLegacySemanticDetailKeys verifies that historical steps written
// with lowercase detail keys still count as successful semantic calls.
// TestStatsReadsLegacySemanticDetailKeys 验证旧版小写 detail 键仍计入语义成功统计。
func promptFixture(t *testing.T, repo *PromptsRepo) (string, domain.PromptRecord) {
	t.Helper()
	ctx := context.Background()
	promptID := domain.BuiltinPromptID + ".rollback." + time.Now().Format("150405.000000000")
	content := domain.BuiltinPrompt(domain.PromptProviderSystemOne)
	v1, err := repo.CreateDraft(ctx, promptID, "rollback fixture", domain.PromptProviderSystemOne, content, "v1", domain.PromptSourceLocal, "")
	if err != nil {
		t.Fatalf("create v1: %v", err)
	}
	if err := repo.Publish(ctx, v1.ID); err != nil {
		t.Fatalf("publish v1: %v", err)
	}
	return promptID, v1
}

func TestPromptsRepoRollbackRejectsDraftAndKeepsActive(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewPromptsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	promptID, v1 := promptFixture(t, repo)
	content := domain.BuiltinPrompt(domain.PromptProviderSystemOne)
	v2, err := repo.CreateDraft(ctx, promptID, "rollback fixture", domain.PromptProviderSystemOne, content, "v2", domain.PromptSourceLocal, "")
	if err != nil {
		t.Fatalf("create v2: %v", err)
	}
	if err := repo.Rollback(ctx, promptID, v2.Version); !errors.Is(err, ErrPromptNotArchived) {
		t.Fatalf("draft rollback err = %v, want ErrPromptNotArchived", err)
	}
	active, found, err := repo.Active(ctx, promptID, domain.PromptProviderSystemOne)
	if err != nil || !found || active.Version != v1.Version {
		t.Fatalf("active after rejected rollback = %+v found=%v err=%v", active, found, err)
	}
}

func TestPromptsRepoRollbackArchivedPublishedVersion(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewPromptsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	promptID, v1 := promptFixture(t, repo)
	content := domain.BuiltinPrompt(domain.PromptProviderSystemOne)
	v2, err := repo.CreateDraft(ctx, promptID, "rollback fixture", domain.PromptProviderSystemOne, content, "v2", domain.PromptSourceLocal, "")
	if err != nil {
		t.Fatalf("create v2: %v", err)
	}
	if err := repo.Publish(ctx, v2.ID); err != nil {
		t.Fatalf("publish v2: %v", err)
	}
	archived, err := repo.Get(ctx, v1.ID)
	if err != nil || archived.Status != domain.PromptStatusArchived || archived.PublishedAt == "" {
		t.Fatalf("v1 before rollback = %+v err=%v", archived, err)
	}
	if err := repo.Rollback(ctx, promptID, v1.Version); err != nil {
		t.Fatalf("rollback archived: %v", err)
	}
	active, found, err := repo.Active(ctx, promptID, domain.PromptProviderSystemOne)
	if err != nil || !found || active.Version != v1.Version {
		t.Fatalf("active after rollback = %+v found=%v err=%v", active, found, err)
	}
}

func TestPromptsRepoRollbackRejectsCrossPromptVersion(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewPromptsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	promptA, _ := promptFixture(t, repo)
	content := domain.BuiltinPrompt(domain.PromptProviderSystemOne)
	promptB := domain.BuiltinPromptID + ".rollback.other." + time.Now().Format("150405.000000000")
	if _, err := repo.CreateDraft(ctx, promptB, "other", domain.PromptProviderSystemOne, content, "v1", domain.PromptSourceLocal, ""); err != nil {
		t.Fatalf("create other v1: %v", err)
	}
	if err := repo.Rollback(ctx, promptA, 2); !errors.Is(err, ErrPromptNotFound) {
		t.Fatalf("cross-prompt rollback err = %v, want ErrPromptNotFound", err)
	}
}

func TestPromptsRepoPublishRollbackConcurrent(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewPromptsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	promptID, v1 := promptFixture(t, repo)
	content := domain.BuiltinPrompt(domain.PromptProviderSystemOne)
	v2, err := repo.CreateDraft(ctx, promptID, "rollback fixture", domain.PromptProviderSystemOne, content, "v2", domain.PromptSourceLocal, "")
	if err != nil {
		t.Fatalf("create v2: %v", err)
	}
	if err := repo.Publish(ctx, v2.ID); err != nil {
		t.Fatalf("publish v2: %v", err)
	}
	v3, err := repo.CreateDraft(ctx, promptID, "rollback fixture", domain.PromptProviderSystemOne, content, "v3", domain.PromptSourceLocal, "")
	if err != nil {
		t.Fatalf("create v3: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errs <- repo.Publish(ctx, v3.ID) }()
	go func() { defer wg.Done(); errs <- repo.Rollback(ctx, promptID, v1.Version) }()
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent operation: %v", err)
		}
	}
	versions, err := repo.Versions(ctx, promptID)
	if err != nil {
		t.Fatalf("versions: %v", err)
	}
	published := 0
	for _, version := range versions {
		if version.Status == domain.PromptStatusPublished {
			published++
			if version.Version != v1.Version && version.Version != v3.Version {
				t.Fatalf("unexpected active version: %+v", version)
			}
		}
	}
	if published != 1 {
		t.Fatalf("published versions = %d", published)
	}
}

func TestInboundLedgerIncludesUndecidedMessages(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	first, botID, conversationID := seedJob(t, pool)
	second, _, _ := seedJob(t, pool)
	repo, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	claim := dbtest.Claim(t, pool, first)
	for _, action := range []domain.Decision{domain.DecisionReply, domain.DecisionSilent} {
		if err := repo.Record(ctx, first, domain.FinalDecision{Decision: action}, claim); err != nil {
			t.Fatal(err)
		}
	}
	query := contracts.InboundQuery{BotID: botID, Limit: 1}
	rows, err := repo.ListInbound(ctx, query)
	if err != nil || len(rows) != 1 || rows[0].DecisionID != 0 || rows[0].JobID != second || rows[0].JobStatus != "pending" {
		t.Fatalf("pending row = %+v, error = %v", rows, err)
	}
	query.BeforeID = rows[0].MessageID
	query.ConversationID = conversationID
	rows, err = repo.ListInbound(ctx, query)
	if err != nil || len(rows) != 1 || rows[0].JobID != first || rows[0].Decision != "silent" {
		t.Fatalf("latest decision row = %+v, error = %v", rows, err)
	}
	messageID := rows[0].MessageID
	query = contracts.InboundQuery{BotID: botID, Limit: 1, MessageID: messageID}
	rows, err = repo.ListInbound(ctx, query)
	if err != nil || len(rows) != 1 || len(rows[0].DecisionIDs) != 2 ||
		rows[0].DecisionIDs[0] != rows[0].DecisionID || rows[0].DecisionIDs[0] <= rows[0].DecisionIDs[1] {
		t.Fatalf("decision history lookup = %+v, error = %v", rows, err)
	}
	query = contracts.InboundQuery{BotID: botID + 1, Limit: 1, MessageID: messageID}
	rows, err = repo.ListInbound(ctx, query)
	if err != nil || len(rows) != 0 {
		t.Fatalf("other account lookup = %+v, error = %v", rows, err)
	}
}

func TestInboundLedgerProjectsMentionsOnlyWithHistoryAccess(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	_, bot, conversation := seedJob(t, pool)
	_, err := pool.Exec(ctx, `UPDATE messages SET text_content='你知道是谁嘛？',
 segments='[{"type":"at","data":{"qq":772201,"name":"忽略"}},{"type":"text","data":{"text":"你知道是谁嘛？"}},{"type":"at","data":{"qq":"all"}}]'
 WHERE conversation_id=$1`, conversation)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO scope_policies (bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read)
 SELECT bot_id,kind,target_id,true,true,true FROM conversations WHERE id=$1 ON CONFLICT(bot_id,scope_type,scope_id)
 DO UPDATE SET enabled=true,store_messages=true,allow_history_read=true`, conversation)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	query := contracts.InboundQuery{BotID: bot, ConversationID: conversation, Limit: 1, AuditVisibleOnly: true}
	rows, err := repo.ListInbound(ctx, query)
	if err != nil || len(rows) != 1 {
		t.Fatalf("inbound rows = %+v, err = %v", rows, err)
	}
	got := ob.MentionText(rows[0].MentionSegments, rows[0].Text, nil)
	if got != "@772201你知道是谁嘛？@全体成员" || len(rows[0].MentionSegments[0].Data) != 1 {
		t.Fatalf("projected mention = %q, segments = %+v", got, rows[0].MentionSegments)
	}
	if _, err := pool.Exec(ctx, `UPDATE scope_policies p SET allow_history_read=false FROM conversations c
 WHERE c.id=$1 AND p.bot_id=c.bot_id AND p.scope_type=c.kind AND p.scope_id=c.target_id`, conversation); err != nil {
		t.Fatal(err)
	}
	rows, err = repo.ListInbound(ctx, query)
	if err != nil || len(rows) != 1 || rows[0].Text != "" || len(rows[0].MentionSegments) != 0 {
		t.Fatalf("restricted inbound rows = %+v, err = %v", rows, err)
	}
}

func TestDecisionStatsExcludeSkippedClassification(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	since := time.Now().Add(-time.Minute)
	for _, status := range []string{domain.NodeStatusSkipped, domain.NodeStatusExecuted, domain.NodeStatusDegraded} {
		job, bot, conversation := seedJob(t, pool)
		if _, err := pool.Exec(ctx, `INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read)
    SELECT bot_id,kind,target_id,true,true,true FROM conversations WHERE id=$1`, conversation); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := pool.Exec(context.Background(), `DELETE FROM scope_policies p USING conversations c WHERE c.id=$1 AND p.bot_id=c.bot_id AND p.scope_type=c.kind AND p.scope_id=c.target_id`, conversation); err != nil {
				t.Error(err)
			}
		})
		before, err := repo.Stats(ctx, bot, since)
		if err != nil {
			t.Fatal(err)
		}
		d := domain.FinalDecision{Decision: domain.DecisionReply, ReasonCode: domain.ReasonDirectNameCall, Provider: "systemone", Model: "test",
			Steps: []domain.Step{{Phase: domain.StepClassify, NodeID: domain.NodeClassify, NodeVersion: 2, Status: status, Detail: map[string]any{"Available": status == domain.NodeStatusExecuted}}}}
		if err := repo.Record(ctx, job, d, dbtest.Claim(t, pool, job)); err != nil {
			t.Fatal(err)
		}
		after, err := repo.Stats(ctx, bot, since)
		if err != nil {
			t.Fatal(err)
		}
		want := before
		want.Total++
		want.Replies++
		if status != domain.NodeStatusSkipped {
			want.SemanticCalls++
		}
		if status == domain.NodeStatusExecuted {
			want.SemanticSuccess++
		}
		if status == domain.NodeStatusDegraded {
			want.Degraded++
		}
		if after.Total != want.Total || after.Replies != want.Replies || after.SemanticCalls != want.SemanticCalls || after.SemanticSuccess != want.SemanticSuccess || after.Degraded != want.Degraded {
			t.Fatalf("%s: got %+v, want %+v", status, after, want)
		}
	}
}
