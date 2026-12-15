//go:build integration

// Profile console integration through the real router and PostgreSQL.
// 档案控制台通过实际路由和 PostgreSQL 集成验证。
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	memoryinfra "github.com/HappyLadySauceM/Nagi/internal/memory/infrastructure"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestMemoryProfileConsole(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Open(t)
	repo, err := memoryinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	scopes, err := scopeinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	svcCtx := testContext()
	svcCtx.Accounts = svc.NewAccounts()
	svcCtx.Memory, err = memoryapp.NewService(repo)
	if err != nil {
		t.Fatal(err)
	}
	const token = "profile-console-fixture"
	svcCtx.Config.Server.AdminToken = token
	bot := time.Now().UnixMicro()
	other := bot + 1
	const (
		user    = 990011
		group   = 990021
		second  = 990022
		blocked = 990023
	)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO bot_accounts(bot_id,nickname) VALUES ($1,'Console fixture A'),($2,'Console fixture B')`, bot, other)
	t.Cleanup(func() {
		for _, table := range []string{"memory_events", "memory_maintenance_runs", "memory_replacements", "memories", "messages", "conversations", "scope_policies", "scope_memory_authorization_events", "bot_accounts"} {
			exec("DELETE FROM "+table+" WHERE bot_id IN ($1,$2)", bot, other)
		}
	})
	for _, id := range []int64{bot, other} {
		client := obapp.NewClientService(nil, time.Second, svcCtx.Logger)
		if err := client.BindIdentity(obdomain.BotID(id)); err != nil {
			t.Fatal(err)
		}
		if err := svcCtx.Accounts.Add(svc.NewAccountConnection(fmt.Sprint(id), id, client)); err != nil {
			t.Fatal(err)
		}
	}
	policy := func(botID int64, kind scopedomain.ScopeType, target int64, allowRead bool) int64 {
		t.Helper()
		p := scopedomain.Default(kind, target)
		p.AllowHistoryRead = false
		p.Enabled, p.StoreMessages, p.AllowMemoryRead, p.AllowMemoryWrite = true, true, allowRead, true
		p.ReplyMode = scopedomain.ModeIntentBased
		if err := scopes.Upsert(ctx, botID, p); err != nil {
			t.Fatal(err)
		}
		event, allowed, err := scopes.ResolveMemoryAuthorization(ctx, botID, kind, target)
		if err != nil || !allowed || event == 0 {
			t.Fatalf("authorization event=%d allowed=%v err=%v", event, allowed, err)
		}
		return event
	}
	source := func(botID int64, kind scopedomain.ScopeType, target, sender, platformID int64, value string, readable, explicit bool) {
		t.Helper()
		event := policy(botID, kind, target, readable)
		conversation := uuid.New()
		exec(`INSERT INTO conversations(id,bot_id,kind,target_id) VALUES ($1,$2,$3,$4)`, conversation, botID, kind, target)
		exec(`WITH source AS (
			INSERT INTO messages(conversation_id,bot_id,direction,platform_message_id,sender_id,text_content,segments,memory_authorization_event_id)
			VALUES ($1,$2,'incoming',$3,$4,$5,jsonb_build_array(jsonb_build_object('type','text','data',jsonb_build_object('text',$5::text))),$6)
			RETURNING id,created_at
		), item AS (
			INSERT INTO memories(memory_id,bot_id,visibility,owner_key,source_message_id,source_conversation_id,source_sender_id,
				subject_type,subject_id,category,content,evidence_kind,structured_content,status,origin,created_at,updated_at)
			SELECT gen_random_uuid(),$2,'conversation',$1::uuid::text,id,$1,$4,'user',$4::bigint::text,'interest',$5,'self_report',
				jsonb_build_object('profile',true,'portable',$7::boolean,'explicit',$8::boolean),
                CASE WHEN $8 THEN 'active' ELSE 'candidate' END,'extraction',created_at,created_at FROM source
			RETURNING memory_id,source_message_id
		)
		INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id)
		SELECT gen_random_uuid(),memory_id,source_message_id,$6 FROM item`,
			conversation, botID, platformID, sender, value, event, kind == scopedomain.ScopeGroup, explicit)
	}
	source(bot, scopedomain.ScopeGroup, group, user, 100, "南山徒步", true, true)
	source(bot, scopedomain.ScopeGroup, second, user, 101, "城市骑行", true, true)
	source(bot, scopedomain.ScopeGroup, blocked, user, 102, "未授权观察", false, true)
	source(bot, scopedomain.ScopePrivate, user, user, 103, "私聊兴趣夹具", false, true)
	source(bot, scopedomain.ScopePrivate, user+1, user+1, 104, "待入档兴趣", true, false)
	source(other, scopedomain.ScopeGroup, group, user, 105, "另一个账号的观察", true, true)
	for _, groupMemory := range []struct {
		bot, id int64
		text    string
	}{
		{bot, group, "活动在周六集合"},
		{bot, blocked, "受限群记录"},
		{other, group, "另一个账号的群记录"},
	} {
		if _, err := repo.Insert(ctx, domain.Memory{
			BotID: groupMemory.bot, OwnerKey: strconv.FormatInt(groupMemory.id, 10), Content: groupMemory.text,
			Visibility: domain.VisibilityGroup, Status: domain.StatusActive, ApprovedBy: "fixture",
		}); err != nil {
			t.Fatal(err)
		}
	}
	handler := New(svcCtx, svcCtx.Logger)
	request := func(method, path, bearer string, body any, status int) json.RawMessage {
		t.Helper()
		var payload []byte
		if body != nil {
			payload, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(payload))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, out.Code, status, out.Body.String())
		}
		var envelope struct{ Data json.RawMessage }
		if err := json.Unmarshal(out.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Data
	}
	base := "/api/v1/memory-profiles"
	account := fmt.Sprintf("?bot_id=%d", bot)
	request(http.MethodGet, base+account+"&kind=personal", "", nil, http.StatusUnauthorized)
	svcCtx.Config.Server.AdminToken = ""
	localHandler := New(svcCtx, svcCtx.Logger)
	svcCtx.Config.Server.AdminToken = token
	local := httptest.NewRecorder()
	localHandler.ServeHTTP(local, httptest.NewRequest(http.MethodGet, base+account+"&kind=personal", nil))
	if local.Code != http.StatusOK || local.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("local profile read status=%d cache=%q", local.Code, local.Header().Get("Cache-Control"))
	}
	raw := request(http.MethodGet, base+account+"&kind=personal", token, nil, http.StatusOK)
	var profiles domain.ProfileConsolePage[domain.ProfileConsoleRecord]
	if err := json.Unmarshal(raw, &profiles); err != nil || profiles.Total != 2 || len(profiles.Items) != 2 {
		t.Fatalf("profiles=%+v err=%v", profiles, err)
	}
	for _, item := range profiles.Items {
		switch item.ID {
		case strconv.Itoa(user):
			if item.Active != 2 || item.Candidate != 0 {
				t.Fatalf("active profile=%+v", item)
			}
		case strconv.Itoa(user + 1):
			if item.Active != 0 || item.Candidate != 1 {
				t.Fatalf("candidate profile=%+v", item)
			}
		default:
			t.Fatalf("unexpected profile=%+v", item)
		}
	}
	raw = request(http.MethodGet, fmt.Sprintf("%s/personal/%d", base, user+1)+account, token, nil, http.StatusOK)
	if strings.Contains(string(raw), "待入档兴趣") || !strings.Contains(string(raw), `"state":"candidate"`) {
		t.Fatalf("candidate content was disclosed or state was lost: %s", raw)
	}
	raw = request(http.MethodGet, base+account+"&kind=personal&q=徒步", token, nil, http.StatusOK)
	if err := json.Unmarshal(raw, &profiles); err != nil || profiles.Total != 1 || len(profiles.Items) != 1 {
		t.Fatalf("authorized search profiles=%+v err=%v", profiles, err)
	}
	raw = request(http.MethodGet, base+account+"&kind=personal&q=未授权观察", token, nil, http.StatusOK)
	if err := json.Unmarshal(raw, &profiles); err != nil || profiles.Total != 0 || len(profiles.Items) != 0 {
		t.Fatalf("unauthorized search profiles=%+v err=%v", profiles, err)
	}
	profile := fmt.Sprintf("%s/personal/%d", base, user)
	raw = request(http.MethodGet, profile+account, token, nil, http.StatusOK)
	var details domain.ProfileConsoleDetail
	if err := json.Unmarshal(raw, &details); err != nil || details.Total != 2 || details.Capacity == 0 {
		t.Fatalf("detail=%+v err=%v", details, err)
	}
	entry := details.Items[0]
	actionPath := profile + "/entries/" + entry.ID + account
	action := map[string]any{"action": "archive", "source_kind": "group", "source_id": strconv.Itoa(blocked), "expected_updated_at": entry.UpdatedAt}
	request(http.MethodPatch, actionPath, token, action, http.StatusNotFound)
	action["source_id"] = entry.SourceID
	request(http.MethodPatch, actionPath, token, action, http.StatusOK)
	request(http.MethodPatch, actionPath, token, action, http.StatusConflict)
	raw = request(http.MethodGet, profile+account, token, nil, http.StatusOK)
	if err := json.Unmarshal(raw, &details); err != nil || details.Archived != 1 || details.Active != 1 || details.Total != 1 || len(details.Items) != 1 || details.Items[0].ID == entry.ID {
		t.Fatalf("archived detail=%+v err=%v", details, err)
	}
	raw = request(http.MethodGet, profile+account+"&view=archived", token, nil, http.StatusOK)
	if err := json.Unmarshal(raw, &details); err != nil || details.Total != 1 || len(details.Items) != 1 || details.Items[0].ID != entry.ID {
		t.Fatalf("archive view=%+v err=%v", details, err)
	}
	archived := details.Items[0]
	action["action"], action["expected_updated_at"] = "restore", archived.UpdatedAt
	revokeID, err := strconv.ParseInt(archived.SourceID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	policy(bot, scopedomain.ScopeGroup, revokeID, false)
	request(http.MethodPatch, actionPath, token, action, http.StatusNotFound)
	raw = request(http.MethodGet, profile+account, token, nil, http.StatusOK)
	if strings.Contains(string(raw), archived.Content) || strings.Contains(string(raw), "另一个账号") || strings.Contains(string(raw), "私聊兴趣夹具") {
		t.Fatalf("response contains restricted entries: %s", raw)
	}
	raw = request(http.MethodGet, profile+account+"&view=archived", token, nil, http.StatusOK)
	if err := json.Unmarshal(raw, &details); err != nil || details.Total != 0 || len(details.Items) != 0 {
		t.Fatalf("restricted archive=%+v err=%v", details, err)
	}
	raw = request(http.MethodGet, base+account+"&kind=group", token, nil, http.StatusOK)
	if strings.Contains(string(raw), strconv.Itoa(blocked)) {
		t.Fatalf("group list contains restricted identity: %s", raw)
	}

	const draftGroup = 990024
	policy(bot, scopedomain.ScopeGroup, draftGroup, true)
	candidateID, err := repo.Insert(ctx, domain.Memory{
		BotID: bot, OwnerKey: strconv.Itoa(draftGroup), Content: "待审批的群约定",
		Visibility: domain.VisibilityGroup, Status: domain.StatusCandidate,
	})
	if err != nil {
		t.Fatal(err)
	}
	candidate, found, err := repo.Get(ctx, candidateID)
	if err != nil || !found {
		t.Fatalf("group candidate unavailable: %v", err)
	}
	if err := repo.GroupMemoryLifecycle(ctx, bot, draftGroup, candidateID, candidate.UpdatedAt, domain.MemoryArchive); err != nil {
		t.Fatal(err)
	}
	groupPath := fmt.Sprintf("%s/group/%d", base, draftGroup)
	raw = request(http.MethodGet, groupPath+account+"&view=archived", token, nil, http.StatusOK)
	if err := json.Unmarshal(raw, &details); err != nil || details.Archived != 1 || len(details.Items) != 1 ||
		details.Items[0].ArchivePreviousStatus != "candidate" || !details.Items[0].Restorable {
		t.Fatalf("archived group candidate=%+v err=%v", details, err)
	}
	action["source_id"], action["expected_updated_at"] = strconv.Itoa(draftGroup), details.Items[0].UpdatedAt
	request(http.MethodPatch, groupPath+"/entries/"+candidateID+account, token, action, http.StatusOK)
	candidate, found, err = repo.Get(ctx, candidateID)
	if err != nil || !found || candidate.Status != domain.StatusCandidate {
		t.Fatalf("restored group candidate status=%s found=%v err=%v", candidate.Status, found, err)
	}
	const manualGroup = 990025
	event := policy(bot, scopedomain.ScopeGroup, manualGroup, true)
	conversation := uuid.New()
	exec(`INSERT INTO conversations(id,bot_id,kind,target_id) VALUES ($1,$2,'group',$3)`, conversation, bot, manualGroup)
	var sourceID int64
	const evidence = "编织使用蓝线，纠正为白线"
	if err := pool.QueryRow(ctx, `INSERT INTO messages(conversation_id,bot_id,direction,platform_message_id,
 sender_id,text_content,segments,memory_authorization_event_id)
 VALUES($1,$2,'incoming',106,$3,$4,jsonb_build_array(jsonb_build_object('type','text')),$5)
 RETURNING id`, conversation, bot, user, evidence, event).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	write := map[string]any{
		"source_conversation_id": conversation.String(),
		"source_message_id":      strconv.FormatInt(sourceID, 10),
		"content":                "蓝线",
		"category":               "编织偏好",
	}
	groupPath = fmt.Sprintf("%s/group/%d", base, manualGroup)
	wrongProfile := fmt.Sprintf("%s/personal/%d/entries", base, user+1)
	request(http.MethodPost, wrongProfile+account, token, write, http.StatusNotFound)
	request(http.MethodPost, groupPath+"/entries"+fmt.Sprintf("?bot_id=%d", other), token, write, http.StatusNotFound)
	request(http.MethodPost, groupPath+"/entries"+account, "", write, http.StatusUnauthorized)
	write["content"] = "来源中没有的值"
	request(http.MethodPost, groupPath+"/entries"+account, token, write, http.StatusBadRequest)
	write["content"] = "蓝线"
	request(http.MethodPost, groupPath+"/entries"+account, token, write, http.StatusOK)
	request(http.MethodPost, profile+"/entries"+account, token, write, http.StatusOK)
	raw = request(http.MethodGet, profile+account, token, nil, http.StatusOK)
	if !strings.Contains(string(raw), "蓝线") {
		t.Fatalf("personal profile missing its evidence-bound entry: %s", raw)
	}
	raw = request(http.MethodGet, groupPath+account, token, nil, http.StatusOK)
	if err := json.Unmarshal(raw, &details); err != nil || len(details.Items) != 1 ||
		details.Items[0].Content != "蓝线" || details.Items[0].Category != "编织偏好" ||
		details.Items[0].SourceConversationID != conversation.String() ||
		len(details.Items[0].Evidence) != 1 || details.Items[0].Evidence[0].MessageID != strconv.FormatInt(sourceID, 10) ||
		details.Items[0].Evidence[0].Snippet != nil {
		t.Fatalf("manual evidence detail with history disabled=%+v err=%v", details, err)
	}
	withHistory := scopedomain.Default(scopedomain.ScopeGroup, manualGroup)
	withHistory.Enabled, withHistory.AllowMemoryRead, withHistory.AllowMemoryWrite, withHistory.AllowHistoryRead = true, true, true, true
	withHistory.ReplyMode = scopedomain.ModeIntentBased
	if err := scopes.Upsert(ctx, bot, withHistory); err != nil {
		t.Fatal(err)
	}
	raw = request(http.MethodGet, groupPath+account, token, nil, http.StatusOK)
	if err := json.Unmarshal(raw, &details); err != nil || len(details.Items) != 1 || len(details.Items[0].Evidence) != 1 ||
		details.Items[0].Evidence[0].Snippet == nil || *details.Items[0].Evidence[0].Snippet != evidence {
		t.Fatalf("manual evidence detail with history enabled=%+v err=%v", details, err)
	}
	created := details.Items[0]
	createdEvents := request(http.MethodGet, "/api/v1/memories/"+created.ID+"/events"+account, token, nil, http.StatusOK)
	if !strings.Contains(string(createdEvents), `"operation":"CREATE"`) {
		t.Fatalf("new entry missing create event: %s", createdEvents)
	}
	write["content"], write["expected_updated_at"] = "白线", created.UpdatedAt
	correctURL := groupPath + "/entries/" + created.ID + account
	request(http.MethodPut, correctURL, token, write, http.StatusOK)
	request(http.MethodPut, correctURL, token, write, http.StatusConflict)
	write["content"] = "蓝线"
	request(http.MethodPost, groupPath+"/entries"+account, token, write, http.StatusConflict)
	raw = request(http.MethodGet, profile+account, token, nil, http.StatusOK)
	if err := json.Unmarshal(raw, &details); err != nil {
		t.Fatal(err)
	}
	var personalEntryFound bool
	for _, entry := range details.Items {
		if entry.SourceConversationID == conversation.String() && entry.Content == "蓝线" {
			personalEntryFound = true
		}
		if entry.Content == "白线" {
			t.Fatalf("group correction changed the personal profile: %+v", entry)
		}
	}
	if !personalEntryFound {
		t.Fatal("group correction removed the personal entry")
	}
	raw = request(http.MethodGet, groupPath+account, token, nil, http.StatusOK)
	if err := json.Unmarshal(raw, &details); err != nil || len(details.Items) != 1 || details.Items[0].Content != "白线" {
		t.Fatalf("corrected group profile=%+v err=%v", details, err)
	}
	correctedEventsURL := "/api/v1/memories/" + details.Items[0].ID + "/events" + account
	correctedEvents := request(http.MethodGet, correctedEventsURL, token, nil, http.StatusOK)
	if !strings.Contains(string(correctedEvents), `"operation":"CORRECT"`) {
		t.Fatalf("corrected entry missing event: %s", correctedEvents)
	}
	old, found, err := repo.Get(ctx, created.ID)
	if err != nil || !found || old.Status != domain.StatusSuperseded {
		t.Fatalf("replaced profile state=%+v found=%v err=%v", old, found, err)
	}
	withHistory.AllowMemoryWrite = false
	if err := scopes.Upsert(ctx, bot, withHistory); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, correctedEventsURL, token, nil, http.StatusNotFound)
	request(http.MethodGet, groupPath+account, token, nil, http.StatusNotFound)
	request(http.MethodPost, groupPath+"/entries"+account, token, write, http.StatusNotFound)
	raw = request(http.MethodGet, profile+account, token, nil, http.StatusOK)
	if strings.Contains(string(raw), "蓝线") {
		t.Fatalf("personal profile returned revoked evidence: %s", raw)
	}

}
