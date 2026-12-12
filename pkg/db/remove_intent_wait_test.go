//go:build integration

package db_test

import (
	"context"
	"database/sql"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"github.com/HappyLadySauceM/Nagi/pkg/db/migrations"
)

func TestRemoveIntentRequestsCancelsOnlyUnsentWaits(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := t.Context()
	retire := fstest.MapFS{}
	for _, suffix := range []string{".up.sql", ".down.sql"} {
		name := "20261213001700_remove_intent_requests" + suffix
		payload, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		retire[name] = &fstest.MapFile{Data: payload}
	}
	if err := db.Down(ctx, pool, retire); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Migrate(context.Background(), pool, retire); err != nil {
			t.Error(err)
		}
	})
	bot := time.Now().UnixNano()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO bot_accounts(bot_id) VALUES($1)", bot)
	t.Cleanup(func() {
		for _, query := range []string{
			"DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)",
			"DELETE FROM messages WHERE bot_id=$1",
			"DELETE FROM conversations WHERE bot_id=$1",
			"DELETE FROM bot_accounts WHERE bot_id=$1",
		} {
			if _, err := pool.Exec(context.Background(), query, bot); err != nil {
				t.Error(err)
			}
		}
	})
	type sample struct {
		kind, wait, decision, reason, outgoing, wanted string
		waitReason                                     string
		jobID                                          int64
		processing, snapshot, delivery                 bool
	}
	samples := []sample{
		{kind: "group", wait: "open", decision: "defer", reason: "collect_fragments", outgoing: "prepared", wanted: "cancelled"},
		{kind: "private", wait: "open", decision: "defer", reason: "collect_fragments", wanted: "cancelled", processing: true},
		{kind: "group", wait: "done", decision: "reply", reason: "wait_unanswered", wanted: "cancelled"},
		{kind: "group", wait: "open", decision: "reply", reason: "scene_directed", outgoing: "sent", wanted: "pending"},
		{kind: "group", wanted: "pending"},
		{kind: "group", wait: "done", decision: "reply", reason: "focus_material", snapshot: true, wanted: "cancelled"},
		{kind: "group", wait: "open", decision: "reply", reason: "scene_directed", outgoing: "prepared", delivery: true, wanted: "pending"},
		{kind: "group", wait: "cancelled", waitReason: "stop_requested", decision: "defer", reason: "collect_fragments", wanted: "cancelled"},
		{kind: "group", wait: "cancelled", waitReason: "superseded_by_explicit", decision: "defer", reason: "collect_fragments", wanted: "cancelled", processing: true},
		{kind: "group", wait: "cancelled", waitReason: "wait_reply_not_granted", decision: "silent", reason: "wait_reply_not_granted", wanted: "cancelled"},
		{kind: "private", wait: "cancelled", waitReason: "stop_requested", wanted: "cancelled"},
		{kind: "private", wait: "done", decision: "defer", reason: "wait_score", wanted: "cancelled"},
		{kind: "group", wait: "cancelled", waitReason: "superseded_by_explicit", decision: "reply", reason: "scene_directed", wanted: "pending"},
		{kind: "group", wait: "done", decision: "reply", reason: "scene_directed", wanted: "pending"},
	}
	for i := range samples {
		fixture := &samples[i]
		target := int64(i + 100)
		var room string
		if err := pool.QueryRow(ctx, "INSERT INTO conversations(id,bot_id,kind,target_id) VALUES(gen_random_uuid(),$1,$2,$3) RETURNING id", bot, fixture.kind, target).Scan(&room); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `WITH inbound AS (
 INSERT INTO messages(conversation_id,bot_id,direction,sender_id,platform_message_id)
 VALUES($1,$2,'incoming',$3,$3) RETURNING id)
 INSERT INTO message_jobs(incoming_message_id,next_run_at,status,claim_token,lease_expires_at,delivery_continuation)
 SELECT id,now()+interval '1 hour',CASE WHEN $4 THEN 'processing' ELSE 'pending' END,
  CASE WHEN $4 THEN gen_random_uuid() END,CASE WHEN $4 THEN now()+interval '1 hour' END,$5
 FROM inbound RETURNING id`, room, bot, target, fixture.processing, fixture.delivery).Scan(&fixture.jobID); err != nil {
			t.Fatal(err)
		}
		if fixture.wait == "" {
			continue
		}
		exec(`INSERT INTO intent_requests(id,conversation_id,bot_id,scope_type,scope_id,state,origin_job_id,reason_code)
 VALUES(gen_random_uuid(),$1,$2,$3,$4,$5,$6,$7)`, room, bot, fixture.kind, target, fixture.wait, fixture.jobID, fixture.waitReason)
		if fixture.decision != "" {
			exec("INSERT INTO intent_decisions(job_id,provider,decision,reason_code) VALUES($1,'test',$2,$3)", fixture.jobID, fixture.decision, fixture.reason)
		}
		if fixture.snapshot {
			exec(`INSERT INTO intent_decision_snapshots(decision_id,input)
 SELECT id,jsonb_build_object('Request',jsonb_build_object('OriginJobID',job_id),
  'group_participation_freeze','{"version":3,"window":{"waiting_relation":"obsolete"},"first":{"request":"obsolete"}}'::jsonb)
 FROM intent_decisions WHERE job_id=$1`, fixture.jobID)
		}
		if fixture.outgoing == "sent" {
			exec(`INSERT INTO intent_decision_snapshots(decision_id,input)
 SELECT id,'{"ReviewAddresseeBeforeSend":true,"group_participation_freeze":{"version":3,"first":{"request":"retained"}}}'::jsonb
 FROM intent_decisions WHERE job_id=$1`, fixture.jobID)
		}
		if fixture.outgoing != "" {
			exec(`INSERT INTO agent_outbound_messages(id,bot_id,conversation_id,job_id,sequence,status,text_content,target_kind,target_id,charge_chars,platform_message_id)
 VALUES(gen_random_uuid(),$1,$2,$3,1,$4,'sample',$5,$6,6,CASE WHEN $4='sent' THEN 9000 END)`,
				bot, room, fixture.jobID, fixture.outgoing, fixture.kind, target)
			exec("INSERT INTO agent_run_budgets(job_id,reserved_messages,reserved_chars) VALUES($1,1,6)", fixture.jobID)
		}
	}
	checkHistory := seedRetiredIntentHistory(t, pool, bot, samples[0].jobID, samples[len(samples)-1].jobID)
	if _, err := db.Migrate(ctx, pool, retire); err != nil {
		t.Fatal(err)
	}
	checkJobs := func() {
		t.Helper()
		for _, fixture := range samples {
			var status, code string
			var claimReleased bool
			if err := pool.QueryRow(ctx, "SELECT status,COALESCE(last_error_code,''),claim_token IS NULL AND lease_expires_at IS NULL FROM message_jobs WHERE id=$1", fixture.jobID).Scan(&status, &code, &claimReleased); err != nil {
				t.Fatal(err)
			}
			if status != fixture.wanted || (code == "intent_wait_removed") != (status == "cancelled") || !claimReleased {
				t.Fatalf("job %d: status=%s code=%s, want %s", fixture.jobID, status, code, fixture.wanted)
			}
			if fixture.decision != "" {
				var decision, reason string
				if err := pool.QueryRow(ctx, "SELECT decision,reason_code FROM intent_decisions WHERE job_id=$1", fixture.jobID).Scan(&decision, &reason); err != nil || decision != fixture.decision || reason != fixture.reason {
					t.Fatalf("changed historical decision: %s / %s, %v", decision, reason, err)
				}
			}
			if fixture.snapshot {
				var cleaned bool
				if err := pool.QueryRow(ctx, `SELECT s.missing_fields ? 'retired_intent_policy' AND NOT(s.input ? 'Request')
 AND s.input#>'{group_participation_freeze,first,request}' IS NULL FROM intent_decision_snapshots s
 JOIN intent_decisions d ON d.id=s.decision_id WHERE d.job_id=$1`, fixture.jobID).Scan(&cleaned); err != nil || !cleaned {
					t.Fatalf("v3 wait-dependent snapshot was not retired: %v", err)
				}
			}
		}
	}
	checkJobs()
	checkHistory()
	var status string
	var messages, chars int
	if err := pool.QueryRow(ctx, `SELECT o.status,b.reserved_messages,b.reserved_chars FROM agent_outbound_messages o
 JOIN agent_run_budgets b ON b.job_id=o.job_id WHERE o.job_id=$1`, samples[0].jobID).Scan(&status, &messages, &chars); err != nil || status != "cancelled" || messages != 0 || chars != 0 {
		t.Fatalf("prepared slot: %s %d %d %v", status, messages, chars, err)
	}
	if err := pool.QueryRow(ctx, "SELECT status FROM agent_outbound_messages WHERE job_id=$1 AND platform_message_id=9000", samples[3].jobID).Scan(&status); err != nil || status != "sent" {
		t.Fatalf("lost confirmed delivery: %s %v", status, err)
	}
	if err := pool.QueryRow(ctx, "SELECT status FROM agent_outbound_messages WHERE job_id=$1", samples[6].jobID).Scan(&status); err != nil || status != "prepared" {
		t.Fatalf("lost scheduled delivery continuation: %s %v", status, err)
	}
	var unmodifiedSent bool
	if err := pool.QueryRow(ctx, `SELECT NOT(j.reply_input_state ? 'provisional_recipient') AND NOT(s.missing_fields ? 'retired_intent_policy')
 FROM message_jobs j JOIN intent_decisions d ON d.job_id=j.id JOIN intent_decision_snapshots s ON s.decision_id=d.id
 WHERE j.id=$1`, samples[3].jobID).Scan(&unmodifiedSent); err != nil || !unmodifiedSent {
		t.Fatalf("a previously sent decision was backfilled or retired: %v", err)
	}
	var absent bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass('intent_requests') IS NULL").Scan(&absent); err != nil || !absent {
		t.Fatalf("wait table remains: %v", err)
	}
	if err := db.Down(ctx, pool, retire); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM intent_requests").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("down did not restore the empty legacy table: %v", err)
	}
	var indexesRestored bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('intent_requests_origin_job_key') IS NOT NULL
 AND to_regclass('intent_requests_open_thread_key') IS NOT NULL`).Scan(&indexesRestored); err != nil || !indexesRestored {
		t.Fatalf("down did not restore legacy indexes: %v", err)
	}
	checkJobs()
	checkHistory()
}

func seedRetiredIntentHistory(t *testing.T, pool *db.Pool, bot, retiredJob, currentJob int64) func() {
	t.Helper()
	ctx := t.Context()
	write := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	var oldDecision, currentDecision int64
	if err := pool.QueryRow(ctx, "SELECT id FROM intent_decisions WHERE job_id=$1", retiredJob).Scan(&oldDecision); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT id FROM intent_decisions WHERE job_id=$1", currentJob).Scan(&currentDecision); err != nil {
		t.Fatal(err)
	}
	write(`INSERT INTO intent_decision_snapshots(decision_id,input,semantic,prompt)
 VALUES($1,'{"Request":{"WaitStartedAt":"obsolete"},"ReviewAddresseeBeforeSend":true,
 "Engine":{"Wait":{"MaxWaitMS":2000},"Mode":"balanced","Thresholds":{"Wait":45,"Reply":65,"Observe":25,"Retained":17}},
 "Task":{"Message":{"RowID":91}},"group_participation_freeze":{"version":1,"window":{"waiting_relation":"obsolete","trigger_id":"m1"},
 "messages":[{"Alias":"m1","RowID":91}],"first":{"request":"obsolete","rendered_prompt":"obsolete","response":"obsolete","model_fingerprint":"digest"},
 "review":{"rendered_prompt":"obsolete"},"review_reason":"conflict","review_outcome":"accepted","final_relation":"directed_to_nagi"}}',
 '{"ContinuationRepair":{"Model":"obsolete"},"group_participation":{"relation":"directed_to_nagi","initial_relation":"no_response",
 "review_outcome":"accepted","evidence_message_ids":[17],"bound_reply_message_id":23}}',
 '{"ReviewPrompt":"obsolete","Hash":"primary-hash"}'),
 ($2,'{"ReviewAddresseeBeforeSend":true,"group_participation_freeze":{"version":3,"first":{"request":"retained"}}}', '{}','{"Hash":"current-hash"}')`,
		oldDecision, currentDecision)
	write(`INSERT INTO intent_decision_steps(decision_id,step_index,phase,detail)
 VALUES($1,1,'final','{"RequestOpen":true,"WaitTimeMS":500,"RequestID":"obsolete","ControlTask":"retain"}')`, oldDecision)
	write(`INSERT INTO intent_decision_runs(id,bot_id,conversation_id,job_id,claim_token,state,decision_id,started_at,finished_at,recovery_decision)
 SELECT gen_random_uuid(),$1,m.conversation_id,j.id,gen_random_uuid(),'completed',$2,now(),now(),
 '{"Decision":"defer","ReasonCode":"collect_fragments","WaitFinish":{"RequestID":"obsolete"},
 "Steps":[{"Detail":{"WaitTimeMS":500,"ControlTask":"retain"}}],"Snapshot":{"Input":{"Request":{"ID":"obsolete"}},
 "Classification":{"ContinuationRepair":{"Model":"obsolete"}},"Prompt":{"WaitPrompt":"obsolete","Hash":"keep"}}}'
 FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id WHERE j.id=$3`, bot, oldDecision, retiredJob)
	write(`INSERT INTO intent_run_events(run_id,bot_id,position,sequence,kind,data,created_at)
 SELECT id,$1,1,1,'end','{"Decision":"defer","ReasonCode":"collect_fragments","WaitTimeMS":500}',now()
 FROM intent_decision_runs WHERE decision_id=$2`, bot, oldDecision)
	write(`INSERT INTO intent_replay_evaluations(decision_id,bot_id,mode,before_run,after_run,reproduction)
 VALUES($1,$2,'model','{"Summary":{"Decision":"defer","ReasonCode":"collect_fragments"},"Nodes":[{"Detail":{"WaitTimeMS":500,"ControlTask":"retain"}}]}',
 '{"Summary":{"Decision":"reply"},"Delivery":{"Items":[{"PlatformMessageID":53}]},"Replay":{"Status":"completed","ExternalRequests":2}}',
 '{"FullyReproduced":true,"Reasons":["fixture_explanation"]}')`, oldDecision, bot)
	var audit string
	if err := pool.QueryRow(ctx, `INSERT INTO ai_audit_runs(id,job_id,operation_id,bot_id,conversation_id)
 SELECT gen_random_uuid(),j.id,'retired-fixture:'||j.id,$1,m.conversation_id
 FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id WHERE j.id=$2 RETURNING id`, bot, retiredJob).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	write(`INSERT INTO ai_audit_events(id,run_id,operation_id,sequence,stage,input,output)
 VALUES(gen_random_uuid(),$1,'intent.decision',1,'intent.decision','{"ReviewPrompt":"obsolete","job_id":91}',
 '{"decision":{"Decision":"defer","ReasonCode":"collect_fragments","ContinuationRepair":{"Model":"obsolete"}}}'),
 (gen_random_uuid(),$1,'intent.reply_input',2,'intent.reply_input','{"job_id":91,"member_job_id":92}','{"status":"keep"}')`, audit)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DELETE FROM ai_audit_events WHERE run_id=$1", audit)
		_, _ = pool.Exec(context.Background(), "DELETE FROM ai_audit_runs WHERE id=$1", audit)
		_, _ = pool.Exec(context.Background(), "DELETE FROM admin_audit_logs WHERE actor=$1", audit)
	})
	write(`INSERT INTO admin_audit_logs(actor,action,resource,"before","after")
 VALUES($1,'PATCH','system_settings','{"ContinuationAdjudication":{"Model":"obsolete"},"Role":{"BotName":"keep"},
 "Intent":{"ContinuationThreshold":0.6,"AddressedOtherMax":0.4,"TopicContinuationEnabled":true}}',
 '{"Settings":{"ContinuationAdjudication":{"Model":"obsolete"},"Intent":{"Enabled":true,"InterjectionThreshold":0.8}},
 "Sections":{"Intent":{"ContinuationThreshold":0.8,"TopicIdleSeconds":300}}}')`, audit)
	var previousSettings []byte
	err := pool.QueryRow(ctx, "SELECT payload FROM system_settings WHERE id=1").Scan(&previousSettings)
	if err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	write(`INSERT INTO system_settings(id,payload) VALUES(1,'{"ContinuationAdjudication":{"Model":"obsolete"},
 "Models":{"Defaults":{"intent":"keep"}},"Intent":{"InterjectionThreshold":0.6,"Enabled":true},
 "Extraction":{"MaxWaitMS":1000}}')
 ON CONFLICT(id) DO UPDATE SET payload=system_settings.payload || excluded.payload`)
	t.Cleanup(func() {
		if previousSettings == nil {
			_, _ = pool.Exec(context.Background(), "DELETE FROM system_settings WHERE id=1")
		} else {
			_, _ = pool.Exec(context.Background(), "UPDATE system_settings SET payload=$1 WHERE id=1", previousSettings)
		}
	})
	return func() {
		t.Helper()
		for _, check := range []struct {
			name, query string
			arg         any
		}{
			{"legacy snapshot", `SELECT missing_fields ? 'retired_intent_policy'
  AND NOT(input ?| ARRAY['Request','ReviewAddresseeBeforeSend']) AND input#>'{Engine,Wait}' IS NULL
  AND input#>'{Engine,Thresholds}'='{"Retained":17}'
  AND input#>'{group_participation_freeze,review}' IS NULL AND input#>'{group_participation_freeze,first,request}' IS NULL
  AND input#>'{group_participation_freeze,first,rendered_prompt}' IS NULL
  AND input#>>'{group_participation_freeze,first,model_fingerprint}'='digest'
  AND input#>'{group_participation_freeze,messages}' @> '[{"RowID":91}]'
  AND NOT(semantic ? 'ContinuationRepair') AND semantic#>'{group_participation,initial_relation}' IS NULL
  AND semantic#>>'{group_participation,relation}'='directed_to_nagi'
  AND semantic#>'{group_participation,evidence_message_ids}'='[17]' AND semantic#>>'{group_participation,bound_reply_message_id}'='23'
  AND NOT(prompt ? 'ReviewPrompt') AND prompt->>'Hash'='primary-hash' FROM intent_decision_snapshots WHERE decision_id=$1`, oldDecision},
			{"current snapshot", `SELECT NOT(missing_fields ? 'retired_intent_policy')
  AND NOT(input ? 'ReviewAddresseeBeforeSend')
  AND input#>>'{group_participation_freeze,first,request}'='retained'
  AND prompt->>'Hash'='current-hash' FROM intent_decision_snapshots WHERE decision_id=$1`, currentDecision},
			{"pending recipient protection", `SELECT reply_input_state @> '{"provisional_recipient":true}' AND status='pending' FROM message_jobs WHERE id=$1`, currentJob},
			{"retired recipient protection", `SELECT NOT(reply_input_state ? 'provisional_recipient') AND status='cancelled' FROM message_jobs WHERE id=$1`, retiredJob},
			{"decision steps", `SELECT detail='{"ControlTask":"retain"}' FROM intent_decision_steps WHERE decision_id=$1`, oldDecision},
			{"recovery", `SELECT recovery_decision @> '{"Decision":"defer","ReasonCode":"collect_fragments","RetiredIntentWait":true}'
  AND NOT(recovery_decision ? 'WaitFinish') AND recovery_decision#>'{Snapshot,Input,Request}' IS NULL
  AND recovery_decision#>'{Snapshot,Classification,ContinuationRepair}' IS NULL
  AND recovery_decision#>'{Snapshot,Prompt,WaitPrompt}' IS NULL
  AND recovery_decision#>'{Steps,0,Detail}'='{"ControlTask":"retain"}'
  FROM intent_decision_runs WHERE decision_id=$1`, oldDecision},
			{"live event", `SELECT e.data='{"Decision":"defer","ReasonCode":"collect_fragments"}'
  FROM intent_run_events e JOIN intent_decision_runs r ON r.id=e.run_id WHERE r.decision_id=$1`, oldDecision},
			{"evaluation", `SELECT before_run#>>'{Summary,Decision}'='defer'
  AND before_run#>'{Nodes,0,Detail}'='{"ControlTask":"retain"}' AND after_run#>>'{Summary,Decision}'='reply'
  AND after_run#>>'{Delivery,Items,0,PlatformMessageID}'='53'
  AND after_run#>>'{Replay,Status}'='not_comparable' AND after_run#>>'{Replay,ExternalRequests}'='2'
  AND after_run#>>'{Replay,ReasonCode}'='retired_intent_policy'
  AND reproduction @> '{"FullyReproduced":false,"Reasons":["fixture_explanation","retired_intent_policy"]}'
  FROM intent_replay_evaluations WHERE decision_id=$1`, oldDecision},
			{"decision audit", `SELECT input='{"job_id":91}' AND output#>'{decision}'='{"Decision":"defer","ReasonCode":"collect_fragments"}'
  FROM ai_audit_events WHERE run_id=$1 AND stage='intent.decision'`, audit},
			{"reply input audit", `SELECT input->>'member_job_id'='92' AND output='{"status":"keep"}'
  FROM ai_audit_events WHERE run_id=$1 AND stage='intent.reply_input'`, audit},
			{"settings audit", `SELECT "before"='{"Role":{"BotName":"keep"},"Intent":{"TopicContinuationEnabled":true}}'
  AND "after"='{"Settings":{"Intent":{"Enabled":true}},"Sections":{"Intent":{"TopicIdleSeconds":300}}}'
  FROM admin_audit_logs WHERE actor=$1`, audit},
			{"model configuration", `SELECT NOT(payload ? 'ContinuationAdjudication') AND payload#>>'{Models,Defaults,intent}'='keep'
  AND payload->'Intent'='{"Enabled":true}' AND payload#>>'{Extraction,MaxWaitMS}'='1000'
  FROM system_settings WHERE id=$1`, 1},
		} {
			var correct bool
			if err := pool.QueryRow(ctx, check.query, check.arg).Scan(&correct); err != nil || !correct {
				t.Errorf("%s: preserved and removed fields differ from expected: %v", check.name, err)
			}
		}
	}
}
