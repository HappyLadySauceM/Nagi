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
			return `{"archive":[{"id":"alien","reason":"expired"}]}`
		}
		return fmt.Sprintf(`{"archive":[{"id":%q,"reason":"expired"}]}`, oldID)
	})
	worker := memoryapp.NewMaintenanceWorker(repo, model, slog.New(slog.DiscardHandler))
	if err = worker.RunOnce(f.ctx); err == nil {
		t.Fatal("invalid model response succeeded")
	}
	stored, _, err := repo.Get(f.ctx, oldID)
	if err != nil || stored.Status != domain.StatusActive {
		t.Fatalf("invalid decision mutated memory: %+v %v", stored, err)
	}
	if _, err = f.pool.Exec(f.ctx, `UPDATE memory_maintenance_runs SET next_review_at='1970-01-01' WHERE bot_id=$1`, f.bot); err != nil {
		t.Fatal(err)
	}
	if err = worker.RunOnce(f.ctx); err != nil {
		t.Fatal(err)
	}
	stored, _, err = repo.Get(f.ctx, oldID)
	if err != nil || stored.Status != domain.StatusArchived || stored.ArchiveReason != domain.ArchiveExpired || stored.PurgeAfter.IsZero() {
		t.Fatalf("archive state = %+v, err=%v", stored, err)
	}
	result, err := repo.MemorySummary(f.ctx, f.bot)
	if err != nil || result.Total != 1 || result.Active != 1 {
		t.Fatalf("archived memory reached summary: %+v, err=%v", result, err)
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
		t.Helper()
		var id string
		err := f.pool.QueryRow(f.ctx, `
 INSERT INTO personal_profile_observations(bot_id,user_id,source_message_id,authorization_event_id,predicate,value,portable,explicit,forget,created_at)
 VALUES($1,$2,$3,$4,$5,$6,true,true,false,now()) RETURNING id::text`, f.bot, f.user, message, f.event, predicate, text).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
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
				return fmt.Sprintf(`{"archive":[{"id":%q,"reason":"low_use"}]}`, id)
			}
		}
		t.Error("expected profile assessment input")
		return `{"archive":[]}`
	})
	worker := memoryapp.NewMaintenanceWorker(repo, model, slog.New(slog.DiscardHandler))
	if err := worker.RunOnce(f.ctx); err != nil {
		t.Fatal(err)
	}
	id, ok := selected.Load().(string)
	if !ok {
		t.Fatal("profile was never evaluated")
	}
	var archived int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM personal_profile_observations WHERE bot_id=$1 AND archived_at IS NOT NULL`, f.bot).Scan(&archived); err != nil || archived != 2 {
		t.Fatalf("archive did not cover equivalent evidence: count=%d err=%v", archived, err)
	}
	var revision time.Time
	if err := f.pool.QueryRow(f.ctx, `SELECT GREATEST(created_at,lifecycle_at) FROM personal_profile_observations WHERE id=$1`, id).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if err := repo.ProfileLifecycle(f.ctx, f.bot, f.user, "group", f.group, id, revision, domain.MemoryRestore); err != nil {
		t.Fatal(err)
	}
	if err := repo.ProfileLifecycle(f.ctx, f.bot, f.user, "group", f.group, id, revision, domain.MemoryArchive); !errors.Is(err, memoryapp.ErrMemoryStatusConflict) {
		t.Fatalf("outdated revision was accepted: %v", err)
	}
	if err := f.pool.QueryRow(f.ctx, `SELECT lifecycle_at FROM personal_profile_observations WHERE id=$1`, id).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	legacy, err := repo.Insert(f.ctx, domain.Memory{BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(f.group, 10),
		Content: "本人自述：我喜欢" + value, Origin: domain.OriginExtraction, SubjectType: domain.SubjectUser, SubjectID: strconv.FormatInt(f.user, 10),
		Status: domain.StatusActive, ApprovedBy: "test", SourceMessageID: first, SourceSenderID: f.user})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ProfileLifecycle(f.ctx, f.bot, f.user, "group", f.group, id, revision, domain.MemoryArchive); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(f.ctx, `SELECT lifecycle_at FROM personal_profile_observations WHERE id=$1`, id).Scan(&revision); err != nil {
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
	if _, err := f.pool.Exec(f.ctx, `UPDATE personal_profile_observations SET purge_after=now()-interval '1 minute' WHERE bot_id=$1 AND archived_at IS NOT NULL`, f.bot); err != nil {
		t.Fatal(err)
	}
	if err := repo.PurgeMemoryArchives(f.ctx); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM personal_profile_observations WHERE bot_id=$1 AND predicate='interest'`, f.bot).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("purged interest evidence still exists: count=%d err=%v", remaining, err)
	}
}

func TestProfileForgetRemovesLegacyCopyAndBlocksNewDerivedItems(t *testing.T) {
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
		SourceMessageID: source, SourceSenderID: f.user,
	}
	legacyID, err := repo.Insert(f.ctx, memory)
	if err != nil {
		t.Fatal(err)
	}
	learn := func(id int64) {
		t.Helper()
		candidate := memory
		candidate.SourceMessageID = id
		candidate.Confidence = 0.95
		candidate.ProfileProposal = &domain.ProfileProposal{Predicate: "interest", Value: value, Evidence: text, Operation: "learn", Scope: "personal"}
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		if err = LockMemoryMutation(f.ctx, tx, f.bot); err != nil {
			t.Fatal(err)
		}
		if err = repo.storeProfileObservation(f.ctx, tx, scope, candidate); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	learn(source)
	var id string
	var revision time.Time
	if err = f.pool.QueryRow(f.ctx, `SELECT id::text,created_at FROM personal_profile_observations WHERE source_message_id=$1`, source).Scan(&id, &revision); err != nil {
		t.Fatal(err)
	}
	if err = repo.ProfileLifecycle(f.ctx, f.bot, f.user, "group", f.group, id, revision, domain.MemoryForget); err != nil {
		t.Fatal(err)
	}
	if _, found, err := repo.Get(f.ctx, legacyID); err != nil || found {
		t.Fatalf("legacy memory survived explicit profile forget: %v %v", found, err)
	}
	freshSource := f.message(t, text)
	learn(freshSource)
	var remaining int
	if err = f.pool.QueryRow(f.ctx, `SELECT count(*) FROM personal_profile_observations WHERE bot_id=$1 AND user_id=$2`, f.bot, f.user).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("forgotten profile returned after replay: %d %v", remaining, err)
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	observation, valid := legacyProfileIdentity(memory)
	blocked, err := profileCopyBlocked(f.ctx, tx, scope, freshSource, f.user, observation)
	if !valid || err != nil || !blocked {
		t.Fatalf("forgotten group copy returned after replay: valid=%v blocked=%v err=%v", valid, blocked, err)
	}
}

func TestExplicitPortableForgetRemovesIndependentGroupCopies(t *testing.T) {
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
		if _, err := f.pool.Exec(f.ctx, `
 INSERT INTO personal_profile_observations(bot_id,user_id,source_message_id,authorization_event_id,predicate,value,portable,explicit,forget,created_at)
 VALUES($1,$2,$3,$4,'interest',$5,true,true,false,now())`, f.bot, f.user, message, origin.event, value); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.Insert(f.ctx, domain.Memory{BotID: f.bot, Visibility: domain.VisibilityGroup, OwnerKey: strconv.FormatInt(origin.group, 10),
			Content: "本人自述：我喜欢" + value, Origin: domain.OriginExtraction, SubjectType: domain.SubjectUser,
			SubjectID: strconv.FormatInt(f.user, 10), Status: domain.StatusActive, ApprovedBy: "test", SourceMessageID: message, SourceSenderID: f.user}); err != nil {
			t.Fatal(err)
		}
	}
	source := f.message(t, "我不再喜欢"+value+"了")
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
		Content: "我不再喜欢" + value + "了", Origin: domain.OriginExtraction, Confidence: .95,
		ProfileProposal: &domain.ProfileProposal{Predicate: "interest", Value: value, Evidence: "我不再喜欢" + value + "了", Operation: "forget", Scope: "personal"}}
	if err = repo.storeProfileObservation(f.ctx, tx, scope, candidate); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	var profiles, memories int
	if err = f.pool.QueryRow(f.ctx, `SELECT
 (SELECT count(*) FROM personal_profile_observations WHERE bot_id=$1),
 (SELECT count(*) FROM memories WHERE bot_id=$1)`, f.bot).Scan(&profiles, &memories); err != nil || profiles != 0 || memories != 0 {
		t.Fatalf("portable forget incomplete: profiles=%d memories=%d err=%v", profiles, memories, err)
	}
	freshSource := second.message(t, "我喜欢"+value)
	tx, err = f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	scope.ConversationID, scope.ScopeID, scope.AuthorizationEventID = second.conversation.String(), second.group, second.event
	o := domain.ProfileObservation{Predicate: "interest", Value: value, Portable: true}
	portableBlocked, err := profileCopyBlocked(f.ctx, tx, scope, freshSource, f.user, o)
	if err != nil || !portableBlocked {
		t.Fatalf("portable replay blocked=%v err=%v", portableBlocked, err)
	}
	o.Portable = false
	localBlocked, err := profileCopyBlocked(f.ctx, tx, scope, freshSource, f.user, o)
	if err != nil || localBlocked {
		t.Fatalf("independent new local value blocked=%v err=%v", localBlocked, err)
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
	if _, err = f.pool.Exec(f.ctx, `
 INSERT INTO personal_profile_observations(bot_id,user_id,source_message_id,authorization_event_id,predicate,value,portable,explicit,forget,created_at,superseded_at)
 VALUES($1,$2,$3,$4,'address','旧称呼',true,true,false,now(),now())`, f.bot, f.user, boundary, f.event); err != nil {
		t.Fatal(err)
	}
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
 FROM personal_profile_observations WHERE source_message_id=$1`, boundary).Scan(&retiredBoundary); err != nil || !retiredBoundary {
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
