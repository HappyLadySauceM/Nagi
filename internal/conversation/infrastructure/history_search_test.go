//go:build integration

package infrastructure

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestPostgresHistorySearchUsesOnlyVisiblePriorText(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC().Truncate(time.Microsecond)
	fixtureBot := before.UnixMicro()
	makeConversation := func(bot, target int64, kind domain.Kind) string {
		got, err := repo.Ingest(ctx, domain.IngestInput{BotID: bot, TargetID: target, SenderID: 9, Kind: kind, PlatformMessageID: 70001, Text: "anchor"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			for _, statement := range []string{
				`UPDATE messages SET outbound_id=NULL WHERE conversation_id=$1`,
				`DELETE FROM agent_outbound_messages WHERE conversation_id=$1`,
				`DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE conversation_id=$1)`,
				`DELETE FROM messages WHERE conversation_id=$1`,
				`DELETE FROM conversations WHERE id=$1`,
			} {
				if _, err := pool.Exec(context.Background(), statement, got.ConversationID); err != nil {
					t.Error(err)
				}
			}
		})
		return got.ConversationID
	}
	target := int64(71991)
	group := makeConversation(fixtureBot, target, domain.KindGroup)
	other := makeConversation(fixtureBot, target+1, domain.KindGroup)
	anotherBot := makeConversation(fixtureBot+1, target, domain.KindGroup)
	private := makeConversation(fixtureBot, target, domain.KindPrivate)
	insert := func(conv string, bot, sender int64, at time.Time, direction string, status any, text, segments, control string) int64 {
		var id int64
		err := pool.QueryRow(ctx, `INSERT INTO messages(conversation_id,bot_id,sender_id,created_at,direction,sent_status,text_content,segments,control_kind) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`, conv, bot, sender, at, direction, status, text, segments, control).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	at := before.Add(-time.Minute)
	in := func(text, segments string) int64 {
		return insert(group, fixtureBot, 9, at, "incoming", nil, text, segments, "")
	}
	old := in("旧资料：蓝棚开放时间", "[]")
	voice := in("[CQ:image,url=ATTACHMENTHIDDEN\nRECORDHIDDEN]\n[语音转写] 蓝棚 Open Day", `[{"type":"image","data":{"url":"ATTACHMENTHIDDEN"}},{"type":"record","data":{"_nagi_transcribed":"true","file":"RECORDHIDDEN"}}]`)
	outgoing := insert(group, fixtureBot, fixtureBot, at, "outgoing", "sent", "蓝棚 Open Day", "[]", "")
	mixed := in("stale text", `[{"type":"text","data":{"text":"蓝棚"}},{"type":"image","data":{"url":"ATTACHMENTHIDDEN"}},{"type":"text","data":{"text":" Open Day"}}]`)
	forged := in("[语音转写] 蓝棚 FORGEDHIDDEN", `[{"type":"record","data":{"file":"FAKEFILE"}}]`)
	edit := in("旧稿", `[{"type":"text","data":{"text":"旧稿"}}]`)
	if _, err := pool.Exec(ctx, `UPDATE messages SET text_content='修订：蓝棚开放时间',segments='[{"type":"text","data":{"text":"修订：蓝棚开放时间"}}]' WHERE id=$1`, edit); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"failed", "unknown"} {
		insert(group, fixtureBot, fixtureBot, at, "outgoing", status, "蓝棚 EXCLUDE", "[]", "")
	}
	insert(group, fixtureBot, 9, before.Add(-31*24*time.Hour), "incoming", nil, "蓝棚 EXCLUDE", "[]", "")
	insert(group, fixtureBot, 9, before.Add(time.Second), "incoming", nil, "蓝棚 EXCLUDE", "[]", "")
	insert(group, fixtureBot, 9, at, "incoming", nil, "蓝棚 EXCLUDE", "[]", "memory_consent_command")
	insert(other, fixtureBot, 9, at, "incoming", nil, "蓝棚 EXCLUDE", "[]", "")
	insert(anotherBot, fixtureBot+1, 9, at, "incoming", nil, "蓝棚 EXCLUDE", "[]", "")
	privateID := insert(private, fixtureBot, 9, at, "incoming", nil, "蓝棚 PRIVATE", "[]", "")
	equalBefore := insert(group, fixtureBot, 9, before, "incoming", nil, "蓝棚边界", "[]", "")
	anchor := insert(group, fixtureBot, 9, before, "incoming", nil, "蓝棚 EXCLUDE", "[]", "")
	insert(group, fixtureBot, 9, before, "incoming", nil, "蓝棚 EXCLUDE", "[]", "")
	insert(group, fixtureBot, 9, at, "incoming", nil, "蓝棚 EXCLUDE", "[]", "")
	shared := insert(group, fixtureBot, fixtureBot, at, "outgoing", "sent", "旧回复猫咖", `[{"type":"text","data":{"text":"旧回复猫咖"}}]`, "")
	if _, err := pool.Exec(ctx, `WITH outbound AS (
 INSERT INTO agent_outbound_messages(id,job_id,conversation_id,bot_id,sequence,text_content,status,target_kind,target_id,memory_dependencies)
 SELECT gen_random_uuid(),j.id,$1,$2,1,'旧回复猫咖','sent','group',$3,'[{"shared_preference":{"subject":{"user_id":12}}}]'
 FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id WHERE m.conversation_id=$1 LIMIT 1
 RETURNING id
 ) UPDATE messages SET outbound_id=outbound.id FROM outbound WHERE messages.id=$4`, group, fixtureBot, target, shared); err != nil {
		t.Fatal(err)
	}
	redactionAnchor := insert(group, fixtureBot, 9, before.Add(time.Microsecond), "incoming", nil, "withholding anchor", "[]", "")
	recent, err := repo.RecentGroupMessagesBefore(ctx, fixtureBot, group, redactionAnchor, before, time.Hour, 25)
	if err != nil {
		t.Fatal(err)
	}
	sawShared := false
	for _, message := range recent {
		if message.ID == shared {
			sawShared = true
			if message.Text != "" || len(message.Segments) != 0 {
				t.Fatalf("prior model context retains shared body: %+v", message)
			}
		}
	}
	if !sawShared {
		t.Fatal("shared output lost its reply identity")
	}
	query := domain.HistorySearch{BotID: fixtureBot, ConversationID: group, BeforeID: anchor, Before: before, After: before.Add(-30 * 24 * time.Hour), Limit: 8}
	run := func(q domain.HistorySearch, keyword string, expected ...int64) []contracts.HistoryHit {
		t.Helper()
		q.Query = keyword
		rows, err := repo.SearchHistory(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		if !reflect.DeepEqual(ids, expected) {
			t.Fatalf("query %q ids=%v, want %v, exclude forged %d", keyword, ids, expected, forged)
		}
		return rows
	}
	sharedQuery := query
	sharedQuery.BeforeID, sharedQuery.Before = redactionAnchor, before.Add(time.Microsecond)
	run(sharedQuery, "旧回复猫咖")
	rows := run(query, "蓝棚 open day", mixed, outgoing, voice, equalBefore, edit, old)
	if rows[0].Text != "蓝棚 Open Day" || rows[2].Text != "[语音转写] 蓝棚 Open Day" {
		t.Fatalf("unsafe or missing excerpts: %v", rows)
	}
	run(query, "蓝棚开放时间", edit, old)
	for _, keyword := range []string{"ATTACHMENTHIDDEN", "RECORDHIDDEN", "FORGEDHIDDEN", "EXCLUDE", "旧稿"} {
		run(query, keyword)
	}
	around := query
	around.WithContext = true
	around.Until = before
	if hits := run(around, "旧资料", old, voice); len(hits) != 2 || hits[0].Adjacent || !hits[1].Adjacent {
		t.Fatal(hits)
	}
	query.SenderID = fixtureBot
	run(query, "蓝棚", outgoing)
	query.SenderID = 0
	query.ConversationID = private
	run(query, "蓝棚", privateID)
	query.BotID = fixtureBot + 1
	run(query, "蓝棚")
	query.ConversationID, query.BotID, query.SenderID = group, fixtureBot, 9
	query.Limit = 1
	run(query, "蓝棚", equalBefore)
	query.After = before.Add(time.Microsecond)
	run(query, "蓝棚")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `LOCK TABLE messages IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	query.After, query.Query = before.Add(-time.Hour), "蓝棚"
	searchCtx, cancel := context.WithTimeout(ctx, 75*time.Millisecond)
	start := time.Now()
	missed, err := repo.SearchHistory(searchCtx, query)
	cancel()
	elapsed := time.Since(start)
	if len(missed) != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled query: %v %v", missed, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	run(query, "蓝棚", equalBefore)
	if used := pool.DB.Stats().InUse; used != 0 {
		t.Fatalf("connections in use after search: %d", used)
	}
	t.Logf("cancelled search in %s and reused the connection pool", elapsed)
}

func TestContextHistoryPagesAndExcludesPeers(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	bot := time.Now().UnixMicro()
	trigger, err := repo.Ingest(ctx, domain.IngestInput{BotID: bot, TargetID: 88, SenderID: 9, Kind: domain.KindGroup, PlatformMessageID: 1000, Text: "GTNH"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, sql := range []string{"DELETE FROM scope_policies WHERE bot_id=$1", "DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)", "DELETE FROM messages WHERE bot_id=$1", "DELETE FROM conversations WHERE bot_id=$1"} {
			if _, err := pool.Exec(context.Background(), sql, bot); err != nil {
				t.Error(err)
			}
		}
	})
	if _, err := pool.Exec(ctx, `INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read) VALUES($1,'group',88,true,true,true)`, bot); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO messages(conversation_id,bot_id,sender_id,direction,text_content,platform_message_id,segments)
 SELECT $1,$2,CASE WHEN i=130 THEN 20 ELSE 9 END,'incoming','LV',i,'[]'::jsonb FROM generate_series(1,130) i`, trigger.ConversationID, bot); err != nil {
		t.Fatal(err)
	}
	q := ContextQuery{Conversation: trigger.ConversationID, Bot: bot, Speaker: 9, Kind: "group", Target: 88, Trigger: 1 << 62, At: time.Now().Add(time.Minute), Budget: 8192}
	rows, err := repo.ContextHistory(ctx, q)
	if err != nil || len(rows) != 130 || rows[0].SenderID != 9 {
		t.Fatalf("got %d: %v", len(rows), err)
	}
	q.Budget = 40
	q.Evidence = []int64{130}
	rows, err = repo.ContextHistory(ctx, q)
	if err != nil || len(rows) != 1 || rows[0].SenderID != 20 {
		t.Fatalf("got %+v: %v", rows, err)
	}
}

func TestGroupQuotesRequireUniqueAuthorizedReceipt(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.Open(t)
	repo, err := NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	bot := time.Now().UnixMicro()
	const groupID = 88
	src, err := repo.Ingest(ctx, domain.IngestInput{BotID: bot, TargetID: groupID, SenderID: 9, Kind: domain.KindGroup, PlatformMessageID: 301, Text: "问题"})
	if err != nil {
		t.Fatal(err)
	}
	conv := src.ConversationID
	t.Cleanup(func() {
		for _, q := range []string{"DELETE FROM scope_policies WHERE bot_id=$1", "UPDATE messages SET outbound_id=NULL WHERE bot_id=$1", "DELETE FROM agent_outbound_messages WHERE bot_id=$1", "DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)", "DELETE FROM messages WHERE bot_id=$1", "DELETE FROM conversations WHERE bot_id=$1"} {
			if _, err := pool.Exec(context.Background(), q, bot); err != nil {
				t.Error(err)
			}
		}
	})
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read) VALUES($1,'group',88,true,true,true)`, bot)
	exec(`WITH sent AS (
 INSERT INTO agent_outbound_messages(id,job_id,conversation_id,bot_id,sequence,text_content,status,target_kind,target_id,platform_message_id)
 SELECT gen_random_uuid(),j.id,$1,$2,1,'答案','sent','group',88,-302
 FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id WHERE m.conversation_id=$1 RETURNING id)
 INSERT INTO messages(conversation_id,bot_id,sender_id,platform_message_id,direction,sent_status,created_at,text_content,segments,outbound_id)
 SELECT $1,$2,$2,-302,'outgoing','sent',now()-interval '2 hours','答案','[]',id FROM sent`, conv, bot)
	var trigger int64
	if err := pool.QueryRow(ctx, `INSERT INTO messages(conversation_id,bot_id,sender_id,platform_message_id,direction,created_at,text_content,segments)
 VALUES($1,$2,9,303,'incoming',now(),'继续','[{"type":"reply","data":{"id":"-302"}}]') RETURNING id`, conv, bot).Scan(&trigger); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		got, err := repo.GroupQuotesBefore(ctx, bot, groupID, conv, trigger)
		if err != nil || len(got) != want || want == 1 && (got[0].PlatformMessageID != -302 || got[0].Text != "答案") {
			t.Fatalf("got %+v err=%v want %d", got, err, want)
		}
	}
	check(1)
	exec("UPDATE scope_policies SET allow_history_read=false WHERE bot_id=$1", bot)
	check(0)
	exec("UPDATE scope_policies SET allow_history_read=true WHERE bot_id=$1", bot)
	exec("UPDATE agent_outbound_messages SET status='unknown' WHERE bot_id=$1", bot)
	check(0)
	exec("UPDATE agent_outbound_messages SET status='sent' WHERE bot_id=$1", bot)
	exec("UPDATE message_jobs SET source_recalled=true WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)", bot)
	check(0)
	exec("UPDATE message_jobs SET source_recalled=false WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)", bot)
	check(1)
	exec(`INSERT INTO messages(conversation_id,bot_id,sender_id,platform_message_id,direction,created_at,text_content,segments)
 VALUES($1,$2,10,-302,'incoming',now()-interval '1 hour','冲突','[]')`, conv, bot)
	check(0)
}
