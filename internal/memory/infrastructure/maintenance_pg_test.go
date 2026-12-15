//go:build integration

package infrastructure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/config"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

type maintenanceFixture struct {
	ctx                     context.Context
	pool                    *db.Pool
	scopeRepo               *scopeinfra.Repo
	bot, group, user, event int64
	conversation            uuid.UUID
	policy                  scopedomain.Policy
}

func newMaintenanceFixture(t *testing.T, bot int64) maintenanceFixture {
	t.Helper()
	ctx := t.Context()
	pool := dbtest.Open(t)
	f := maintenanceFixture{ctx: ctx, pool: pool, bot: bot, group: bot + 1, user: bot + 2, conversation: uuid.New()}
	cleanup := func(ctx context.Context) {
		for _, query := range []string{
			"DELETE FROM memory_maintenance_runs WHERE bot_id=$1",
			"DELETE FROM memories WHERE bot_id=$1",
			"DELETE FROM messages WHERE bot_id=$1",
			"DELETE FROM conversations WHERE bot_id=$1",
			"DELETE FROM scope_policies WHERE bot_id=$1",
			"DELETE FROM scope_memory_authorization_events WHERE bot_id=$1",
			"DELETE FROM bot_accounts WHERE bot_id=$1",
		} {
			if _, err := pool.Exec(ctx, query, bot); err != nil {
				t.Fatal(err)
			}
		}
	}
	cleanup(ctx)
	t.Cleanup(func() { cleanup(context.Background()) })
	if _, err := pool.Exec(ctx, `INSERT INTO bot_accounts(bot_id,nickname) VALUES($1,'memory maintenance test')`, bot); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO conversations(id,bot_id,kind,target_id,last_message_at) VALUES($1,$2,'group',$3,now())`, f.conversation, f.bot, f.group); err != nil {
		t.Fatal(err)
	}
	f.scopeRepo, _ = scopeinfra.NewRepo(pool)
	f.policy = scopedomain.Default(scopedomain.ScopeGroup, f.group)
	f.policy.AllowHistoryRead = false
	f.policy.Enabled, f.policy.StoreMessages, f.policy.AllowMemoryWrite, f.policy.AllowMemoryRead = true, true, true, true
	if err := f.scopeRepo.Upsert(ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	var err error
	f.event, _, err = f.scopeRepo.ResolveMemoryAuthorization(ctx, f.bot, scopedomain.ScopeGroup, f.group)
	if err != nil || f.event == 0 {
		t.Fatalf("authorization event = %d, err = %v", f.event, err)
	}
	return f
}

func (f maintenanceFixture) message(t *testing.T, text string) int64 {
	t.Helper()
	var id int64
	err := f.pool.QueryRow(f.ctx, `
 INSERT INTO messages(conversation_id,bot_id,direction,platform_message_id,sender_id,text_content,segments,memory_authorization_event_id)
 VALUES($1,$2,'incoming',$3,$4,$5,jsonb_build_array(jsonb_build_object('type','text','data',jsonb_build_object('text',$5::text))),$6) RETURNING id`,
		f.conversation, f.bot, time.Now().UnixNano(), f.user, text, f.event).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func maintenanceHTTPEvaluator(t *testing.T, repo *Repo, onRequest func(string) string) *ModelMaintenance {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		content := onRequest(string(data))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "maintenance", "object": "chat.completion", "model": "test",
			"usage":   map[string]int{"prompt_tokens": 11, "completion_tokens": 7, "total_tokens": 18},
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": content}}},
		})
	}))
	t.Cleanup(server.Close)
	return NewModelMaintenance(staticModelResolver{profile: models.Profile{BaseURL: server.URL, Model: "maintenance-test", TimeoutSeconds: 5}, apiKey: "test"}, repo.ValidateMaintenanceBatch)
}

func TestGroupMemoryMaintenanceArchivesRestoresPurgesAndSuppressesReplay(t *testing.T) {
	f := newMaintenanceFixture(t, 998741)
	options := config.DefaultMemoryMaintenance()
	options.GroupCapacity = 2
	repo, _ := NewRepo(f.pool, options)
	owner := strconv.FormatInt(f.group, 10)
	content := "本群去年周五在雾港读书 " + uuid.NewString()
	message := f.message(t, content)
	memory := domain.Memory{BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: owner, Content: content, Origin: domain.OriginExtraction,
		SubjectType: domain.SubjectGroup, SubjectID: owner, Status: domain.StatusActive, ApprovedBy: "test", SourceMessageID: message, SourceSenderID: f.user}
	oldID, err := repo.Insert(f.ctx, memory)
	if err != nil {
		t.Fatal(err)
	}
	protected := memory
	protected.Content = "本群牌坊"
	protected.Origin = domain.OriginManual
	protected.SourceMessageID, protected.SourceSenderID = 0, 0
	if _, err = repo.Insert(f.ctx, protected); err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	admitted, admitErr := groupMaintenanceAdmission(f.ctx, tx, memory, options.GroupCapacity)
	_ = tx.Rollback(f.ctx)
	if admitErr != nil || admitted {
		t.Fatalf("full group admission = %v, err=%v", admitted, admitErr)
	}

	if _, err := f.pool.Exec(f.ctx, `INSERT INTO memory_maintenance_runs(id,kind,bot_id,group_id,next_review_at)
 VALUES(gen_random_uuid(),'group',$1,$2,'1970-01-01')`, f.bot, f.group); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int64
	model := maintenanceHTTPEvaluator(t, repo, func(payload string) string {
		if !strings.Contains(payload, oldID) || strings.Contains(payload, protected.Content) {
			t.Errorf("unscoped evaluator input %q", payload)
		}
		if attempts.Add(1) == 1 {
			return `{"actions":[{"operation":"ARCHIVE","id":"alien","reason":"expired"}]}`
		}
		return fmt.Sprintf(`{"actions":[{"operation":"ARCHIVE","id":%q,"reason":"expired"}]}`, oldID)
	})
	worker := memoryapp.NewMaintenanceWorker(repo, model, slog.New(slog.DiscardHandler), 1)
	if err = worker.RunOnce(f.ctx); err == nil {
		t.Fatal("invalid model response succeeded")
	}
	stored, _, err := repo.Get(f.ctx, oldID)
	if err != nil || stored.Status != domain.StatusActive {
		t.Fatalf("invalid decision mutated memory: %+v %v", stored, err)
	}
	failed, total, err := repo.ListMaintenanceJobs(f.ctx, f.bot, "failed", 1, 10)
	if err != nil || total != 1 || len(failed) != 1 || failed[0].ErrorCode != "invalid_decision" {
		t.Fatalf("failed maintenance history = %+v total=%d err=%v", failed, total, err)
	}
	if queued, retryErr := repo.RetryMaintenanceJob(f.ctx, f.bot, failed[0].ID); retryErr != nil || !queued {
		t.Fatalf("maintenance retry failed: %t %v", queued, retryErr)
	}
	if queued, retryErr := repo.RetryMaintenanceJob(f.ctx, f.bot, failed[0].ID); retryErr != nil || queued {
		t.Fatalf("maintenance retry was accepted twice: %t %v", queued, retryErr)
	}
	if err = worker.RunOnce(f.ctx); err != nil {
		t.Fatal(err)
	}
	stored, _, err = repo.Get(f.ctx, oldID)
	if err != nil || stored.Status != domain.StatusArchived || stored.ArchiveReason != domain.ArchiveExpired || stored.PurgeAfter.IsZero() {
		t.Fatalf("archive state = %+v, err=%v", stored, err)
	}
	result, err := repo.MemorySummary(f.ctx, f.bot)
	if err != nil || result.Total != 2 || result.Active != 1 || result.Archived != 1 {
		t.Fatalf("archive count missing from summary: %+v, err=%v", result, err)
	}
	search := domain.SearchRequest{BotID: f.bot, Kind: "group", TargetID: f.group, Query: "雾港读书"}
	items, err := repo.SearchVisible(f.ctx, search)
	if err != nil || len(items) != 0 {
		t.Fatalf("archived memory reached recall: %+v, err=%v", items, err)
	}
	if err = repo.GroupMemoryLifecycle(f.ctx, f.bot, f.group, oldID, stored.UpdatedAt, domain.MemoryRestore); err != nil {
		t.Fatal(err)
	}
	items, err = repo.SearchVisible(f.ctx, search)
	if err != nil || len(items) != 1 || items[0].ID != oldID {
		t.Fatalf("restored memory not recalled: %+v, err=%v", items, err)
	}
	stored, _, _ = repo.Get(f.ctx, oldID)
	if err = repo.GroupMemoryLifecycle(f.ctx, f.bot, f.group, oldID, stored.UpdatedAt, domain.MemoryArchive); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(f.ctx, `UPDATE memories SET purge_after=now()-interval '1 minute' WHERE memory_id=$1`, oldID); err != nil {
		t.Fatal(err)
	}
	if err = repo.PurgeMemoryArchives(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, found, err := repo.Get(f.ctx, oldID); err != nil || found {
		t.Fatalf("purged memory still readable: %v %v", found, err)
	}
	tx, err = f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	admitted, admitErr = groupMaintenanceAdmission(f.ctx, tx, memory, options.GroupCapacity)
	_ = tx.Rollback(f.ctx)
	if admitErr != nil || admitted {
		t.Fatalf("post-purge replay admission=%v err=%v", admitted, admitErr)
	}
}

func TestProfileMaintenanceArchivesOnlyEquivalentEvidenceAndRespectsRevocation(t *testing.T) {
	f := newMaintenanceFixture(t, 998751)
	repo, _ := NewRepo(f.pool)
	value := "archery " + uuid.NewString()[:8]
	first := f.message(t, "我喜欢"+value)
	second := f.message(t, "我喜欢"+value)
	address := f.message(t, "我叫木木")
	insert := func(message int64, predicate, text string) string {
		return f.profile(t, message, predicate, text, domain.StatusActive)
	}
	oldID := insert(first, "interest", value)
	newID := insert(second, "interest", value)
	addressID := insert(address, "address", "木木")
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO memory_maintenance_runs(id,kind,bot_id,group_id,user_id,next_review_at)
 VALUES(gen_random_uuid(),'profile_group',$1,$2,$3,'1970-01-01')`, f.bot, f.group, f.user); err != nil {
		t.Fatal(err)
	}
	var selected atomic.Value
	model := maintenanceHTTPEvaluator(t, repo, func(payload string) string {
		if strings.Contains(payload, addressID) {
			t.Error("protected address sent to maintenance model")
		}
		for _, id := range []string{oldID, newID} {
			if strings.Contains(payload, id) {
				selected.Store(id)
				return fmt.Sprintf(`{"actions":[{"operation":"ARCHIVE","id":%q,"reason":"low_value"}]}`, id)
			}
		}
		t.Error("expected profile assessment input")
		return `{"actions":[]}`
	})
	worker := memoryapp.NewMaintenanceWorker(repo, model, slog.New(slog.DiscardHandler), 1)
	if err := worker.RunOnce(f.ctx); err != nil {
		t.Fatal(err)
	}
	id, ok := selected.Load().(string)
	if !ok {
		t.Fatal("profile was never evaluated")
	}
	var archived int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM `+profileRows+` p WHERE bot_id=$1 AND archived_at IS NOT NULL`, f.bot).Scan(&archived); err != nil || archived != 2 {
		t.Fatalf("archive did not cover equivalent evidence: count=%d err=%v", archived, err)
	}
	var revision time.Time
	if err := f.pool.QueryRow(f.ctx, `SELECT GREATEST(created_at,lifecycle_at) FROM `+profileRows+` p WHERE id=$1`, id).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if err := repo.ProfileLifecycle(f.ctx, f.bot, f.user, "group", f.group, id, revision, domain.MemoryRestore); err != nil {
		t.Fatal(err)
	}
	if err := repo.ProfileLifecycle(f.ctx, f.bot, f.user, "group", f.group, id, revision, domain.MemoryArchive); !errors.Is(err, memoryapp.ErrMemoryStatusConflict) {
		t.Fatalf("outdated revision was accepted: %v", err)
	}
	if err := f.pool.QueryRow(f.ctx, `SELECT lifecycle_at FROM `+profileRows+` p WHERE id=$1`, id).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	legacy, err := repo.Insert(f.ctx, domain.Memory{BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(f.group, 10),
		Content: "本人自述：我喜欢" + value, Origin: domain.OriginExtraction, SubjectType: domain.SubjectUser, SubjectID: strconv.FormatInt(f.user, 10),
		Status: domain.StatusActive, ApprovedBy: "test", SourceMessageID: first, SourceSenderID: f.user,
		SourceConversationID: f.conversation.String(), Category: "interest", EvidenceKind: domain.EvidenceSelfReport,
		StructuredContent: map[string]any{"value": value}})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ProfileLifecycle(f.ctx, f.bot, f.user, "group", f.group, id, revision, domain.MemoryArchive); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(f.ctx, `SELECT lifecycle_at FROM `+profileRows+` p WHERE id=$1`, id).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if entry, found, err := repo.Get(f.ctx, legacy); err != nil || !found || entry.Status != domain.StatusArchived {
		t.Fatalf("legacy memory remained in the recall catalogue: %+v %v %v", entry, found, err)
	}
	f.policy.AllowMemoryWrite = false
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	if err := repo.ProfileLifecycle(f.ctx, f.bot, f.user, "group", f.group, id, revision, domain.MemoryRestore); !errors.Is(err, memoryapp.ErrMemoryNotFound) {
		t.Fatalf("restoring revoked profile: %v", err)
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE memories SET purge_after=now()-interval '1 minute' WHERE bot_id=$1 AND archived_at IS NOT NULL AND structured_content @> '{"profile":true}'`, f.bot); err != nil {
		t.Fatal(err)
	}
	if err := repo.PurgeMemoryArchives(f.ctx); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM `+profileRows+` p WHERE bot_id=$1 AND predicate='interest'`, f.bot).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("purged interest evidence still exists: count=%d err=%v", remaining, err)
	}
}

func TestProfileForgetRequiresFreshExplicitEvidence(t *testing.T) {
	f := newMaintenanceFixture(t, 998761)
	repo, _ := NewRepo(f.pool)
	value := "纸雕" + uuid.NewString()[:8]
	text := "我喜欢" + value
	source := f.message(t, text)
	scope := domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(), ScopeType: "group", ScopeID: f.group, AuthorizationEventID: f.event}
	memory := domain.Memory{
		BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(f.group, 10),
		Content: "本人自述：" + text, Origin: domain.OriginExtraction, SubjectType: domain.SubjectUser,
		SubjectID: strconv.FormatInt(f.user, 10), Status: domain.StatusActive, ApprovedBy: "test",
		SourceMessageID: source, SourceSenderID: f.user, SourceConversationID: f.conversation.String(),
		Category: "interest", EvidenceKind: domain.EvidenceSelfReport, StructuredContent: map[string]any{"value": value},
	}
	legacyID, err := repo.Insert(f.ctx, memory)
	if err != nil {
		t.Fatal(err)
	}
	learn := func(id int64, category string, explicit bool) string {
		t.Helper()
		candidate := memory
		candidate.SourceMessageID = id
		candidate.Confidence = 0.95
		candidate.Learning = &domain.LearningProposal{Category: category, Value: value, Evidence: text,
			Action: "remember", Kind: domain.EvidenceSelfReport, Verified: true, Explicit: explicit}
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		if err = LockMemoryMutation(f.ctx, tx, f.bot); err != nil {
			t.Fatal(err)
		}
		_, _, memoryID, err := repo.storeLearnedMemory(f.ctx, tx, scope,
			domain.ExtractionSourceMessage{ID: candidate.SourceMessageID, SenderID: f.user, ProfileLearning: true}, candidate)
		if err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
		return memoryID
	}
	firstID := learn(source, "interest", true)
	additional := f.message(t, text)
	if id := learn(additional, "interest", true); firstID == "" || id != firstID {
		t.Fatalf("expected both original sources to support one profile: %q %q", firstID, id)
	}
	var id string
	var revision time.Time
	if err = f.pool.QueryRow(f.ctx, `SELECT id::text,GREATEST(created_at,lifecycle_at) FROM `+profileRows+` p WHERE source_message_id=$1`, source).Scan(&id, &revision); err != nil {
		t.Fatal(err)
	}
	if err = repo.ProfileLifecycle(f.ctx, f.bot, f.user, "group", f.group, id, revision, domain.MemoryForget); err != nil {
		t.Fatal(err)
	}
	if _, found, err := repo.Get(f.ctx, legacyID); err != nil || found {
		t.Fatalf("legacy memory survived explicit profile forget: %v %v", found, err)
	}
	freshSource := f.message(t, text)
	if id := learn(freshSource, "interest", false); id != "" {
		t.Fatalf("non-explicit evidence relearned the deleted fact: %s", id)
	}
	for _, old := range []int64{source, additional} {
		if id := learn(old, "different model category", true); id != "" {
			t.Fatalf("old source %d restored the fact under a different category: %s", old, id)
		}
	}
	newID := learn(freshSource, "interest", true)
	if newID == "" || newID == firstID {
		t.Fatalf("explicit new evidence did not create a new fact: %q to %q", firstID, newID)
	}
	if id := learn(source, "interest", true); id != "" {
		t.Fatalf("old evidence was applied after relearning: %s", id)
	}
	var freshOnly bool
	if err = f.pool.QueryRow(f.ctx, `SELECT count(*)=1 AND min(message_id)=$2 FROM memory_fact_sources WHERE memory_id=$1`, newID, freshSource).Scan(&freshOnly); err != nil || !freshOnly {
		t.Fatalf("new fact has evidence other than the new message: %v %v", freshOnly, err)
	}
	if err = f.pool.QueryRow(f.ctx, `SELECT updated_at FROM memories WHERE memory_id=$1`, newID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if err = repo.ProfileLifecycle(f.ctx, f.bot, f.user, "group", f.group, newID, revision, domain.MemoryForget); err != nil {
		t.Fatal(err)
	}
	if id := learn(freshSource, "interest", true); id != "" {
		t.Fatalf("second delete reused the relearned source: %s", id)
	}
}

func TestProfileCorrectionPreservesIndependentGroupCopies(t *testing.T) {
	f := newMaintenanceFixture(t, 998771)
	repo, _ := NewRepo(f.pool)
	second := f
	second.group = f.group + 10
	second.conversation = uuid.New()
	second.policy = scopedomain.Default(scopedomain.ScopeGroup, second.group)
	second.policy.Enabled, second.policy.StoreMessages, second.policy.AllowMemoryRead, second.policy.AllowMemoryWrite = true, true, true, true
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO conversations(id,bot_id,kind,target_id,last_message_at) VALUES($1,$2,'group',$3,now())`, second.conversation, f.bot, second.group); err != nil {
		t.Fatal(err)
	}
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, second.policy); err != nil {
		t.Fatal(err)
	}
	var err error
	second.event, _, err = f.scopeRepo.ResolveMemoryAuthorization(f.ctx, f.bot, scopedomain.ScopeGroup, second.group)
	if err != nil {
		t.Fatal(err)
	}
	value := "皮影戏" + uuid.NewString()[:8]
	for _, origin := range []maintenanceFixture{f, second} {
		message := origin.message(t, "我喜欢"+value)
		origin.profile(t, message, "interest", value, domain.StatusActive)
		if _, err := repo.Insert(f.ctx, domain.Memory{BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(origin.group, 10),
			Content: "本人自述：我喜欢" + value, Origin: domain.OriginExtraction, SubjectType: domain.SubjectUser,
			SubjectID: strconv.FormatInt(f.user, 10), Status: domain.StatusActive, ApprovedBy: "test", SourceMessageID: message, SourceSenderID: f.user,
			SourceConversationID: origin.conversation.String(), Category: "interest", EvidenceKind: domain.EvidenceSelfReport,
			StructuredContent: map[string]any{"value": value}}); err != nil {
			t.Fatal(err)
		}
	}
	const newValue = "拍纪录片"
	body := "我不再喜欢" + value + "了，现在喜欢" + newValue
	source := f.message(t, body)
	scope := domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(), ScopeType: "group", ScopeID: f.group, AuthorizationEventID: f.event}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if err = LockMemoryMutation(f.ctx, tx, f.bot); err != nil {
		t.Fatal(err)
	}
	candidate := domain.Memory{BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(f.group, 10), SourceMessageID: source,
		SourceSenderID: f.user, SubjectType: domain.SubjectUser, SubjectID: strconv.FormatInt(f.user, 10),
		Content: body, Origin: domain.OriginExtraction, Confidence: .95,
		Learning: &domain.LearningProposal{Category: "interest", Value: newValue, Previous: value, PreviousQuoted: true, Evidence: body,
			Action: "correct", Kind: domain.EvidenceSelfReport, Verified: true, Explicit: true}}
	if _, _, _, err = repo.storeLearnedMemory(f.ctx, tx, scope,
		domain.ExtractionSourceMessage{ID: candidate.SourceMessageID, SenderID: f.user, ProfileLearning: true}, candidate); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	var profiles, memories int
	if err = f.pool.QueryRow(f.ctx, `SELECT
 (SELECT count(*) FROM `+profileRows+` p WHERE bot_id=$1 AND superseded_at IS NULL AND value=$2),
 (SELECT count(*) FROM memories WHERE bot_id=$1 AND status='active' AND visibility='group')`, f.bot, value).Scan(&profiles, &memories); err != nil || profiles != 1 || memories != 1 {
		t.Fatalf("correction crossed conversation: active profiles=%d memories=%d err=%v", profiles, memories, err)
	}
}

func TestMaintenanceRetiresRevokedAndSupersededEvidence(t *testing.T) {
	f := newMaintenanceFixture(t, 998781)
	options := config.DefaultMemoryMaintenance()
	options.GroupCapacity = 1
	repo, _ := NewRepo(f.pool, options)
	owner := strconv.FormatInt(f.group, 10)
	seed := func(content string) domain.Memory {
		t.Helper()
		return domain.Memory{
			BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: owner, Content: content,
			Origin: domain.OriginExtraction, SubjectType: domain.SubjectGroup, SubjectID: owner,
			Status: domain.StatusCandidate, SourceMessageID: f.message(t, content), SourceSenderID: f.user,
		}
	}
	old := seed("已撤离当前授权范围")
	oldID, err := repo.Insert(f.ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	boundary := f.message(t, "我叫旧称呼")
	f.profile(t, boundary, "address", "旧称呼", domain.StatusSuperseded)
	f.policy.AllowMemoryRead = false
	if err = f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	f.event, _, err = f.scopeRepo.ResolveMemoryAuthorization(f.ctx, f.bot, scopedomain.ScopeGroup, f.group)
	if err != nil {
		t.Fatal(err)
	}
	current := seed("仍能记录但尚未允许读")
	currentID, err := repo.Insert(f.ctx, current)
	if err != nil {
		t.Fatal(err)
	}
	if err = repo.PurgeMemoryArchives(f.ctx); err != nil {
		t.Fatal(err)
	}
	retired, _, err := repo.Get(f.ctx, oldID)
	if err != nil || retired.Status != domain.StatusArchived || retired.ArchiveReason != "source_unavailable" {
		t.Fatalf("revoked candidate = %+v, err = %v", retired, err)
	}
	kept, _, err := repo.Get(f.ctx, currentID)
	if err != nil || kept.Status != domain.StatusCandidate {
		t.Fatalf("write-authorized candidate = %+v, err = %v", kept, err)
	}
	var retiredBoundary bool
	if err = f.pool.QueryRow(f.ctx, `SELECT archived_at IS NOT NULL AND archive_reason='superseded'
 FROM `+profileRows+` p WHERE source_message_id=$1`, boundary).Scan(&retiredBoundary); err != nil || !retiredBoundary {
		t.Fatalf("superseded boundary did not enter retention: %v %v", retiredBoundary, err)
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	admitted, err := groupMaintenanceAdmission(f.ctx, tx, current, options.GroupCapacity)
	if err != nil || admitted {
		t.Fatalf("write-only candidate bypassed capacity: %v %v", admitted, err)
	}
}

func (f maintenanceFixture) profile(t *testing.T, message int64, category, content string, status domain.Status) string {
	t.Helper()
	var id string
	err := f.pool.QueryRow(f.ctx, `WITH item AS (
 INSERT INTO memories(memory_id,bot_id,visibility,owner_key,source_message_id,source_conversation_id,source_sender_id,
   subject_type,subject_id,category,content,evidence_kind,structured_content,status,origin)
 VALUES(gen_random_uuid(),$1,'conversation',$5::uuid::text,$2,$5,$3,'user',$3::bigint::text,$6,$7,'self_report',
   '{"profile":true,"portable":true,"explicit":true}',$8,'extraction')
 RETURNING memory_id
 )
 INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id)
 SELECT gen_random_uuid(),memory_id,$2,$4 FROM item RETURNING memory_id::text`,
		f.bot, message, f.user, f.event, f.conversation, category, content, status).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestDreamingPersistsActionsUsageAndRevocableEvents(t *testing.T) {
	f := newMaintenanceFixture(t, 998791)
	repo, _ := NewRepo(f.pool)
	owner := strconv.FormatInt(f.group, 10)
	save := func(body string, expires time.Time) (string, int64) {
		t.Helper()
		msg := f.message(t, body)
		id, err := repo.Insert(f.ctx, domain.Memory{
			BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: owner, Content: body,
			Origin: domain.OriginExtraction, SubjectType: domain.SubjectGroup, SubjectID: owner,
			Status: domain.StatusActive, ApprovedBy: "test", SourceMessageID: msg, SourceSenderID: f.user,
			SourceConversationID: f.conversation.String(), EvidenceKind: domain.EvidenceFact, Category: "schedule", ExpiresAt: expires,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id, msg
	}
	update, _ := save("旧群规周一检查", time.Time{})
	merge, mergedSource := save("新版周五检查安排是本群群规", time.Time{})
	target, _ := save("本群周五检查", time.Time{})
	compress, _ := save("据公告，本群周二核对手册", time.Time{})
	forget, source := save("昨天临时抽签", time.Now().Add(-time.Hour))
	if _, err := f.pool.Exec(f.ctx, `UPDATE memories SET updated_at=clock_timestamp()-interval '10 days' WHERE memory_id=$1`, update); err != nil {
		t.Fatal(err)
	}
	model := maintenanceHTTPEvaluator(t, repo, func(payload string) string {
		for _, id := range []string{update, merge, target, compress, forget} {
			if !strings.Contains(payload, id) {
				t.Errorf("missing memory from maintenance model")
			}
		}
		return fmt.Sprintf(`{"actions":[
 {"id":%q,"operation":"UPDATE","target_id":%q},
 {"id":%q,"operation":"MERGE","target_id":%q},
 {"id":%q,"operation":"COMPRESS","content":"本群周二核对手册"},
 {"id":%q,"operation":"FORGET","reason":"expired"}]}`, update, target, merge, target, compress, forget)
	})
	model.Configure(config.DefaultMemoryMaintenance(), repo.ReserveDreamTokens, repo.RecordDreamUsage)
	worker := memoryapp.NewMaintenanceWorker(repo, model, slog.New(slog.DiscardHandler), 1)
	if err := worker.RunOnce(f.ctx); err != nil {
		t.Fatal(err)
	}
	jobs, total, err := repo.ListMaintenanceJobs(f.ctx, f.bot, "succeeded", 1, 10)
	if err != nil || total != 1 || len(jobs) != 1 || jobs[0].ItemsChanged != 4 || jobs[0].ItemsExamined != 5 ||
		jobs[0].TokenUpperBound == 0 || jobs[0].InputTokens == nil || *jobs[0].InputTokens != 11 ||
		jobs[0].OutputTokens == nil || *jobs[0].OutputTokens != 7 || jobs[0].ActionCounts["KEEP"] != 1 {
		t.Fatalf("maintenance job = %+v total=%d err=%v", jobs, total, err)
	}
	if _, ok, err := repo.Get(f.ctx, forget); err != nil || ok {
		t.Fatalf("forgotten memory found: %t %v", ok, err)
	}
	var sealed bool
	if err := f.pool.QueryRow(f.ctx, `SELECT EXISTS(SELECT 1 FROM forgotten_memory_origins WHERE memory_id=$1 AND message_id=$2)`, forget, source).Scan(&sealed); err != nil || !sealed {
		t.Fatalf("forgotten source sealed: %t %v", sealed, err)
	}
	var linked bool
	if err := f.pool.QueryRow(f.ctx, `SELECT EXISTS(SELECT 1 FROM memory_fact_sources WHERE memory_id=$1 AND message_id=$2)`,
		target, mergedSource).Scan(&linked); err != nil || !linked {
		t.Fatalf("merged source linked: %t %v", linked, err)
	}
	if item, ok, err := repo.Get(f.ctx, compress); err != nil || !ok || item.Content != "本群周二核对手册" {
		t.Fatalf("compressed memory = %+v %v %v", item, ok, err)
	}
	events, total, found, err := repo.ListMemoryEvents(f.ctx, f.bot, target, 1, 10)
	if err != nil || !found || total != 2 || len(events) != 2 || events[0].RelatedMemoryID == "" {
		t.Fatalf("target history = %+v total=%d found=%t err=%v", events, total, found, err)
	}
	if _, _, found, err = repo.ListMemoryEvents(f.ctx, f.bot+1, target, 1, 10); err != nil || found {
		t.Fatalf("cross-account event history: %t %v", found, err)
	}
	policy := scopedomain.Default(scopedomain.ScopeGroup, f.group)
	policy.AllowMemoryWrite = false
	policy.Enabled, policy.StoreMessages, policy.AllowMemoryRead = true, true, true
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, policy); err != nil {
		t.Fatal(err)
	}
	if _, _, found, err = repo.ListMemoryEvents(f.ctx, f.bot, target, 1, 10); err != nil || found {
		t.Fatalf("event after authorization changed: %t %v", found, err)
	}
	if jobs, total, err = repo.ListMaintenanceJobs(f.ctx, f.bot, "", 1, 10); err != nil || total != 0 || len(jobs) != 0 {
		t.Fatalf("maintenance history after authorization changed: %+v %d %v", jobs, total, err)
	}
}

func TestDreamingConsolidatesProfilesAcrossDisplayCategories(t *testing.T) {
	f := newMaintenanceFixture(t, 998801)
	f.policy.AllowHistoryRead = true
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	var authorized bool
	var err error
	f.event, authorized, err = f.scopeRepo.ResolveMemoryAuthorization(f.ctx, f.bot, scopedomain.ScopeGroup, f.group)
	if err != nil || !authorized {
		t.Fatalf("history-readable fixture authorization: %v", err)
	}

	repo, _ := NewRepo(f.pool)
	scope := domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(),
		ScopeType: "group", ScopeID: f.group, AuthorizationEventID: f.event}
	save := func(category, value, content, evidence string) (string, int64) {
		t.Helper()
		message := f.message(t, evidence)
		item := domain.Memory{BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(f.group, 10),
			Content: content, SourceMessageID: message, SourceSenderID: f.user, SubjectType: domain.SubjectUser,
			SubjectID: strconv.FormatInt(f.user, 10), Confidence: 0.95,
			Learning: &domain.LearningProposal{Action: "remember", Category: category, Value: value, Evidence: evidence,
				Kind: domain.EvidenceSelfReport, Verified: true, Explicit: true}}
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		if err = LockMemoryMutation(f.ctx, tx, f.bot); err != nil {
			t.Fatal(err)
		}
		created, _, id, err := repo.storeLearnedMemory(f.ctx, tx, scope,
			domain.ExtractionSourceMessage{ID: message, SenderID: f.user, ProfileLearning: true}, item)
		if err != nil || !created {
			t.Fatalf("created=%v: %v", created, err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
		return id, message
	}
	target, first := save("饮食偏好", "芋头糕", "喜欢芋头糕", "我喜欢吃芋头糕，请记下。")
	donor, second := save("口味", "芋头糕", "爱吃芋头糕", "请记得芋头糕是我爱吃的。")
	address, _ := save("称呼", "芋头糕", "自称芋头糕", "请以后叫我芋头糕。")
	model := maintenanceHTTPEvaluator(t, repo, func(payload string) string {
		if !strings.Contains(payload, "请记得芋头糕是我爱吃的。") || !strings.Contains(payload, address) {
			t.Error("Dreaming did not receive authorized source evidence and the independent item")
		}
		return fmt.Sprintf(`{"actions":[{"id":%q,"operation":"MERGE","target_id":%q}]}`, donor, target)
	})
	model.Configure(config.DefaultMemoryMaintenance(), repo.ReserveDreamTokens, repo.RecordDreamUsage)
	worker := memoryapp.NewMaintenanceWorker(repo, model, slog.New(slog.DiscardHandler), 1)
	if err := worker.RunOnce(f.ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]domain.Status{target: domain.StatusActive, donor: domain.StatusSuperseded, address: domain.StatusActive} {
		item, found, err := repo.Get(f.ctx, id)
		if err != nil || !found || item.Status != want {
			t.Fatalf("status=%s want=%s: %v", item.Status, want, err)
		}
	}
	var linked int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM memory_fact_sources WHERE memory_id=$1 AND message_id IN ($2,$3)",
		target, first, second).Scan(&linked); err != nil || linked != 2 {
		t.Fatalf("linked evidence=%d: %v", linked, err)
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id)
 SELECT bot_id,$2,platform_message_id,sender_id,sender_id FROM messages WHERE id=$1`, first, f.group); err != nil {
		t.Fatal(err)
	}
	profile, err := repo.ProfileDetail(f.ctx, domain.ProfileConsoleQuery{Kind: "personal", BotID: f.bot, ID: f.user, Page: 1, Limit: 20})
	if err != nil || len(profile.Items) != 2 {
		t.Fatalf("profile after recall has %d items: %v", len(profile.Items), err)
	}
	for _, entry := range profile.Items {
		if entry.ID == target && (len(entry.Evidence) != 1 || entry.Evidence[0].MessageID != strconv.FormatInt(second, 10)) {
			t.Fatalf("recall exposed unexpected evidence: %+v", entry.Evidence)
		}
	}
}
