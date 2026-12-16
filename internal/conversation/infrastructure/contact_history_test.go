//go:build integration

package infrastructure

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestContactHistoryScopeAndCursor(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	bot := time.Now().UnixMicro()
	t.Cleanup(func() {
		for _, stmt := range []string{
			"UPDATE messages SET outbound_id=NULL WHERE bot_id=$1",
			"DELETE FROM agent_outbound_messages WHERE bot_id=$1",
			"DELETE FROM scope_policies WHERE bot_id=$1",
			"DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)",
			"DELETE FROM messages WHERE bot_id=$1", "DELETE FROM conversations WHERE bot_id=$1"} {
			if _, err := pool.Exec(context.Background(), stmt, bot); err != nil {
				t.Error(err)
			}
		}
	})
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	ingest := func(kind domain.Kind, target, sender int64) string {
		got, err := repo.Ingest(ctx, domain.IngestInput{BotID: bot, TargetID: target, SenderID: sender, Kind: kind, PlatformMessageID: 1000 + target, Text: "测试聊天"})
		if err != nil {
			t.Fatal(err)
		}
		return got.ConversationID
	}
	group := ingest(domain.KindGroup, 88, 9)
	ingest(domain.KindGroup, 89, 10)
	ingest(domain.KindPrivate, 9, 9)
	exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled) VALUES($1,'group',0,true),($1,'private',9,true)`, bot)
	exec(`INSERT INTO messages(conversation_id,bot_id,sender_id,direction,text_content,platform_message_id,segments)
 SELECT $1,$2,CASE WHEN i=42 THEN 10 ELSE 9 END,'incoming','Hello',i,'[]'::jsonb FROM generate_series(1,42) i`, group, bot)
	exec(`WITH outbound AS (
 INSERT INTO agent_outbound_messages(id,job_id,conversation_id,bot_id,sequence,text_content,status,target_kind,target_id)
 SELECT gen_random_uuid(),j.id,$1,$2,1,'你好','sent','group',88
 FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id WHERE m.conversation_id=$1 LIMIT 1
 RETURNING id)
 INSERT INTO messages(conversation_id,bot_id,sender_id,direction,sent_status,text_content,platform_message_id,segments,outbound_id)
 SELECT $1,$2,$2,'outgoing','sent','你好',1234,'[]',id FROM outbound`, group, bot)
	q := domain.ContactHistoryQuery{BotID: bot, UserID: 9, ConversationID: group}
	sources, err := repo.ContactSources(ctx, q)
	if err != nil || len(sources) != 2 {
		t.Fatalf("sources: %+v %v", sources, err)
	}
	check := func(want int) domain.ContactPage {
		t.Helper()
		p, err := repo.ContactMessages(ctx, q)
		if err != nil || len(p.Items) != want {
			t.Fatalf("messages %d want %d: %v", len(p.Items), want, err)
		}
		return p
	}
	page := check(40)
	if !page.More || !page.Items[0].Outgoing || page.Items[1].SenderID != "9" || page.Items[1].SourceID != page.Items[1].ID || page.Items[0].SourceID == "" || page.Items[0].SourceID == page.Items[0].ID {
		t.Fatalf("wrong reply or user %+v", page.Items[:2])
	}
	q.Before, _ = strconv.ParseInt(page.Items[39].ID, 10, 64)
	check(3)
	q.Anchor, q.Before = q.Before, 0
	check(4)
	q.Search = "hello"
	check(3)
	q.Anchor = 0
	q.UserID = 10
	check(1)
	q.GroupID, q.UserID = 88, 0
	if check(40).Items[0].SenderID != "10" {
		t.Fatal("missing group member")
	}
	future := time.Now().Add(time.Hour)
	q.From = &future
	check(0)
	q.From = nil
	q.Search = "测试聊天"
	check(1)
	exec(`UPDATE message_jobs SET source_recalled=true WHERE incoming_message_id IN (SELECT id FROM messages WHERE conversation_id=$1)`, group)
	check(0)
	q.Search = "你好"
	check(0)
	q.Search = ""
	q.BotID++
	check(0)
	q.BotID--
	exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,allow_history_read) VALUES($1,'group',88,true,false)`, bot)
	check(0)
	if sources, err := repo.ContactSources(ctx, q); err != nil || len(sources) != 0 {
		t.Fatalf("revoked: %+v %v", sources, err)
	}
}
