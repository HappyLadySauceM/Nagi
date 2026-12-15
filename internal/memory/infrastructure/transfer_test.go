//go:build integration

package infrastructure

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

func TestKnowledgeTransfer(t *testing.T) {
	f := newMaintenanceFixture(t, 997894)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	f.policy.AllowHistoryRead = true
	must(f.scopeRepo.Upsert(f.ctx, f.bot, f.policy))
	f.event, _, _ = f.scopeRepo.ResolveMemoryAuthorization(f.ctx, f.bot, f.policy.ScopeType, f.group)
	repo, _ := NewRepo(f.pool)
	svc, _ := application.NewService(repo)
	run := func(sql string, args ...any) {
		t.Helper()
		_, err := f.pool.Exec(context.Background(), sql, args...)
		must(err)
	}
	clear := func() {
		for _, q := range []string{
			"DELETE FROM memory_portraits WHERE bot_id=$1",
			"DELETE FROM memory_relationships WHERE bot_id=$1",
			"DELETE FROM memory_observation_sources WHERE observation_id IN(SELECT id FROM memory_observations WHERE bot_id=$1)",
			"DELETE FROM memory_observations WHERE bot_id=$1",
			"DELETE FROM memory_extraction_jobs WHERE bot_id=$1",
			"DELETE FROM memories WHERE bot_id=$1",
			"DELETE FROM messages WHERE bot_id=$1",
			"DELETE FROM conversations WHERE bot_id=$1",
		} {
			run(q, f.bot)
		}
	}
	t.Cleanup(clear)
	mid := f.message(t, "喜欢打球")
	f.message(t, "不相关聊天")
	f.profile(t, mid, "爱好", "喜欢打球", domain.StatusActive)
	run(`WITH o AS (INSERT INTO memory_observations SELECT gen_random_uuid(),bot_id,conversation_id,memory_authorization_event_id,sender_id,'阶段状态','游戏：示例：阶段','打球',created_at,'active',1 FROM messages WHERE id=$1 RETURNING id)
 INSERT INTO memory_observation_sources SELECT gen_random_uuid(),id,$1 FROM o`, mid)
	run(`INSERT INTO memory_relationships SELECT gen_random_uuid(),bot_id,conversation_id,memory_authorization_event_id,sender_id,333,id,0,'at',created_at FROM messages WHERE id=$1`, mid)
	q := domain.ProfileConsoleQuery{BotID: f.bot, Kind: "personal", ID: f.user}
	facts, err := repo.PortraitFacts(f.ctx, q)
	must(err)
	must(repo.SavePortrait(f.ctx, q, facts, domain.Portrait{Summary: "喜欢打球", Count: 1}))
	file, err := svc.ExportKnowledge(f.ctx, f.bot)
	must(err)
	clear()
	if _, err = svc.ImportKnowledge(f.ctx, f.bot+1, file, true); err == nil {
		t.Fatal("accepted another bot")
	}
	bad := file
	bad.SHA256 = "bad"
	if _, err = svc.ImportKnowledge(f.ctx, f.bot, bad, true); err == nil {
		t.Fatal("accepted broken checksum")
	}
	var malformed domain.Transfer
	must(json.Unmarshal(file.Payload, &malformed))
	malformed.Relations[0].Peer = -1
	if _, err = repo.ImportKnowledge(f.ctx, malformed, true); err == nil {
		t.Fatal("accepted invalid relationship after writing facts")
	}
	for step, apply := range []bool{false, true, true} {
		result, err := svc.ImportKnowledge(f.ctx, f.bot, file, apply)
		must(err)
		var count int
		must(f.pool.QueryRow(f.ctx, "SELECT count(*) FROM messages WHERE bot_id=$1", f.bot).Scan(&count))
		if !apply && count != 0 || apply && count != 1 {
			t.Fatalf("messages=%d apply=%v", count, apply)
		}
		if step == 2 {
			if result != (domain.TransferReport{Skipped: 4}) {
				t.Fatal(result)
			}
			continue
		}
		if result.Skipped != 0 || (result.Facts != 1 || result.Messages != 1 || result.Observations != 1 || result.Portraits != 1 || result.Relations != 1) {
			t.Fatal(result)
		}
	}
	got, err := repo.ExportKnowledge(f.ctx, f.bot)
	must(err)
	if len(got.Messages) != 1 || got.Messages[0].ID == mid || len(got.Facts) != 1 || len(got.Portraits) != 1 || len(got.Relations) != 1 || len(got.Observations) != 1 {
		t.Fatalf("round trip: %+v", got)
	}
	f.policy.AllowHistoryRead = false
	must(f.scopeRepo.Upsert(f.ctx, f.bot, f.policy))
	got, err = repo.ExportKnowledge(f.ctx, f.bot)
	must(err)
	if len(got.Messages)+len(got.Portraits)+len(got.Facts) > 0 {
		t.Fatal("revoked evidence exported")
	}
	clear()
	report, err := svc.ImportKnowledge(f.ctx, f.bot, file, true)
	must(err)
	if report.Unavailable != 3 || report.Messages != 0 {
		t.Fatal(report)
	}
}
