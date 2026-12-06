//go:build integration

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/cmd/app/svc"
	conversationapp "github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	memoryinfra "github.com/HappyLadySauceM/Nagi/internal/memory/infrastructure"
	obapp "github.com/HappyLadySauceM/Nagi/internal/onebot/application"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopeapp "github.com/HappyLadySauceM/Nagi/internal/scope/application"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestResearchConsentAndAnonymousExport(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Open(t)
	base := testContext()
	base.Config.Server.AdminToken = "admin-research-test"
	base.Config.Memory.ResearchToken = "independent-research-fixture-authorization"
	base.Accounts = svc.NewAccounts()
	bot := time.Now().UnixMicro()
	const groupID int64 = 994001
	const firstSubject int64 = 994100
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO bot_accounts(bot_id) VALUES($1)`, bot)
	t.Cleanup(func() {
		exec(`DELETE FROM memory_research_participants WHERE study_id IN (SELECT id FROM memory_research_studies WHERE bot_id=$1)`, bot)
		for _, table := range []string{"memory_research_studies", "memories", "messages", "conversations", "scope_policies", "scope_memory_authorization_events", "bot_accounts"} {
			exec("DELETE FROM "+table+" WHERE bot_id=$1", bot)
		}
	})
	ob := obapp.NewClientService(nil, time.Second, base.Logger)
	if err := ob.BindIdentity(obdomain.BotID(bot)); err != nil {
		t.Fatal(err)
	}
	if err := base.Accounts.Add(svc.NewAccountConnection("research-fixture", bot, ob)); err != nil {
		t.Fatal(err)
	}
	memoryRepo, err := memoryinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	if base.Memory, err = memoryapp.NewService(memoryRepo); err != nil {
		t.Fatal(err)
	}
	cs, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	conversation, err := conversationapp.NewService(cs, base.Logger)
	if err != nil {
		t.Fatal(err)
	}
	scopeRepo, err := scopeinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := scopeapp.NewService(scopeRepo)
	if err != nil {
		t.Fatal(err)
	}
	ingress, err := conversationinfra.NewIngress(conversation, scope, nil, base.Logger)
	if err != nil {
		t.Fatal(err)
	}
	ingress.SetResearchIngress(base.Memory, true)
	receive := func(kind obdomain.MessageType, sender int64, platformID int64, text string) {
		t.Helper()
		ev := obdomain.Event{Post: obdomain.PostMessage, Type: kind, UserID: obdomain.UserID(sender), GroupID: obdomain.GroupID(groupID),
			MessageID: obdomain.MessageID(platformID), Sender: obdomain.Sender{ID: obdomain.UserID(sender)},
			Segments: []obdomain.Segment{obdomain.Text(text)}}
		if err := ingress.Handle(ctx, obdomain.BotID(bot), ev); err != nil {
			t.Fatal(err)
		}
	}
	handler := New(base, base.Logger)
	account := fmt.Sprintf("?bot_id=%d", bot)
	request := func(method, route string, body any, research bool, expected int) json.RawMessage {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		state := httptest.NewRecorder()
		req := httptest.NewRequest(method, route+account, bytes.NewReader(encoded))
		req.Header.Set("Authorization", "Bearer "+base.Config.Server.AdminToken)
		if research {
			req.Header.Set("X-Research-Token", base.Config.Memory.ResearchToken)
		}
		handler.ServeHTTP(state, req)
		if state.Code != expected {
			t.Fatalf("%s %s status=%d want=%d body=%s", method, route, state.Code, expected, state.Body)
		}
		var envelope struct{ Data json.RawMessage }
		if err := json.Unmarshal(state.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Data
	}

	const researchBase = "/api/v1/memory-research/studies"
	hash := strings.Repeat("ab", 32)
	studyBody := map[string]any{"protocol_sha256": hash, "starts_at": time.Now().Add(time.Hour), "ends_at": time.Now().Add(4 * 24 * time.Hour)}
	request(http.MethodPost, researchBase, studyBody, false, http.StatusForbidden)
	var created struct{ ID string }
	if err := json.Unmarshal(request(http.MethodPost, researchBase, studyBody, true, http.StatusOK), &created); err != nil || created.ID == "" {
		t.Fatalf("study creation id=%s err=%v", created.ID, err)
	}
	path := researchBase + "/" + created.ID
	var withdrawal string
	for i := range int64(11) {
		var invitation contracts.ResearchInvitation
		invite := request(http.MethodPost, path+"/participants", map[string]int64{"subject_id": firstSubject + i}, true, http.StatusOK)
		if err := json.Unmarshal(invite, &invitation); err != nil {
			t.Fatal(err)
		}
		switch i {
		case 0:
			withdrawal = invitation.WithdrawalCommand
			receive(obdomain.TypeGroup, firstSubject, 70, invitation.ConfirmationCommand)
			receive(obdomain.TypePrivate, firstSubject-1, 71, invitation.ConfirmationCommand)
			receive(obdomain.TypePrivate, firstSubject, 72, strings.ReplaceAll(invitation.ConfirmationCommand, hash, strings.Repeat("ef", 32)))
			receive(obdomain.TypePrivate, firstSubject, 73, invitation.ConfirmationCommand)
		case 10:
			receive(obdomain.TypePrivate, firstSubject+11, 100+i, invitation.ConfirmationCommand)
		default:
			receive(obdomain.TypePrivate, firstSubject+i, 100+i, invitation.ConfirmationCommand)
		}
	}
	var confirmed, messages int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM memory_research_participants WHERE study_id=$1 AND confirmed_at IS NOT NULL`, created.ID).Scan(&confirmed); err != nil || confirmed != 10 {
		t.Fatalf("confirmed=%d err=%v", confirmed, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE bot_id=$1`, bot).Scan(&messages); err != nil || messages != 0 {
		t.Fatalf("research control reached ordinary messages: count=%d err=%v", messages, err)
	}

	p := scopedomain.Default(scopedomain.ScopeGroup, groupID)
	p.Enabled, p.StoreMessages, p.AllowMemoryRead, p.AllowMemoryWrite = true, true, true, true
	p.ReplyMode = scopedomain.ModeIntentBased
	if err := scopeRepo.Upsert(ctx, bot, p); err != nil {
		t.Fatal(err)
	}
	auth, ok, err := scopeRepo.ResolveMemoryAuthorization(ctx, bot, scopedomain.ScopeGroup, groupID)
	if err != nil || !ok {
		t.Fatalf("test source authorization ok=%v err=%v", ok, err)
	}
	conv := uuid.New()
	exec(`INSERT INTO conversations(id,bot_id,kind,target_id) VALUES($1,$2,'group',$3)`, conv, bot, groupID)
	addMemory := func(subject, platform int64) {
		t.Helper()
		evidenceKind := "self_report"
		if subject == firstSubject && platform < 300 {
			evidenceKind = "fact"
		}
		exec(`WITH source AS (
 INSERT INTO messages(bot_id,conversation_id,direction,platform_message_id,sender_id,text_content,segments,memory_authorization_event_id)
 VALUES($1,$2,'incoming',$3,$4,'test original text',jsonb_build_array(jsonb_build_object('type','text')),$5)
 RETURNING id
 ), record AS (
 INSERT INTO memories(memory_id,bot_id,visibility,owner_key,source_conversation_id,source_message_id,source_sender_id,
   content,origin,subject_type,subject_id,evidence_kind,status)
 SELECT gen_random_uuid(),$1,'conversation',$2::uuid::text,$2,id,$4,'test original text','extraction','user',$4::bigint::text,$6,'active'
 FROM source RETURNING memory_id,source_message_id
 )
 INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id)
 SELECT gen_random_uuid(),memory_id,source_message_id,$5 FROM record`, bot, conv, platform, subject, auth, evidenceKind)
	}
	for i := range int64(11) {
		addMemory(firstSubject+i, 200+i)
	}
	export := func() contracts.ResearchExport {
		t.Helper()
		raw := request(http.MethodGet, path+"/export", nil, true, http.StatusOK)
		if strings.Contains(string(raw), "test original text") || strings.Contains(string(raw), fmt.Sprint(firstSubject)) {
			t.Fatalf("export leaked source or participant: %s", raw)
		}
		var result contracts.ResearchExport
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := export(); len(result.Bins) != 0 {
		t.Fatalf("incomplete study exported: %+v", result)
	}
	exec(`UPDATE memory_research_studies SET starts_at=now()-interval '1 hour' WHERE id=$1`, created.ID)
	exec(`UPDATE memory_research_participants SET confirmed_at=now()-interval '2 hours'
 WHERE study_id=$1 AND confirmed_at IS NOT NULL`, created.ID)
	request(http.MethodPost, path+"/checkpoints/baseline", nil, true, http.StatusOK)
	request(http.MethodPost, path+"/checkpoints/baseline", nil, true, http.StatusConflict)
	for i := range int64(10) {
		addMemory(firstSubject+i, 300+i)
	}
	exec(`UPDATE memory_research_studies SET ends_at=now()-interval '1 second' WHERE id=$1`, created.ID)
	request(http.MethodPost, path+"/checkpoints/follow_up", nil, true, http.StatusOK)
	result := export()
	var hasIncrease bool
	for _, bin := range result.Bins {
		if bin.Metric == "facts" {
			t.Fatalf("export returned an undersized subgroup: %+v", bin)
		}
		if bin.Metric == "active_change" && bin.Bin == "increase" && bin.Count == 10 {
			hasIncrease = true
		}
	}
	if result.Version != 1 || result.ProtocolHash != hash || !hasIncrease {
		t.Fatalf("unexpected cohort aggregates: %+v", result)
	}
	ingress.SetResearchIngress(base.Memory, false)
	receive(obdomain.TypePrivate, firstSubject, 400, withdrawal)
	if result = export(); len(result.Bins) != 0 || result.ProtocolHash != "" {
		t.Fatalf("withdrawn study still exports: %+v", result)
	}
}
