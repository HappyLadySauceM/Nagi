//go:build integration

package infrastructure

import (
	"context"
	"fmt"
	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	"strings"
	"testing"
	"time"
)

func TestEpisodeChain(t *testing.T) {
	f := newMaintenanceFixture(t, 997677)
	f.policy.AllowHistoryRead = true
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	f.event, _, _ = f.scopeRepo.ResolveMemoryAuthorization(f.ctx, f.bot, f.policy.ScopeType, f.group)
	repo, _ := NewRepo(f.pool)
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(context.Background(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		run("DELETE FROM group_source_recalls WHERE bot_id=$1", f.bot)
		run("DELETE FROM memory_observation_sources WHERE observation_id IN (SELECT id FROM memory_observations WHERE bot_id=$1)", f.bot)
		run("DELETE FROM memory_portrait_revisions WHERE bot_id=$1", f.bot)
		run("DELETE FROM memory_observations WHERE bot_id=$1", f.bot)
	})
	var root int64
	add := func(actor int64, trait, body string) int64 {
		t.Helper()
		id := f.message(t, body)
		if root == 0 {
			root = id
		}
		run("UPDATE messages SET sender_id=$1 WHERE id=$2", actor, id)
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		b := domain.ExtractionBatch{Scope: domain.ExtractionScope{BotID: f.bot, ConversationID: f.conversation.String(), AuthorizationEventID: f.event}, Messages: []domain.ExtractionSourceMessage{{ID: id, SenderID: actor, Text: body, CreatedAt: time.Now()}}, Analysis: &domain.TopicAnalysis{Signals: []domain.Signal{{Source: id, Action: "episode", Root: root, Scene: "游戏", Topic: "GTNH供电", Trait: trait, Detail: body}}}}
		if actor == f.user && (trait == "问题" || trait == "结果") {
			attr := "基地供电"
			if trait == "问题" {
				attr += "不足"
			}
			b.Analysis.Signals = append(b.Analysis.Signals, domain.Signal{Source: id, Action: "stage", Trait: attr, Scene: "游戏", Topic: "GTNH", Detail: body})
		}
		if err = publishTopic(f.ctx, tx, b); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
		return id
	}
	add(f.user, "问题", "基地电不够")
	advice := add(f.user+1, "建议", "可以试试涡轮")
	add(f.user+1, "结果", "已经解决了")
	add(f.user, "尝试", "我换了涡轮")
	add(f.user, "结果", "现在供电正常了")
	var active int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM memory_observations WHERE bot_id=$1 AND dimension='阶段状态' AND state='active'", f.bot).Scan(&active); err != nil || active != 1 {
		t.Fatal(active, err)
	}
	q := contracts.PersonQuery{ProfileRequest: contracts.ProfileRequest{BotID: f.bot, Kind: "group", TargetID: f.group, UserID: f.user, ConversationID: f.conversation.String(), TriggerID: f.message(t, "之前是怎么解决的")}}
	got, err := repo.RecallPerson(f.ctx, q)
	if err != nil || len(got.Values) != 1 || got.Values[0].Value != "本人遇到：基地电不够；群友建议：可以试试涡轮；本人尝试：我换了涡轮；本人结果：现在供电正常了" {
		t.Fatal(got, err)
	}
	view, err := repo.SocialProfile(f.ctx, domain.ProfileConsoleQuery{BotID: f.bot, Kind: "personal", ID: f.user, View: "current"}, "")
	if err != nil || len(view.Observations) != 4 {
		t.Fatal(view, err)
	}
	ctx := contracts.WithRunReads(f.ctx)
	contracts.TrackPerson(ctx, repo, q, got)
	recall := func(id int64) {
		run("INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id) SELECT bot_id,$2,platform_message_id,sender_id,sender_id FROM messages WHERE id=$1", id, f.group)
	}
	recall(advice)
	if contracts.ValidateRunReads(ctx) != contracts.ErrReadChanged {
		t.Fatal("stale evidence")
	}
	got, err = repo.RecallPerson(f.ctx, q)
	if err != nil || len(got.Values) != 1 || strings.Contains(fmt.Sprint(got.Values), "建议") {
		t.Fatal(got, err)
	}
	var platform int64
	if err := f.pool.QueryRow(f.ctx, "SELECT platform_message_id FROM messages WHERE id=$1", root).Scan(&platform); err != nil {
		t.Fatal(err)
	}
	run("UPDATE messages SET created_at=now()-interval '40 days' WHERE bot_id=$1 AND id<$2", f.bot, q.TriggerID)
	history, err := conversation.NewRepo(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = history.PurgeBefore(f.ctx, time.Now().AddDate(0, 0, -30), 100000); err != nil {
		t.Fatal(err)
	}
	got, err = repo.RecallPerson(f.ctx, q)
	if err != nil || len(got.Values) != 1 || strings.Contains(fmt.Sprint(got.Values), "涡轮") || !strings.Contains(got.Values[0].Value, "具体结果不详") {
		t.Fatal(got, err)
	}
	run("INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id) VALUES($1,$2,$3,$4,$4)", f.bot, f.group, platform, f.user)
	got, err = repo.RecallPerson(f.ctx, q)
	if err != nil || len(got.Values) != 0 {
		t.Fatal(got, err)
	}
}
