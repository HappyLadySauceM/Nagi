//go:build integration

package assembly

import (
	"context"
	"testing"
	"time"

	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestConfirmedFocusFromDeliveredHistory(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const bot = 986773
	exec(`INSERT INTO bot_accounts(bot_id,nickname) VALUES($1,'focus fixture')`, bot)
	var conv string
	if err := pool.QueryRow(ctx, `INSERT INTO conversations(id,bot_id,kind,target_id) VALUES(gen_random_uuid(),$1,'group',42) RETURNING id`, bot).Scan(&conv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		exec(`DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE conversation_id=$1)`, conv)
		exec(`DELETE FROM messages WHERE conversation_id=$1`, conv)
		exec(`DELETE FROM conversations WHERE id=$1`, conv)
		exec(`DELETE FROM bot_accounts WHERE bot_id=$1`, bot)
	})
	base := time.Now().UTC().Truncate(time.Second)
	incoming := func(owner int64, sec int) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO messages(conversation_id,bot_id,direction,sender_id,created_at) VALUES($1,$2,'incoming',$3,$4) RETURNING id`, conv, bot, owner, base.Add(time.Duration(sec)*time.Second)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	deliver := func(source, receipt int64, sec int, status string) {
		t.Helper()
		exec(`WITH job AS (INSERT INTO message_jobs(incoming_message_id,status) VALUES($1,'done') RETURNING id), slot AS (
 INSERT INTO agent_outbound_messages(id,bot_id,conversation_id,job_id,sequence,target_kind,target_id,action,text_content,status,platform_message_id)
 SELECT gen_random_uuid(),$2,$3,id,1,'group',42,'send_group_msg','你想问什么？',$4,$5 FROM job RETURNING id,text_content)
 INSERT INTO messages(conversation_id,bot_id,direction,sender_id,outbound_id,text_content,sent_status,platform_message_id,created_at)
 SELECT $3,$2,'outgoing',$2,id,text_content,$4,$5,$6 FROM slot`, source, bot, conv, status, receipt, base.Add(time.Duration(sec)*time.Second))
	}
	check := func(row, owner, want int64) {
		t.Helper()
		turn, err := (confirmedFocusReader{pool}).ConfirmedFocus(ctx, intentdomain.Task{ConversationID: conv, Kind: "group", BotID: bot, TargetID: 42, Message: intentdomain.Message{RowID: row, SenderID: owner}})
		if err != nil || want == 0 && turn != nil || want != 0 && (turn == nil || turn.MessageID != want || turn.Text != "你想问什么？" || turn.SentAt.IsZero()) {
			t.Fatalf("row=%d want=%d got=%+v err=%v", row, want, turn, err)
		}
	}
	first := incoming(10, 0)
	second := incoming(10, 1)
	failed := incoming(10, 2)
	other := incoming(20, 3)
	deliver(second, 200, 5, "sent")
	deliver(first, 100, 6, "sent")
	deliver(failed, 300, 7, "unknown")
	deliver(other, 400, 8, "sent")
	current := incoming(10, 9)
	check(current, 10, 200)
	check(current, 10, 200)
	check(current, 20, 0)
	check(incoming(10, 10), 10, 0)
	topic := func(source, topic int64, version int) {
		t.Helper()
		if version == 1 {
			exec(`INSERT INTO group_topics(id,conversation_id,version,expires_at) VALUES($1,$2,1,$3)`, topic, conv, base.Add(time.Hour))
		}
		exec(`INSERT INTO group_topic_routes(id,conversation_id,deadline,status) VALUES($1,$2,$3,'resolved')`, source, conv, base.Add(time.Hour))
		exec(`INSERT INTO group_topic_inputs(id,conversation_id,topic_id,route_id,version,action) VALUES(gen_random_uuid(),$1,$2,$3,$4,'follow_up')`, conv, topic, source, version)
	}
	topic(first, first, 1)
	topic(second, second, 1)
	check(current, 10, 0)
	topic(other, first, 2)
	otherCurrent := incoming(20, 10)
	topic(otherCurrent, first, 3)
	check(otherCurrent, 20, 400)
	topic(current, first, 4)
	check(current, 10, 100)
	exec(`UPDATE agent_outbound_messages SET action='set_msg_emoji_like' WHERE conversation_id=$1 AND platform_message_id=100`, conv)
	check(current, 10, 0)
	exec(`UPDATE agent_outbound_messages SET action='qq.send_voice_current' WHERE conversation_id=$1 AND platform_message_id=100`, conv)
	check(current, 10, 100)
	exec(`UPDATE group_topics SET closed=true WHERE id=$1`, first)
	check(current, 10, 0)
	check(incoming(20, 309), 20, 0)
}

func TestDeliveredSearchInvitationAnswersNextGroupQuestion(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Open(t)
	conv, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := outboundinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	const bot, group, owner = 986774, 42, 123
	const invitation = "能呀，我有联网搜索功能，可以帮你查一些公开信息。你有想查的东西直接说就行～"
	const question = "你知道文明6嘛？"
	ingest := func(id int64, text string) conversationdomain.IngestResult {
		t.Helper()
		result, err := conv.Ingest(ctx, conversationdomain.IngestInput{BotID: bot, Kind: conversationdomain.KindGroup, TargetID: group, SenderID: owner, PlatformMessageID: id, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	source := ingest(-1701, "nagi 你能进行联网搜索嘛？")
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)`, `DELETE FROM messages WHERE bot_id=$1`, `DELETE FROM conversations WHERE bot_id=$1`, `DELETE FROM scope_policies WHERE bot_id=$1`, `DELETE FROM bot_accounts WHERE bot_id=$1`} {
			if _, err := pool.Exec(ctx, q, bot); err != nil {
				t.Error(err)
			}
		}
	})
	if _, err := pool.Exec(ctx, `INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages) VALUES($1,'group',$2,true,true)`, bot, group); err != nil {
		t.Fatal(err)
	}
	claim := dbtest.Claim(t, pool, source.JobID)
	slot, err := ledger.Reserve(ctx, outbounddomain.ReserveInput{ClaimToken: claim, JobID: source.JobID, BotID: bot, ConversationID: source.ConversationID, Text: invitation, ToolCallID: "final"})
	if err != nil {
		t.Fatal(err)
	}
	const receipt = -1702
	if _, err := outboundapp.Deliver(ctx, ledger, slot.ID, func(context.Context) (int64, error) { return receipt, nil }, claim); err != nil {
		t.Fatal(err)
	}
	next := ingest(1703, question)
	task := intentdomain.Task{Kind: "group", BotID: bot, TargetID: group, ConversationID: next.ConversationID, Message: intentdomain.Message{RowID: next.MessageID, SenderID: owner, Text: question}}
	if err := pool.QueryRow(ctx, `SELECT created_at FROM messages WHERE id=$1`, next.MessageID).Scan(&task.Message.CreatedAt); err != nil {
		t.Fatal(err)
	}
	turn, err := (confirmedFocusReader{pool}).ConfirmedFocus(ctx, task)
	if err != nil || turn == nil || turn.SourceText != "nagi 你能进行联网搜索嘛？" || turn.Text != invitation || turn.MessageID != receipt {
		t.Fatalf("focus=%+v err=%v", turn, err)
	}
	in := intentdomain.Input{Task: task, Now: task.Message.CreatedAt, Focus: turn}
	in.Policy.Enabled, in.Policy.AllowHistoryRead, in.Policy.StoreMessages = true, true, true
	cls := intentdomain.Classification{Available: true, PrimaryScene: "C01", Target: intentdomain.TargetSelfAgent, FocusRelation: intentdomain.FocusRelationInvitedQuestion, Control: "none", MessageState: "complete", Confidence: 0.64, AlreadyResolved: 0.27}
	rule := intentdomain.EvaluateHardRules(in, cls, intentdomain.MetadataSignals{})
	if rule.Action != intentdomain.DecisionReply || rule.ReasonCode != intentdomain.ReasonFocusQuestion {
		t.Fatalf("decision=%+v", rule)
	}
}
