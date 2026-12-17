//go:build integration

package infrastructure

import (
	"context"
	"strings"
	"testing"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

func TestThreadEvidenceLifecycle(t *testing.T) {
	f := newMaintenanceFixture(t, 997899)
	f.policy.AllowHistoryRead = true
	if err := f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	f.event, _, _ = f.scopeRepo.ResolveMemoryAuthorization(f.ctx, f.bot, f.policy.ScopeType, f.group)
	repo, _ := NewRepo(f.pool)
	id := f.message(t, "基地供电不足")
	trigger := f.message(t, "供电现在怎么样")
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), "DELETE FROM memory_extraction_jobs WHERE bot_id=$1", f.bot)
	})
	_, err := f.pool.Exec(f.ctx, `INSERT INTO memory_extraction_jobs(id,bot_id,conversation_id,scope_type,scope_id,message_id,authorization_event_id,status,next_run_at,learning_report) VALUES(gen_random_uuid(),$1,$2,'group',$3,$4,$5,'done',now(),jsonb_build_object('topic','基地供电','root',$4::bigint))`, f.bot, f.conversation, f.group, id, f.event)
	if err != nil {
		t.Fatal(err)
	}
	q := domain.ProfileConsoleQuery{BotID: f.bot, Kind: "group", ID: f.group, View: "topics"}
	view, err := repo.SocialProfile(f.ctx, q, "")
	if err != nil || len(view.Topics) != 1 {
		t.Fatal(view, err)
	}
	req := contracts.ProfileRequest{BotID: f.bot, ConversationID: f.conversation.String(), Kind: "group", UserID: f.user, TargetID: f.group, TriggerID: trigger}
	checkIndex := func(want bool) {
		t.Helper()
		if err := repo.refreshDocuments(f.ctx); err != nil {
			t.Fatal(err)
		}
		var found bool
		if err := f.pool.QueryRow(f.ctx, "SELECT EXISTS(SELECT FROM recall_documents WHERE bot_id=$1 AND message_id=$2 AND terms ? '供电')", f.bot, id).Scan(&found); err != nil || found != want {
			t.Fatal(found, err)
		}
	}
	checkIndex(true)
	checkSearch := func(want int) {
		t.Helper()
		selector := TopicSelector{Repo: repo}
		var metrics contracts.TopicAudit
		matches, err := selector.ranked(f.ctx, contracts.TopicQuery{ProfileRequest: req}, f.user, "供电", 2048, &metrics, true)
		if err != nil || len(matches) != want || metrics.Routes["literal"] != want {
			t.Fatal(matches, metrics, err)
		}
	}
	checkSearch(1)
	rows, err := snippets(f.ctx, f.pool.QueryRow, req, []int64{id})
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	proof := proofFor(rows)
	text, err := restoreTopics(f.ctx, f.pool.QueryRow, req, proof)
	if err != nil || !strings.Contains(text, "供电") {
		t.Fatal(text, err)
	}
	out, err := repo.ImpressionSnapshot(f.ctx, req)
	if err != nil || strings.Contains(out.Intent, "供电") || strings.Contains(out.Text, "供电") {
		t.Fatal(out, err)
	}
	f.policy.AllowHistoryRead = false
	if err = f.scopeRepo.Upsert(f.ctx, f.bot, f.policy); err != nil {
		t.Fatal(err)
	}
	view, err = repo.SocialProfile(f.ctx, q, "")
	if err != nil || len(view.Topics) > 0 {
		t.Fatal(view, err)
	}
	if _, err := restoreTopics(f.ctx, f.pool.QueryRow, req, proof); err == nil {
		t.Fatal("revoked sources restored")
	}
	checkSearch(0)
	checkIndex(false)
	out, err = repo.ImpressionSnapshot(f.ctx, req)
	if err != nil || out.Intent != "" {
		t.Fatal(out, err)
	}
}
