//go:build integration

package assembly

import (
	"context"
	"testing"
	"time"

	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversationinfra "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intentinfra "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	outboundapp "github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	outbounddomain "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
	outboundinfra "github.com/HappyLadySauceM/Nagi/internal/outbound/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
)

func TestConfirmedFocusFromDeliveredHistory(t *testing.T) {
	pool := dbtest.Open(t)
	reader, err := intentinfra.NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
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
		turn, err := reader.ConfirmedFocus(ctx, intentdomain.Task{ConversationID: conv, Kind: "group", BotID: bot, TargetID: 42, Message: intentdomain.Message{RowID: row, SenderID: owner}})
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
	unassigned := incoming(10, 10)
	check(unassigned, 10, 0)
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
	candidates, err := reader.ConfirmedFocusCandidates(ctx, intentdomain.Task{ConversationID: conv, BotID: bot, TargetID: 42, Message: intentdomain.Message{RowID: current, SenderID: 10}})
	if err != nil || len(candidates) != 2 || candidates[0].MessageID != 100 || candidates[1].MessageID != 200 {
		t.Fatalf("candidate receipts=%v err=%v", candidates, err)
	}
	topic(other, first, 2)
	otherCurrent := incoming(20, 10)
	topic(otherCurrent, first, 3)
	check(otherCurrent, 20, 400)
	topic(unassigned, second, 2)
	topic(current, first, 4)
	check(current, 10, 100)
	exec(`UPDATE agent_outbound_messages SET action='set_msg_emoji_like' WHERE conversation_id=$1 AND platform_message_id=100`, conv)
	check(current, 10, 0)
	exec(`UPDATE agent_outbound_messages SET action='qq.send_voice_current' WHERE conversation_id=$1 AND platform_message_id=100`, conv)
	check(current, 10, 100)
	fragment := incoming(10, 11)
	topic(fragment, first, 5)
	var request string
	if err := pool.QueryRow(ctx, `WITH job AS (INSERT INTO message_jobs(incoming_message_id) VALUES($1) RETURNING id),
 decision AS (INSERT INTO intent_decisions(job_id,provider,decision,reason_code,created_at) SELECT id,'rules','defer','wait_merge',$6 FROM job)
 INSERT INTO intent_requests(id,scope_type,scope_id,bot_id,conversation_id,origin_job_id,origin_sender_id,thread_key,merged_message_ids,wait_expires_at)
 SELECT gen_random_uuid(),'group',42,$2,$3,id,10,'topic:' || $4::bigint,jsonb_build_array($1::bigint,$5::bigint),$7 FROM job RETURNING id`,
		current, bot, conv, first, fragment, base.Add(10*time.Second), base.Add(time.Minute)).Scan(&request); err != nil {
		t.Fatal(err)
	}
	third := incoming(10, 12)
	check(third, 10, 0)
	topic(third, first, 6)
	check(third, 10, 100)
	exec(`INSERT INTO intent_decision_snapshots(decision_id,input) SELECT d.id,jsonb_build_object('Focus',jsonb_build_object('OutboundID',o.id)) FROM intent_requests r JOIN intent_decisions d ON d.job_id=r.origin_job_id JOIN agent_outbound_messages o ON o.conversation_id=r.conversation_id AND o.platform_message_id=100 WHERE r.id=$1`, request)
	progress, err := reader.ConfirmedFocus(ctx, intentdomain.Task{ConversationID: conv, BotID: bot, TargetID: 42, Message: intentdomain.Message{RowID: third, SenderID: 10}})
	if err != nil || progress == nil || !progress.ExpiresAt.Equal(base.Add(99*time.Second)) {
		t.Fatalf("bound fragment expiry=%+v err=%v", progress, err)
	}
	exec(`INSERT INTO agent_outbound_messages(id,bot_id,conversation_id,job_id,sequence,target_kind,target_id,action,text_content,status)
 SELECT gen_random_uuid(),bot_id,conversation_id,origin_job_id,1,'group',42,'send_group_msg','fixture','unknown' FROM intent_requests WHERE id=$1`, request)
	check(third, 10, 0)
	exec(`UPDATE agent_outbound_messages SET status='failed' WHERE job_id=(SELECT origin_job_id FROM intent_requests WHERE id=$1)`, request)
	check(third, 10, 100)
	exec(`UPDATE intent_requests SET wait_expires_at=$2 WHERE id=$1`, request, base.Add(11*time.Second))
	check(third, 10, 0)
	exec(`UPDATE intent_requests SET wait_expires_at=$2 WHERE id=$1`, request, base.Add(time.Minute))
	exec(`UPDATE intent_requests SET state='cancelled' WHERE id=$1`, request)
	check(third, 10, 0)
	exec(`UPDATE group_topics SET closed=true WHERE id=$1`, first)
	check(current, 10, 0)
	check(incoming(20, 309), 20, 0)
	newSource := incoming(30, 400)
	deliver(newSource, 901, 401, "sent")
	check(incoming(30, 491), 30, 0)
	exec(`UPDATE agent_outbound_messages SET payload=jsonb_build_object('interaction_focus',jsonb_build_object('kind','clarification','anchor','你想问什么？','expected_slots',jsonb_build_array('什么'))) WHERE conversation_id=$1 AND platform_message_id=901`, conv)
	thirdOwner := incoming(30, 492)
	topic(newSource, newSource, 1)
	topic(thirdOwner, newSource, 2)
	// A scope without a fragment claim still treats an intervening inbound as a barrier.
	// 没有关联分段请求时，中间入站仍阻止推断接续。
	check(thirdOwner, 30, 0)
	withHint := incoming(31, 500)
	deliver(withHint, 902, 501, "sent")
	hintTrigger := incoming(31, 650)
	exec(`UPDATE agent_outbound_messages SET payload=jsonb_build_object('interaction_focus',jsonb_build_object('kind','clarification','anchor','正文中不存在','expected_slots',jsonb_build_array('不'))) WHERE conversation_id=$1 AND platform_message_id=902`, conv)
	check(hintTrigger, 31, 0)
	exec(`UPDATE agent_outbound_messages SET payload=jsonb_build_object('interaction_focus',jsonb_build_object('kind','clarification','anchor','你想问什么？','expected_slots',jsonb_build_array('什么'))) WHERE conversation_id=$1 AND platform_message_id=902`, conv)
	got, err := reader.ConfirmedFocus(ctx, intentdomain.Task{ConversationID: conv, BotID: bot, TargetID: 42, Message: intentdomain.Message{RowID: hintTrigger, SenderID: 31}})
	if err != nil || got == nil || got.InteractionKind != "clarification" || len(got.ExpectedSlots) != 1 || got.ExpectedSlots[0] != "什么" || !got.ExpiresAt.Equal(base.Add(801*time.Second)) || !got.HardDeadline.Equal(base.Add(1101*time.Second)) {
		t.Fatalf("anchored focus=%+v err=%v", got, err)
	}
	closeRow := incoming(31, 651)
	topic(closeRow, second, 3)
	exec(`WITH job AS (INSERT INTO message_jobs(incoming_message_id) VALUES($1) RETURNING id),
 d AS (INSERT INTO intent_decisions(job_id,provider,decision,reason_code,created_at) SELECT id,'fixture','silent','focus_closed',$2 FROM job RETURNING id)
 INSERT INTO intent_decision_snapshots(decision_id,input) SELECT d.id,jsonb_build_object('Focus',jsonb_build_object('OutboundID',o.id)) FROM d,agent_outbound_messages o WHERE o.conversation_id=$3 AND o.platform_message_id=902`, closeRow, base.Add(652*time.Second), conv)
	topic(withHint, withHint, 1)
	topic(hintTrigger, second, 4)
	afterClose := incoming(31, 653)
	topic(afterClose, withHint, 2)
	check(afterClose, 31, 0)

	// The invitation is still live after the ordinary two-minute group history window.
	// 普通群历史窗口已过时，显式邀请仍在其有效期内。
	source := incoming(32, 700)
	exec(`UPDATE messages SET platform_message_id=904,text_content='起始问题' WHERE id=$1`, source)
	topic(source, source, 1)
	deliver(source, 903, 701, "sent")
	trigger := incoming(32, 850)
	topic(trigger, trigger, 1)
	task := intentdomain.Task{ConversationID: conv, Kind: "group", BotID: bot, TargetID: 42, Message: intentdomain.Message{RowID: trigger, SenderID: 32}}
	setHint := func(kind, anchor string, allow bool) {
		t.Helper()
		exec(`UPDATE agent_outbound_messages SET payload=jsonb_build_object('interaction_focus',jsonb_build_object('kind',$1::text,'anchor',$2::text,'expected_slots',jsonb_build_array('什么'),'topic_switch_allowed',$3::boolean)) WHERE conversation_id=$4 AND platform_message_id=903`, kind, anchor, allow, conv)
	}
	checkInvitations := func(task intentdomain.Task, want int) {
		t.Helper()
		turns, err := reader.ConfirmedFocusCandidates(ctx, task)
		if err != nil || len(turns) != want || want == 1 && (turns[0].MessageID != 903 || turns[0].SourceMessageID != 904 || !turns[0].InvitationSourceAt.Equal(base.Add(700*time.Second)) || turns[0].TopicID != source || turns[0].OwnerSenderID != 32 || !turns[0].ExpiresAt.Equal(base.Add(1001*time.Second))) {
			t.Fatalf("cross-topic candidates=%+v want=%d err=%v", turns, want, err)
		}
	}
	setHint("invitation", "你想问什么？", false)
	checkInvitations(task, 0)
	setHint("clarification", "你想问什么？", true)
	checkInvitations(task, 0)
	setHint("invitation", "缺失什么", true)
	checkInvitations(task, 0)
	setHint("invitation", "你想问什么？", true)
	checkInvitations(task, 1)
	check(trigger, 32, 0)
	foreign := task
	foreign.Message.SenderID = 33
	checkInvitations(foreign, 0)
	foreign = task
	foreign.TargetID = 43
	checkInvitations(foreign, 0)
	historyRepo, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	history, err := historyRepo.RecentGroupMessagesBefore(ctx, bot, conv, trigger, time.Time{}, intentdomain.GroupWindow, intentdomain.GroupRecentLimit)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range history {
		if m.ID == source || m.PlatformMessageID == 903 {
			t.Fatal("invitation unexpectedly in ordinary history")
		}
	}
	for n := 0; n < 3; n++ {
		bad := incoming(32, 710+n*2)
		topic(bad, bad, 1)
		receipt := int64(910 + n)
		deliver(bad, receipt, 711+n*2, "sent")
		exec(`UPDATE agent_outbound_messages SET payload='{"interaction_focus":{"kind":"invitation","topic_switch_allowed":true,"anchor":"missing","expected_slots":["missing"]}}' WHERE conversation_id=$1 AND platform_message_id=$2`, conv, receipt)
	}
	// Insert a new trigger after the three newer but unbound proposals.
	// 在三条较新但无法绑定正文的建议之后插入新的触发消息。
	nextTrigger := incoming(32, 851)
	topic(nextTrigger, trigger, 2)
	next := task
	next.Message.RowID = nextTrigger
	checkInvitations(next, 1)

	exec(`UPDATE messages SET created_at=$2 WHERE id=$1`, trigger, base.Add(1001*time.Second))
	checkInvitations(task, 0)

}

func TestDeliveredSearchInvitationAnswersNextGroupQuestion(t *testing.T) {
	for _, recovery := range []string{"settle", "job failure", "expired lease", "unknown"} {
		t.Run(recovery, func(t *testing.T) { testFocusDelivery(t, recovery) })
	}
}

func testFocusDelivery(t *testing.T, recovery string) {
	ctx := context.Background()
	pool := dbtest.Open(t)
	reader, err := intentinfra.NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	conv, err := conversationinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := outboundinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	const bot, group, owner = 986774, 42, 123
	const invitation = "可以查公开资料。你想查哪个主题？"
	const question = "景德镇的陶瓷博物馆周一开放吗？"
	ingest := func(id int64, text string) conversationdomain.IngestResult {
		t.Helper()
		result, err := conv.Ingest(ctx, conversationdomain.IngestInput{BotID: bot, Kind: conversationdomain.KindGroup, TargetID: group, SenderID: owner, PlatformMessageID: id, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	source := ingest(-1701, "Nagi，你能查公开资料吗？")
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)`, `DELETE FROM messages WHERE bot_id=$1`, `DELETE FROM conversations WHERE bot_id=$1`, `DELETE FROM scope_policies WHERE bot_id=$1`, `DELETE FROM bot_accounts WHERE bot_id=$1`} {
			if _, err := pool.Exec(ctx, q, bot); err != nil {
				t.Error(err)
			}
		}
	})
	if _, err := pool.Exec(ctx, `INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,allow_history_read,reply_mode,message_interval_ms) VALUES($1,'group',$2,true,true,true,'intent_based',0)`, bot, group); err != nil {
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
	turn, err := reader.ConfirmedFocus(ctx, task)
	if err != nil || turn == nil || turn.SourceText != "Nagi，你能查公开资料吗？" || turn.Text != invitation || turn.MessageID != receipt {
		t.Fatalf("focus=%+v err=%v", turn, err)
	}
	in := intentdomain.Input{Task: task, Now: task.Message.CreatedAt, Focus: turn}
	in.Policy.Enabled, in.Policy.AllowHistoryRead, in.Policy.StoreMessages = true, true, true
	cls := intentdomain.Classification{Available: true, PrimaryScene: "C01", Target: intentdomain.TargetSelfAgent, FocusRelation: intentdomain.FocusRelationInvitedQuestion, Control: "none", MessageState: "complete", Confidence: 0.64, AlreadyResolved: 0.27}
	rule := intentdomain.EvaluateHardRules(in, cls, intentdomain.MetadataSignals{})
	if rule.Action != intentdomain.DecisionReply || rule.ReasonCode != intentdomain.ReasonFocusQuestion {
		t.Fatalf("decision=%+v", rule)
	}
	if turn.OutboundID != slot.ID || turn.SourceMessageID != -1701 || turn.OwnerSenderID != owner {
		t.Fatalf("wrong focus identity: %+v", turn)
	}
	decisions, err := intentinfra.NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	task.JobID, task.ClaimToken = next.JobID, dbtest.Claim(t, pool, next.JobID)
	run, owned, err := decisions.StartDecisionRun(ctx, task)
	if err != nil || !owned {
		t.Fatalf("start: %v %v", owned, err)
	}
	decision := intentdomain.FinalDecision{RunID: run, Decision: rule.Action, ReasonCode: rule.ReasonCode, Snapshot: &intentdomain.DecisionSnapshot{RunID: run, Version: intentdomain.SnapshotVersion, Input: intentdomain.SnapshotInput{Focus: turn, Task: task}}}
	if err := decisions.RecordDecisionRun(ctx, task.JobID, decision, task.ClaimToken); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE scope_policies SET allow_history_read=false WHERE bot_id=$1`, bot); err != nil {
		t.Fatal(err)
	}
	if opened, err := decisions.BeginDecisionReply(ctx, task, run); err != nil || opened {
		t.Fatalf("revoked history claim=%v err=%v", opened, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE scope_policies SET allow_history_read=true WHERE bot_id=$1`, bot); err != nil {
		t.Fatal(err)
	}
	// Two attempts to start generation can open the reply boundary only once.
	// 两次并发启动生成只能有一次取得回复权。
	type attempt struct {
		opened bool
		err    error
	}
	results := make(chan attempt, 2)
	for range 2 {
		go func() { ok, e := decisions.BeginDecisionReply(ctx, task, run); results <- attempt{ok, e} }()
	}
	wins := 0
	for range 2 {
		got := <-results
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.opened {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("claim winners=%d", wins)
	}
	if got, err := reader.ConfirmedFocus(ctx, task); err != nil || got != nil {
		t.Fatalf("claimed candidate=%+v err=%v", got, err)
	}
	reply, err := ledger.Reserve(ctx, outbounddomain.ReserveInput{ClaimToken: task.ClaimToken, JobID: task.JobID, BotID: bot, ConversationID: task.ConversationID, Text: "已完成", ToolCallID: "final"})
	if err != nil {
		t.Fatal(err)
	}
	var consumed bool
	checkReceipt := func(want bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT focus_claim_job_id=$2 AND COALESCE(focus_consumed_by=$3::uuid,false) FROM agent_outbound_messages WHERE id=$1`, slot.ID, task.JobID, reply.ID).Scan(&consumed); err != nil || consumed != want {
			t.Fatalf("consumed=%v want=%v err=%v", consumed, want, err)
		}
	}
	checkReceipt(false)
	if recovery == "unknown" {
		if err := ledger.MarkSending(ctx, reply.ID, task.ClaimToken); err != nil {
			t.Fatal(err)
		}
		if err := conv.FailJob(ctx, task.JobID, "process_error", 0, 5, task.ClaimToken); err != nil {
			t.Fatal(err)
		}
		var frozen bool
		if err := pool.QueryRow(ctx, `SELECT f.focus_claim_job_id=j.id AND f.focus_consumed_by IS NULL AND s.status='unknown' AND j.status='failed' FROM agent_outbound_messages f,agent_outbound_messages s,message_jobs j WHERE f.id=$1 AND s.id=$2 AND j.id=$3`, slot.ID, reply.ID, task.JobID).Scan(&frozen); err != nil || !frozen {
			t.Fatalf("unknown frozen=%v err=%v", frozen, err)
		}
		return
	}
	// Reject the consumption write and verify that the receipt also rolls back.
	// 拒绝消费写入时，投递回执也必须一起回滚。
	if _, err := pool.Exec(ctx, `ALTER TABLE agent_outbound_messages ADD CONSTRAINT test_reject_consumption CHECK (focus_consumed_by IS NULL) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `ALTER TABLE agent_outbound_messages DROP CONSTRAINT IF EXISTS test_reject_consumption`); err != nil {
			t.Error(err)
		}
	})
	if _, err = outboundapp.Deliver(ctx, ledger, reply.ID, func(context.Context) (int64, error) { return -1704, nil }, task.ClaimToken); err == nil {
		t.Fatal("expected settlement failure")
	}
	var status string
	var histories int
	if err := pool.QueryRow(ctx, `SELECT status,(SELECT count(*) FROM messages WHERE outbound_id=$1) FROM agent_outbound_messages WHERE id=$1`, reply.ID).Scan(&status, &histories); err != nil || status != "sending" || histories != 0 {
		t.Fatalf("rolled-back delivery=%s histories=%d err=%v", status, histories, err)
	}
	checkReceipt(false)
	if _, err := pool.Exec(ctx, `ALTER TABLE agent_outbound_messages DROP CONSTRAINT test_reject_consumption`); err != nil {
		t.Fatal(err)
	}
	switch recovery {
	case "job failure":
		err = conv.FailJob(ctx, task.JobID, "process_error", 0, 5, task.ClaimToken)
	case "expired lease":
		if _, e := pool.Exec(ctx, `UPDATE message_jobs SET lease_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1`, task.JobID); e != nil {
			t.Fatal(e)
		}
		err = conv.RecoverStaleJobs(ctx)
	default:
		err = ledger.Settle(ctx, reply.ID, outboundapp.Outcome{Status: outbounddomain.StatusSent, PlatformMessageID: -1704}, task.ClaimToken)
	}
	if err != nil {
		t.Fatal(err)
	}
	checkReceipt(true)
	if err = ledger.Settle(ctx, reply.ID, outboundapp.Outcome{Status: outbounddomain.StatusSent, PlatformMessageID: -1704}, task.ClaimToken); err != nil {
		t.Fatal(err)
	}
	checkReceipt(true)

}
