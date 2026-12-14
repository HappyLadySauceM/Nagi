//go:build integration

package infrastructure

import (
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestIntentImageSourcePG(t *testing.T) {
	pool := dbtest.Open(t)
	repo, err := NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"group", "private"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			bot, target, sender, platform := time.Now().UnixNano(), int64(700), int64(800), int64(900)
			if kind == "private" {
				sender = target
			}
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec("INSERT INTO bot_accounts(bot_id) VALUES($1)", bot)
			var conversation string
			if err := pool.QueryRow(ctx, `INSERT INTO conversations(id,bot_id,kind,target_id)
 VALUES(gen_random_uuid(),$1,$2,$3) RETURNING id`, bot, kind, target).Scan(&conversation); err != nil {
				t.Fatal(err)
			}
			exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,reply_mode)
 VALUES($1,$2,$3,true,true,'intent_based')`, bot, kind, target)
			var row int64
			if err := pool.QueryRow(ctx, `INSERT INTO messages(bot_id,conversation_id,sender_id,platform_message_id,direction,segments)
 VALUES($1,$2,$3,$4,'incoming','[{"type":"image","data":{"file":"fixture"}}]') RETURNING id`,
				bot, conversation, sender, platform).Scan(&row); err != nil {
				t.Fatal(err)
			}
			input := domain.Input{Task: domain.Task{BotID: bot, TargetID: target, Kind: kind, ConversationID: conversation,
				Message: domain.Message{RowID: row, SenderID: sender, MessageID: platform}}}
			called := false
			use := func(segments []ob.Segment) error {
				called = true
				if len(segments) != 1 || segments[0].Type != ob.SegImage || segments[0].Data["file"] != "fixture" {
					t.Error("source did not use the retained current image")
				}
				return nil
			}
			if err := repo.WithIntentImageSource(ctx, input, use); err != nil || !called {
				t.Fatalf("valid source unavailable: %v", err)
			}
			deny := func(input domain.Input) {
				t.Helper()
				called = false
				if err := repo.WithIntentImageSource(ctx, input, use); err == nil || called {
					t.Fatal("unauthorized source reached callback")
				}
			}
			wrong := input
			wrong.Task.Message.SenderID++
			deny(wrong)
			wrong = input
			wrong.Task.TargetID++
			deny(wrong)
			exec(`UPDATE scope_policies SET enabled=false WHERE bot_id=$1`, bot)
			deny(input)
			exec(`UPDATE scope_policies SET enabled=true WHERE bot_id=$1`, bot)
			if kind == "group" {
				exec(`INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id,received_at)
 VALUES($1,$2,$3,$4,$4,now())`, bot, target, platform, sender)
				deny(input)
				exec("DELETE FROM group_source_recalls WHERE bot_id=$1", bot)
			} else {
				exec("INSERT INTO private_source_recalls(bot_id,peer_id,platform_message_id) VALUES($1,$2,$3)", bot, target, platform)
				deny(input)
				exec("DELETE FROM private_source_recalls WHERE bot_id=$1", bot)
			}
			exec("DELETE FROM messages WHERE bot_id=$1", bot)
			deny(input)
			exec("DELETE FROM scope_policies WHERE bot_id=$1", bot)
			exec("DELETE FROM conversations WHERE bot_id=$1", bot)
			exec("DELETE FROM bot_accounts WHERE bot_id=$1", bot)
		})
	}
}
