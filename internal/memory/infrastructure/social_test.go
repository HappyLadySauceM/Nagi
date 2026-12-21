//go:build integration

package infrastructure

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

func TestSocialObservation(t *testing.T) {
	f := newMaintenanceFixture(t, 997610)
	f.policy.AllowHistoryRead = true
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	f.event, _, _ = f.scopeRepo.ResolveMemoryAuthorization(f.ctx, f.bot, f.policy.ScopeType, f.group)
	r, _ := NewRepo(f.pool)
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(context.Background(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		run("DELETE FROM group_source_recalls WHERE bot_id=$1", f.bot)
		run("DELETE FROM memory_observation_sources WHERE observation_id IN (SELECT id FROM memory_observations WHERE bot_id=$1)", f.bot)
		for _, table := range []string{"memory_observations", "memory_portrait_revisions", "memory_relationships"} {
			run("DELETE FROM "+table+" WHERE bot_id=$1", f.bot)
		}
	})
	first := f.message(t, "旧消息")
	run("UPDATE messages SET created_at='2020-01-01' WHERE id=$1", first)
	id := f.message(t, "给我日志，帮你看看")
	run(`UPDATE messages SET segments=segments || '[{"type":"at","data":{"qq":"777"}}]'::jsonb WHERE id=$1`, id)
	step := func(id int64) {
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		b := domain.ExtractionBatch{Scope: domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(), AuthorizationEventID: f.event}, Messages: []domain.ExtractionSourceMessage{{ID: id, SenderID: f.user, CreatedAt: time.Now()}}, Analysis: &domain.TopicAnalysis{Signals: []domain.Signal{{Source: id, Action: "observe", Trait: "主动帮忙"}}}}
		if err = loadTopic(f.ctx, tx, b); err != nil {
			t.Fatal(err)
		}
		if err = publishTopic(f.ctx, tx, b); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	step(id)
	var err error
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM memory_observations WHERE bot_id=$1", f.bot).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	q := domain.ProfileConsoleQuery{BotID: f.bot, Kind: "personal", ID: f.user}
	if snap, err := r.ImpressionSnapshot(f.ctx, contracts.ProfileRequest{BotID: f.bot, Kind: "group", UserID: f.user, TargetID: f.group, ConversationID: f.conversation.String()}); err != nil || snap.Text != "" {
		t.Fatal(snap, err)
	}
	v, err := r.SocialProfile(f.ctx, q, "")
	if err != nil || len(v.Observations) != 1 || len(v.Revisions) != 1 || len(v.Relationships) != 1 || v.Relationships[0].Peer != "777" || v.Relationships[0].Help != 1 {
		t.Fatal(v, err)
	}
	obsID := uuid.MustParse(v.Observations[0].ID)
	edit := domain.ObservationEdit{Revision: 1, Action: "correct", Trait: "分享经验"}
	if err = r.ChangeObservation(f.ctx, q, obsID, edit); err != nil {
		t.Fatal(err)
	}
	if err = r.ChangeObservation(f.ctx, q, obsID, edit); err != application.ErrMemoryStatusConflict {
		t.Fatal("expected conflict", err)
	}
	v, err = r.SocialProfile(f.ctx, q, "")
	if err != nil || v.Observations[0].Trait != edit.Trait || v.Relationships[0].Help != 0 {
		t.Fatal(v, err)
	}
	run("INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id) SELECT bot_id,$2,platform_message_id,sender_id,sender_id FROM messages WHERE id=$1", id, f.group)
	v, err = r.SocialProfile(f.ctx, q, "")
	if err != nil || len(v.Observations)+len(v.Revisions)+len(v.Relationships) != 0 {
		t.Fatal(v, err)
	}

	for i, text := range []string{"我帮你看配置", "贴出来，我帮你分析", "我来帮忙吧"} {
		id = f.message(t, text)
		step(id)
		run("UPDATE memory_observations SET observed_at=now()-make_interval(days=>$1) WHERE id IN(SELECT observation_id FROM memory_observation_sources WHERE message_id=$2)", i, id)
	}
	req := contracts.ProfileRequest{BotID: f.bot, Kind: "group", TargetID: f.group, UserID: f.user, ConversationID: f.conversation.String()}
	snap, err := r.ImpressionSnapshot(f.ctx, req)
	if err != nil || snap.Text == "" || snap.Intent == "" {
		t.Fatal(snap, err)
	}
	ctx := contracts.WithRunReads(f.ctx)
	contracts.TrackImpression(ctx, r, req, snap)
	if err = contracts.ValidateRunReads(ctx); err != nil {
		t.Fatal(err)
	}
	scope := contracts.DeliveryScope{BotID: f.bot, Kind: "group", TargetID: f.group, ConversationID: req.ConversationID, InboundMessageID: id, AllowHistoryRead: true}
	check := func(want bool) {
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		ok, err := r.ValidateDeliveryReads(ctx, tx, scope, contracts.ReadDependencies(ctx))
		if err != nil || ok != want {
			t.Fatal(ok, err)
		}
	}
	check(true)
	step(f.message(t, "这个我也可以帮忙看看"))
	newer, err := r.ImpressionSnapshot(ctx, req)
	if err != nil || newer.Version == snap.Version {
		t.Fatal("missing new observation", err)
	}
	if err = contracts.ValidateRunReads(ctx); err != nil {
		t.Fatal("new observation invalidated reply", err)
	}
	check(true)
	req.TargetID++
	if other, err := r.ImpressionSnapshot(ctx, req); err != nil || other.Text != "" {
		t.Fatal(other, err)
	}
	v, err = r.SocialProfile(ctx, q, "")
	if err != nil || v.Summary == "" {
		t.Fatal(v, err)
	}
	for i, action := range []string{"ignore", "delete"} {
		if err := r.ChangeObservation(ctx, q, uuid.MustParse(v.Observations[i].ID), domain.ObservationEdit{Action: action, Revision: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if err = contracts.ValidateRunReads(ctx); err != contracts.ErrReadChanged {
		t.Fatal("stale impression", err)
	}
	check(false)

	req.TargetID = f.group
	for _, detail := range []string{"小发电机", "大涡轮"} {
		mid := f.message(t, "GTNH 基地用"+detail)
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		batch := domain.ExtractionBatch{Scope: domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(), AuthorizationEventID: f.event}, Messages: []domain.ExtractionSourceMessage{{ID: mid, SenderID: f.user, Text: "GTNH 基地用" + detail, CreatedAt: time.Now()}}, Analysis: &domain.TopicAnalysis{Signals: []domain.Signal{{Source: mid, Action: "stage", Scene: "游戏", Topic: "GTNH", Trait: "供电", Detail: detail}}}}
		if err = publishTopic(f.ctx, tx, batch); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	stageCheck := func(trigger int64, want bool) {
		t.Helper()
		req.TriggerID = trigger
		got, err := r.RecallPerson(f.ctx, contracts.PersonQuery{ProfileRequest: req})
		if err != nil || strings.Contains(fmt.Sprint(got.Values), "大涡轮") != want || strings.Contains(fmt.Sprint(got.Values), "小发电机") {
			t.Fatal(got, err)
		}
	}
	trigger := f.message(t, "gtnh 供电怎么升级")
	stageCheck(trigger, true)
	stageCheck(f.message(t, "家里要买什么"), false)
	run("UPDATE memory_observations SET observed_at=now()-interval '15 days' WHERE bot_id=$1 AND dimension='阶段状态'", f.bot)
	stageCheck(trigger, false)
}

func TestSocialSceneCorrection(t *testing.T) {
	f := newMaintenanceFixture(t, 997611)
	f.policy.AllowHistoryRead = true
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	f.event, _, _ = f.scopeRepo.ResolveMemoryAuthorization(f.ctx, f.bot, f.policy.ScopeType, f.group)
	for _, tc := range []struct {
		action string
		pinned bool
		want   string
	}{
		{"retract", false, "scene_retracted"}, {"dispute", false, "scene_disputed"}, {"retract", true, ""},
	} {
		mid := f.message(t, "我家一直用小发电机")
		fact := f.profile(t, mid, "家庭设备", "一直用小发电机", domain.StatusActive)
		if _, err := f.pool.Exec(f.ctx, `UPDATE memories SET structured_content=structured_content||'{"corrected":true,"protected":true}'::jsonb WHERE memory_id=$1`, fact); err != nil {
			t.Fatal(err)
		}
		if tc.pinned {
			if _, err := f.pool.Exec(f.ctx, "UPDATE memories SET pinned=true WHERE memory_id=$1", fact); err != nil {
				t.Fatal(err)
			}
		}
		const clarification = "说的是游戏里的基地"
		id := f.message(t, clarification)
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		batch := domain.ExtractionBatch{Scope: domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(), AuthorizationEventID: f.event}, Messages: []domain.ExtractionSourceMessage{{ID: id, SenderID: f.user, Text: clarification, CreatedAt: time.Now()}}, Analysis: &domain.TopicAnalysis{Signals: []domain.Signal{{Source: id, Action: tc.action, Fact: fact, Detail: clarification}}}}
		if err = loadTopic(f.ctx, tx, batch); err != nil {
			t.Fatal(err)
		}
		if err = publishTopic(f.ctx, tx, batch); err != nil {
			t.Fatal(err)
		}
		var reason, status string
		if err = tx.QueryRow(f.ctx, "SELECT coalesce(archive_reason,''),status FROM memories WHERE memory_id=$1", fact).Scan(&reason, &status); err != nil || reason != tc.want || (status == "active") != tc.pinned {
			t.Fatal(reason, status, err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSocialBatchWindowAndPagination(t *testing.T) {
	f := newMaintenanceFixture(t, 997615)
	r, _ := NewRepo(f.pool)
	scope := domain.ExtractionScope{BotID: f.bot, ScopeType: "group", ScopeID: f.group, ConversationID: f.conversation.String(), AuthorizationEventID: f.event}
	t.Cleanup(func() {
		for _, table := range []string{"memory_extraction_jobs", "memory_extraction_cursors"} {
			if _, err := f.pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE bot_id=$1", f.bot); err != nil {
				t.Error(err)
			}
		}
	})
	create := func(text string, age time.Duration) {
		t.Helper()
		id := f.message(t, text)
		if _, err := f.pool.Exec(f.ctx, "UPDATE messages SET created_at=now()-make_interval(secs=>$1) WHERE id=$2", age.Seconds(), id); err != nil {
			t.Fatal(err)
		}
		n, err := r.CreateExtractionJobs(f.ctx, scope, []domain.ExtractionSourceMessage{{ID: id, BotID: f.bot, AuthorizationEventID: f.event}}, 30*time.Minute)
		if err != nil || n != 1 {
			t.Fatal(n, err)
		}
	}
	check := func(want float64) {
		t.Helper()
		var sec float64
		if err := f.pool.QueryRow(f.ctx, "SELECT extract(epoch FROM max(next_run_at)-now()) FROM memory_extraction_jobs WHERE bot_id=$1", f.bot).Scan(&sec); err != nil || sec > want+2 || sec < want-5 {
			t.Fatal(sec, want, err)
		}
	}
	create("还在讨论", 29*time.Minute)
	check(-24 * 60)
	create("刚刚又补充了", 0)
	check(60)
	create(strings.Repeat("好", 16000), 0)
	check(0)
	if _, err := f.pool.Exec(f.ctx, `UPDATE memory_extraction_jobs SET status='done',learning_report='{"batch":"one","size":3}' WHERE bot_id=$1`, f.bot); err != nil {
		t.Fatal(err)
	}
	items, n, err := r.ListExtractionJobs(f.ctx, domain.ExtractionJobFilter{BotID: f.bot, Page: 1, Limit: 1})
	if err != nil || n != 1 || len(items) != 1 || strings.Count(items[0].BatchSources, "、") != 2 {
		t.Fatal(n, items, err)
	}
}

func TestSocialConsoleViews(t *testing.T) {
	f := newMaintenanceFixture(t, 997620)
	r, _ := NewRepo(f.pool)
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(context.Background(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { run("DELETE FROM memory_relationships WHERE bot_id=$1", f.bot) })
	f.policy.AllowHistoryRead = true
	other := f
	other.conversation = uuid.New()
	other.group += 10
	other.policy.ScopeID = other.group
	run("INSERT INTO conversations(id,bot_id,kind,target_id,last_message_at) VALUES($1,$2,'group',$3,now())", other.conversation, f.bot, other.group)
	for _, v := range []*maintenanceFixture{&f, &other} {
		if err := v.scopeRepo.Upsert(v.ctx, v.bot, v.policy); err != nil {
			t.Fatal(err)
		}
		v.event, _, _ = v.scopeRepo.ResolveMemoryAuthorization(v.ctx, v.bot, v.policy.ScopeType, v.group)
	}
	q := domain.ProfileConsoleQuery{BotID: f.bot, Kind: "personal", ID: f.user, Limit: 1, Page: 1}
	active := f.profile(t, f.message(t, "喜欢阅读"), "兴趣", "喜欢阅读", domain.StatusActive)
	old := f.profile(t, f.message(t, "以前的偏好"), "偏好", "以前的偏好", domain.StatusActive)
	run("UPDATE memories SET status='archived',archived_at=now() WHERE memory_id=$1", old)
	for view, want := range map[string]string{"current": active, "archived": old, "portrait": ""} {
		q.View = view
		d, err := r.ProfileDetail(f.ctx, q)
		if err != nil || d.Archived != 1 || d.Active != 1 || int64(len(d.Items)) != d.Total || want == "" && d.Total != 0 || want != "" && (d.Total != 1 || d.Items[0].ID != want) {
			t.Fatal(view, d, err)
		}
	}
	for _, v := range []maintenanceFixture{f, other} {
		peer := int64(777)
		if v.group == other.group {
			v.user, peer = peer, v.user
		}
		mid := v.message(t, "你好")
		run("UPDATE messages SET created_at=date_trunc('day',now()) WHERE id=$1", mid)
		run("INSERT INTO memory_relationships SELECT gen_random_uuid(),bot_id,conversation_id,memory_authorization_event_id,sender_id,$1,id,0,'at',created_at FROM messages WHERE id=$2", peer, mid)
	}
	for _, query := range []domain.ProfileConsoleQuery{q, {Kind: "group", ID: f.group, BotID: f.bot}} {
		rows, err := r.relationships(f.ctx, query, "")
		if err != nil || len(rows) != 1 || rows[0].Level != "有来有往" || rows[0].Groups != 2 || rows[0].Days != 1 || query.Kind == "group" && rows[0].Conversation != f.conversation.String() {
			t.Fatal(rows, err)
		}
	}
	rows, err := r.relationships(f.ctx, q, f.conversation.String())
	if err != nil || len(rows) != 1 || rows[0].Level != "偶有互动" {
		t.Fatal(rows, err)
	}
}

func TestSocialPersonAcrossChats(t *testing.T) {
	f := newMaintenanceFixture(t, 997641)
	f.policy.AllowHistoryRead = true
	private := f
	private.policy.ScopeType = "private"
	private.policy.ScopeID = f.user
	private.conversation = uuid.New()
	if _, err := f.pool.Exec(f.ctx, "INSERT INTO conversations(id,bot_id,kind,target_id,last_message_at) VALUES($1,$2,'private',$3,now())", private.conversation, f.bot, f.user); err != nil {
		t.Fatal(err)
	}
	for _, x := range []*maintenanceFixture{&f, &private} {
		if err := x.scopeRepo.Upsert(x.ctx, x.bot, x.policy); err != nil {
			t.Fatal(err)
		}
		var err error
		x.event, _, err = x.scopeRepo.ResolveMemoryAuthorization(x.ctx, x.bot, x.policy.ScopeType, x.policy.ScopeID)
		if err != nil {
			t.Fatal(err)
		}
	}
	r, _ := NewRepo(f.pool)
	for _, pair := range [][2]maintenanceFixture{{private, f}, {f, private}} {
		from, to := pair[0], pair[1]
		id := from.profile(t, from.message(t, "我喜欢玩GTNH"), "游戏偏好", "GTNH", domain.StatusActive)
		from.profile(t, from.message(t, "保密，我喜欢玩MC"), "游戏偏好", "MC", domain.StatusActive)
		if to.policy.ScopeType == "group" {
			to.user++
		}
		q := contracts.PersonQuery{ProfileRequest: contracts.ProfileRequest{TriggerID: to.message(t, "喜欢什么游戏"), UserID: f.user, BotID: f.bot, TargetID: to.policy.ScopeID, Kind: string(to.policy.ScopeType), ConversationID: to.conversation.String()}, Category: "game"}
		got, err := r.RecallPerson(f.ctx, q)
		if err != nil || len(got.Values) != 1 || got.Values[0].Value != "GTNH" {
			t.Fatal(got, err)
		}
		ctx := contracts.WithRunReads(f.ctx)
		contracts.TrackPerson(ctx, r, q, got)
		if err := contracts.ValidateRunReads(ctx); err != nil {
			t.Fatal(err)
		}
		var at time.Time
		if err := f.pool.QueryRow(ctx, "SELECT greatest(created_at,updated_at) FROM memories WHERE memory_id=$1", id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		if err := r.DisableSharedPreference(ctx, domain.ProfileConsoleChange{EntryID: id, BotID: f.bot, SourceKind: string(from.policy.ScopeType), SourceID: from.policy.ScopeID, ProfileID: f.user, ExpectedUpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
		if contracts.ValidateRunReads(ctx) != contracts.ErrReadChanged {
			t.Fatal("revoked evidence remained usable")
		}
	}
}

func TestLegacyRecovery(t *testing.T) {
	f := newMaintenanceFixture(t, 997651)
	f.policy.AllowHistoryRead = true
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	f.event, _, _ = f.scopeRepo.ResolveMemoryAuthorization(f.ctx, f.bot, f.policy.ScopeType, f.group)
	r, _ := NewRepo(f.pool)
	mid := f.message(t, "我喜欢GTNH")
	scope := domain.ExtractionScope{BotID: f.bot, ScopeType: "group", ScopeID: f.group, ConversationID: f.conversation.String(), AuthorizationEventID: f.event}
	t.Cleanup(func() {
		for _, table := range []string{"memory_extraction_jobs", "memory_extraction_cursors"} {
			if _, err := f.pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE bot_id=$1", f.bot); err != nil {
				t.Error(err)
			}
		}
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM system_settings WHERE id=1 AND version=7788"); err != nil {
			t.Error(err)
		}
	})
	if _, err := f.pool.Exec(f.ctx, "INSERT INTO system_settings(id,payload,version) VALUES (1,'{}',7788)"); err != nil {
		t.Fatal(err)
	}
	if n, err := r.CreateExtractionJobs(f.ctx, scope, []domain.ExtractionSourceMessage{{ID: mid, BotID: f.bot, AuthorizationEventID: f.event}}, time.Minute); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := f.pool.Exec(f.ctx, "UPDATE memory_extraction_jobs SET status='failed',attempts=3,last_error_code='extractor_model_call_failed' WHERE message_id=$1", mid); err != nil {
		t.Fatal(err)
	}
	opts := domain.ExtractionClaimOptions{MaxAttempts: 3, SettingsRevision: 7788, TokenBudget: 4096, Lease: time.Minute}
	b, ok, err := r.ClaimReadyExtractionBatch(f.ctx, opts)
	if err != nil || !ok || len(b.Jobs) != 1 || b.Jobs[0].ManualRetries != 0 || b.Jobs[0].Attempts != 3 {
		t.Fatal(ok, err)
	}
	if err := r.FailExtractionBatch(f.ctx, b, "extract_timeout", nil, 3); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := r.ClaimReadyExtractionBatch(f.ctx, opts); err != nil || ok {
		t.Fatal(ok, err)
	}
	if _, err := f.pool.Exec(f.ctx, "UPDATE memory_extraction_jobs SET status='done',learning_report='{\"version\":5}' WHERE message_id=$1", mid); err != nil {
		t.Fatal(err)
	}
	b, ok, err = r.ClaimReadyExtractionBatch(f.ctx, opts)
	if err != nil || !ok || len(b.Jobs) != 1 || !b.Jobs[0].SocialOnly {
		t.Fatal(ok, b.Jobs, err)
	}
	b.Analysis = &domain.TopicAnalysis{}
	if _, err = r.FinalizeExtractionBatch(f.ctx, b, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, err = r.ClaimReadyExtractionBatch(f.ctx, opts); err != nil || ok {
		t.Fatal(ok, err)
	}

}

func TestSocialBackfillBudgetAndTimeout(t *testing.T) {
	f := newMaintenanceFixture(t, 997657)
	f.policy.AllowHistoryRead = true
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	f.event, _, _ = f.scopeRepo.ResolveMemoryAuthorization(f.ctx, f.bot, f.policy.ScopeType, f.group)
	r, _ := NewRepo(f.pool)
	scope := domain.ExtractionScope{BotID: f.bot, ScopeType: "group", ScopeID: f.group, ConversationID: f.conversation.String(), AuthorizationEventID: f.event}
	t.Cleanup(func() {
		for _, table := range []string{"memory_extraction_jobs", "memory_extraction_cursors"} {
			if _, err := f.pool.Exec(context.Background(), "DELETE FROM "+table+" WHERE bot_id=$1", f.bot); err != nil {
				t.Error(err)
			}
		}
		if _, err := f.pool.Exec(context.Background(), "DELETE FROM system_settings WHERE id=1 AND version=7789"); err != nil {
			t.Error(err)
		}
	})
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO system_settings(id,payload,version) VALUES(1,'{"Models":{"Profiles":[{"ID":"long","Usage":"generation","TimeoutSeconds":180,"Version":1,"VerifiedVersion":1,"VerifiedAt":"2026-01-01T00:00:00Z"}],"Defaults":{"generation":"long"}}}',7789)`); err != nil {
		t.Fatal(err)
	}
	var sources []domain.ExtractionSourceMessage
	for range 12 {
		id := f.message(t, "我在讨论游戏中的供电方案和最近的进展。")
		sources = append(sources, domain.ExtractionSourceMessage{ID: id, BotID: f.bot, AuthorizationEventID: f.event})
	}
	if n, err := r.CreateExtractionJobs(f.ctx, scope, sources, 0); err != nil || n != 12 {
		t.Fatal(n, err)
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE memory_extraction_jobs SET status='done',attempts=7,learning_report='{"version":5}' WHERE bot_id=$1`, f.bot); err != nil {
		t.Fatal(err)
	}
	opts := domain.ExtractionClaimOptions{MaxAttempts: 3, SettingsRevision: 7789, TokenBudget: 4096, Lease: time.Minute}
	b, ok, err := r.ClaimReadyExtractionBatch(f.ctx, opts)
	if err != nil || !ok || len(b.Jobs) <= 2 || !b.Jobs[0].SocialOnly || b.SourceTokens <= 0 {
		t.Fatal(ok, err, len(b.Jobs))
	}
	if time.Until(b.LeaseExpiresAt) < 180*time.Second {
		t.Fatal("claim ends before model timeout")
	}
	if err = r.FailExtractionBatch(f.ctx, b, "extract_timeout", []time.Duration{0}, 3); err != nil {
		t.Fatal(err)
	}
	next, ok, err := r.ClaimReadyExtractionBatch(f.ctx, opts)
	if err != nil || !ok || len(next.Jobs) == 0 || next.SourceTokens > b.SourceTokens/2 || next.Jobs[0].Attempts != 8 || next.Jobs[0].RoundAttempts != 1 {
		t.Fatal(ok, err, len(next.Jobs), next.SourceTokens, b.SourceTokens)
	}
}
