//go:build integration

package infrastructure

import (
	"context"
	"github.com/google/uuid"
	"testing"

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
		for _, table := range []string{"memory_observations", "memory_portrait_revisions", "memory_impression_jobs", "memory_relationships"} {
			run("DELETE FROM "+table+" WHERE bot_id=$1", f.bot)
		}
	})
	first := f.message(t, "旧消息")
	run("UPDATE messages SET created_at='2020-01-01' WHERE id=$1", first)
	id := f.message(t, "给我日志，帮你看看")
	run(`UPDATE messages SET segments=segments || '[{"type":"at","data":{"qq":"777"}}]'::jsonb WHERE id=$1`, id)
	_, _, err := r.ClaimObservations(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	run("UPDATE memory_impression_jobs SET due=now() WHERE message_id=$1", id)
	w := application.SocialWorker{Queue: r, Enabled: func() bool { return true }, Observe: func(_ context.Context, rows []domain.SocialSource, check func() error) ([]domain.Observation, error) {
		if len(rows) != 1 || rows[0].ID != id {
			t.Fatal("unexpected source")
		}
		return []domain.Observation{{Source: 1, Trait: "主动帮忙"}}, check()
	}}
	if ok, err := w.Step(f.ctx); !ok || err != nil {
		t.Fatalf("observe: %v %v", ok, err)
	}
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
		if _, _, err = r.ClaimObservations(f.ctx); err != nil {
			t.Fatal(err)
		}
		run("UPDATE memory_impression_jobs SET due=now() WHERE message_id=$1", id)
		if ok, err := w.Step(f.ctx); !ok || err != nil {
			t.Fatal(ok, err)
		}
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
}
