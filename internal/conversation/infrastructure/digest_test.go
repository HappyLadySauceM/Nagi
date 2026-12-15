//go:build integration

package infrastructure

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestDigestWorkerRevocation(t *testing.T) {
	ctx := t.Context()
	db := dbtest.Open(t)
	repo, err := NewRepo(db)
	if err != nil {
		t.Fatal(err)
	}
	bot := time.Now().UnixMicro()
	m, err := repo.Ingest(ctx, domain.IngestInput{BotID: bot, TargetID: 88, SenderID: 9, Kind: domain.KindGroup, PlatformMessageID: 1000, Text: "GTNH"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, q := range []string{"DELETE FROM conversation_digests WHERE bot_id=$1", "DELETE FROM scope_policies WHERE bot_id=$1", "DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)", "DELETE FROM messages WHERE bot_id=$1", "DELETE FROM conversations WHERE bot_id=$1"} {
			if _, err := db.Exec(context.Background(), q, bot); err != nil {
				t.Error(err)
			}
		}
	})
	if _, err = db.Exec(ctx, `INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read,reply_mode,version) VALUES($1,'group',88,true,true,true,'intent_based',3)`, bot); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, `INSERT INTO messages(conversation_id,bot_id,sender_id,direction,text_content,platform_message_id,segments)
 SELECT $1,$2,9,'incoming',repeat('GTNH LV',20),i,'[]'::jsonb FROM generate_series(1,19) i`, m.ConversationID, bot); err != nil {
		t.Fatal(err)
	}
	q := ContextQuery{Conversation: m.ConversationID, Bot: bot, Speaker: 9, Kind: "group", Target: 88, Trigger: 1 << 62, At: time.Now().Add(time.Minute), Budget: 4000}
	c := contextbudget.Default()
	p := models.Profile{ID: "fixture", Version: 1, ContextWindow: 8192}
	if _, err = repo.ReplyContext(ctx, q, c, p, 3); err != nil {
		t.Fatal(err)
	}
	calls := 0
	w := DigestWorker{Repo: repo, Settings: contextbudget.Default, Resolve: func(context.Context, string, int64, string, int64) (models.Resolved, error) {
		return models.Resolved{Profile: p}, nil
	}, Generate: func(_ context.Context, _ models.Resolved, text string, _ int) (string, error) {
		calls++
		if !strings.Contains(text, "GTNH") {
			t.Fatal(text)
		}
		return `{"topics":["GTNH"],"progress":["LV"]}`, nil
	}}
	if err = w.process(ctx); err != nil {
		t.Fatal(err)
	}
	d, err := repo.Digest(ctx, q, p, 3)
	if err != nil || d.ID == "" || calls != 1 {
		t.Fatalf("digest=%+v calls=%d err=%v", d, calls, err)
	}
	first := d
	if _, err = db.Exec(ctx, `INSERT INTO messages(conversation_id,bot_id,sender_id,direction,text_content,platform_message_id,segments)
 SELECT $1,$2,9,'incoming',repeat('GTNH LV',20),i,'[]'::jsonb FROM generate_series(20,38) i`, m.ConversationID, bot); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.ReplyContext(ctx, q, c, p, 3); err != nil {
		t.Fatal(err)
	}
	if err = w.process(ctx); err != nil {
		t.Fatal(err)
	}
	d, err = repo.Digest(ctx, q, p, 3)
	if err != nil || d.Through <= first.Through || calls != 2 {
		t.Fatalf("incremental digest=%+v: %v", d, err)
	}
	if _, err = db.Exec(ctx, `UPDATE messages SET control_kind='memory_consent_command' WHERE id=$1`, first.Through); err != nil {
		t.Fatal(err)
	}
	d, err = repo.Digest(ctx, q, p, 3)
	if err != nil || d.ID != "" {
		t.Fatalf("invalid source retained: %+v %v", d, err)
	}
}
