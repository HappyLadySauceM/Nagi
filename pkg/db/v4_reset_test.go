//go:build integration

package db_test

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/infrastructure"
	intentdomain "github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	intent "github.com/HappyLadySauceM/Nagi/internal/intent/infrastructure"
	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	memorydomain "github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/infrastructure"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"github.com/HappyLadySauceM/Nagi/pkg/db/migrations"
	"github.com/google/uuid"
)

func TestV4ResetRetainsDeliveryAndRebuildsAuthorizedHistory(t *testing.T) {
	const version = "20261214190000_v4_reset_derived_state"
	migration := fstest.MapFS{}
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the historical boundary before later migrations can depend on its tables.
	// 按历史版本边界重放，避免后续迁移创建的表依赖影响测试。
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || name < version {
			continue
		}
		data, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		migration[name] = &fstest.MapFile{Data: data}
	}
	pool := dbtest.Open(t)
	ctx := t.Context()
	if err := db.Down(ctx, pool, migration); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Migrate(context.Background(), pool, migration); err != nil {
			t.Error(err)
		}
	})

	bot := time.Now().UnixNano()
	room, fact, proposal, oldSend := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	var currentEpoch, oldEpoch int64
	scan := func(dst any, query string, args ...any) {
		t.Helper()
		if err := pool.QueryRow(ctx, query, args...).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	assert := func(query string, args ...any) {
		t.Helper()
		var passed bool
		scan(&passed, query, args...)
		if !passed {
			t.Errorf("unexpected migration state: %s", query)
		}
	}
	t.Cleanup(func() {
		for _, stmt := range []struct {
			query string
			arg   any
		}{
			{"DELETE FROM memory_consent_events WHERE bot_id=$1", bot},
			{"DELETE FROM memory_consent_grants WHERE bot_id=$1", bot},
			{"DELETE FROM memory_consent_proposals WHERE bot_id=$1", bot},
			{"DELETE FROM memory_events WHERE bot_id=$1", bot},
			{"DELETE FROM memory_maintenance_runs WHERE bot_id=$1", bot},
			{"DELETE FROM personal_profile_observations WHERE bot_id=$1", bot},
			{"DELETE FROM memories WHERE bot_id=$1", bot},
			{"DELETE FROM ai_audit_runs WHERE bot_id=$1", bot},
			{"DELETE FROM admin_audit_logs WHERE actor=$1", room},
			{"DELETE FROM group_source_recalls WHERE bot_id=$1", bot},
			{"DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)", bot},
			{"DELETE FROM messages WHERE bot_id=$1", bot},
			{"DELETE FROM conversations WHERE bot_id=$1", bot},
			{"DELETE FROM scope_policies WHERE bot_id=$1", bot},
			{"DELETE FROM scope_memory_authorization_events WHERE bot_id=$1", bot},
			{"DELETE FROM bot_accounts WHERE bot_id=$1", bot},
		} {
			if _, err := pool.Exec(context.Background(), stmt.query, stmt.arg); err != nil {
				t.Error(err)
			}
		}
	})
	exec("INSERT INTO bot_accounts(bot_id) VALUES($1)", bot)
	exec("INSERT INTO conversations(id,bot_id,kind,target_id) VALUES($1,$2,'group',41)", room, bot)
	scan(&oldEpoch, "INSERT INTO scope_memory_authorization_events(bot_id,scope_type,scope_id,event_kind,authorized) VALUES($1,'group',41,'created',true) RETURNING id", bot)
	scan(&currentEpoch, "INSERT INTO scope_memory_authorization_events(bot_id,scope_type,scope_id,event_kind,authorized) VALUES($1,'group',41,'updated',true) RETURNING id", bot)
	exec(`INSERT INTO scope_policies(bot_id,scope_type,scope_id,enabled,store_messages,allow_memory_write,allow_history_read,reply_mode,memory_authorization_event_id)
		VALUES($1,'group',41,true,true,true,true,'intent_based',$2)`, bot, currentEpoch)
	var source, forgotten, recalled, stale, job, successfulJob, reply int64
	storeMessage := func(platform, epoch int64, date time.Time) int64 {
		t.Helper()
		var message int64
		scan(&message, `INSERT INTO messages(conversation_id,bot_id,direction,sender_id,platform_message_id,text_content,memory_authorization_event_id,created_at)
			VALUES($1,$2,'incoming',42,$3,'fixture',$4,$5) RETURNING id`, room, bot, platform, epoch, date)
		return message
	}
	old := time.Now().Add(-time.Minute)
	source = storeMessage(101, currentEpoch, old)
	forgotten = storeMessage(102, currentEpoch, old)
	recalled = storeMessage(103, currentEpoch, old)
	stale = storeMessage(104, oldEpoch, old)
	exec("INSERT INTO group_source_recalls(bot_id,group_id,platform_message_id,sender_id,operator_id) VALUES($1,41,103,42,42)", bot)
	exec("INSERT INTO forgotten_memory_origins(id,memory_id,message_id) VALUES(gen_random_uuid(),$1,$2)", fact, forgotten)
	exec("INSERT INTO memories(memory_id,bot_id,visibility,content,origin,source_message_id) VALUES($1,$2,'bot_shared','manual fact','manual',$3)", fact, bot, source)
	var deletedFact, groupFingerprint, profileFingerprint string
	scan(&deletedFact, `INSERT INTO memories(memory_id,bot_id,visibility,owner_key,content,subject_type,subject_id,status,source_message_id)
		VALUES(gen_random_uuid(),$1,'group','41','deleted fact','group','41','deleted',$2) RETURNING memory_id::text`, bot, stale)
	scan(&groupFingerprint, `SELECT encode(sha256(convert_to(jsonb_build_array($1::bigint::text,'41','group','41','deleted fact')::text,'UTF8')),'hex')`, bot)
	scan(&profileFingerprint, `SELECT encode(sha256(convert_to(jsonb_build_array($1::bigint::text,'42','address','forgotten',$2::text)::text,'UTF8')),'hex')`, bot, room)
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM forgotten_memories WHERE fingerprint IN ($1,$2)", groupFingerprint, profileFingerprint); err != nil {
			t.Error(err)
		}
	})
	exec(`INSERT INTO personal_profile_observations(bot_id,user_id,source_message_id,authorization_event_id,predicate,value,portable,explicit,forget,created_at)
		VALUES($1,42,$2,$3,'address','fixture',false,true,false,now()),
			($1,42,$4,$3,'address','forgotten',false,true,true,now())`, bot, source, currentEpoch, recalled)
	exec(`INSERT INTO memory_extraction_jobs(id,bot_id,conversation_id,scope_type,scope_id,message_id,authorization_event_id,status)
		VALUES(gen_random_uuid(),$1,$2,'group',41,$3,$4,'done')`, bot, room, source, currentEpoch)
	exec(`WITH run AS (
		INSERT INTO memory_maintenance_runs(id,kind,bot_id,group_id)
			VALUES(gen_random_uuid(),'scope',$1,41) RETURNING id
	), job AS (
		INSERT INTO memory_maintenance_jobs(id,run_id,bot_id,scope_kind,scope_id,trigger_kind,status)
			SELECT gen_random_uuid(),id,$1,'group',41,'fixture','succeeded' FROM run RETURNING id
	) INSERT INTO memory_events(id,job_id,bot_id,memory_id,operation)
		SELECT gen_random_uuid(),id,$1,$2,'DELETE' FROM job`, bot, fact)
	exec(`INSERT INTO memory_consent_proposals(id,bot_id,memory_id,fact_version,subject_id,source_conversation_id,source_group_id,
		target_groups,display_digest,idempotency_key,status,expires_at,source_message_id)
		VALUES($1,$2,$3,1,42,$4,41,'[43]','digest','fixture','confirmed',now()+interval '5 minutes',$5)`, proposal, bot, fact, room, source)
	exec(`INSERT INTO memory_consent_grants(bot_id,memory_id,fact_version,subject_id,target_group_id,confirmed_at,proposal_id)
		VALUES($1,$2,1,42,43,now(),$3)`, bot, fact, proposal)
	exec(`INSERT INTO memory_consent_events(bot_id,conversation_id,platform_message_id,outcome,proposal_id)
		VALUES($1,$2,201,'confirmed',$3)`, bot, room, proposal)
	exec(`INSERT INTO admin_audit_logs(actor,action,resource) VALUES($1,'PATCH','fixture')`, room)
	scan(&job, `INSERT INTO message_jobs(incoming_message_id,status,attempts,claim_token,lease_expires_at,reply_input_state,delivery_continuation)
		VALUES($1,'processing',3,gen_random_uuid(),now()-interval '1 minute','{"stale":true}',true) RETURNING id`, source)
	scan(&successfulJob, `INSERT INTO message_jobs(incoming_message_id,status,attempts,traceparent,delivery_outcome,ingress_received_at)
		VALUES($1,'done',1,'fixture-trace','sent',now()) RETURNING id`, forgotten)
	exec(`INSERT INTO ai_audit_runs(id,job_id,operation_id,bot_id,conversation_id)
		VALUES(gen_random_uuid(),$1,'fixture',$2,$3)`, job, bot, room)
	exec(`WITH d AS (INSERT INTO intent_decisions(job_id,provider,model,decision,reason_code)
		VALUES($1,'systemone','fixture','reply','explicit_mention') RETURNING id)
		INSERT INTO intent_decision_snapshots(decision_id,input,semantic,prompt) SELECT id,'{}','{}','{}' FROM d`, job)
	exec(`INSERT INTO group_topic_routes(id,conversation_id,deadline) VALUES($1,$2,now()+interval '5 minutes')`, source, room)
	exec(`INSERT INTO agent_outbound_messages(id,job_id,conversation_id,bot_id,sequence,text_content,target_kind,target_id,action,status,platform_message_id,resume_digest)
		VALUES($1,$5,$3,$4,1,'reply','group',41,'send_group_msg','sent',110,'old'),
			(gen_random_uuid(),$2,$3,$4,1,'unconfirmed','group',41,'send_group_msg','sending',NULL,'old'),
			(gen_random_uuid(),$2,$3,$4,2,'preparing','group',41,'send_group_msg','prepared',NULL,'old')`, oldSend, job, room, bot, successfulJob)
	scan(&reply, `INSERT INTO messages(conversation_id,bot_id,direction,sender_id,platform_message_id,text_content,sent_status,outbound_id,created_at)
		VALUES($1,$2,'outgoing',$2,110,'reply','sent',$3,$4) RETURNING id`, room, bot, oldSend, old.Add(5*time.Second))

	applyCutover := func() {
		t.Helper()
		applied, err := db.Migrate(ctx, pool, migration)
		if err != nil || len(applied) != len(migration)/2 || len(applied) == 0 || applied[0] != 20261214190000 {
			t.Fatalf("apply cutover: versions=%v err=%v", applied, err)
		}
	}
	applyCutover()
	assert(`SELECT count(*)=5 FROM messages WHERE bot_id=$1`, bot)
	assert(`SELECT status='cancelled' AND attempts=3 AND claim_token IS NULL AND lease_expires_at IS NULL
		AND last_error_code='v4_reset' AND NOT delivery_continuation AND reply_input_state='{}' FROM message_jobs WHERE id=$1`, job)
	assert(`SELECT array_agg(status ORDER BY sequence)=ARRAY['unknown','cancelled'] AND bool_and(resume_digest IS NULL)
		FROM agent_outbound_messages WHERE job_id=$1`, job)
	assert(`SELECT status='done' AND attempts=1 AND delivery_outcome='sent' AND traceparent='fixture-trace' AND ingress_received_at IS NOT NULL
		FROM message_jobs WHERE id=$1`, successfulJob)
	assert(`SELECT status='sent' AND platform_message_id=110 FROM agent_outbound_messages WHERE id=$1`, oldSend)
	assert(`SELECT count(*)=0 FROM memories WHERE bot_id=$1`, bot)
	assert(`SELECT count(*)=0 FROM personal_profile_observations WHERE bot_id=$1`, bot)
	assert(`SELECT count(*)=0 FROM memory_extraction_jobs WHERE bot_id=$1`, bot)
	assert(`SELECT count(*)=0 FROM memory_maintenance_jobs WHERE bot_id=$1`, bot)
	assert(`SELECT count(*)=0 FROM intent_decision_snapshots s JOIN intent_decisions d ON d.id=s.decision_id WHERE d.job_id=$1`, job)
	assert(`SELECT count(*)=0 FROM group_topic_routes WHERE id=$1`, source)
	assert(`SELECT status='invalidated' AND state_version=2 FROM memory_consent_proposals WHERE id=$1`, proposal)
	assert(`SELECT revoked_at IS NOT NULL AND revocation_source='v4_reset' FROM memory_consent_grants WHERE proposal_id=$1`, proposal)
	assert(`SELECT count(*)=1 FROM memory_consent_events WHERE proposal_id=$1 AND outcome='confirmed'`, proposal)
	assert(`SELECT count(*)=1 FROM scope_policies WHERE bot_id=$1 AND enabled AND memory_authorization_event_id=$2`, bot, currentEpoch)
	assert(`SELECT count(*)=1 FROM forgotten_memory_origins WHERE message_id=$1`, forgotten)
	assert(`SELECT count(*)=1 FROM forgotten_memory_origins WHERE memory_id=$1 AND message_id=$2`, deletedFact, stale)
	assert(`SELECT count(*)=2 AND bool_and(permanent) FROM forgotten_memories WHERE fingerprint IN ($1,$2)`, groupFingerprint, profileFingerprint)
	assert(`SELECT count(*)=1 FROM group_source_recalls WHERE bot_id=$1 AND platform_message_id=103`, bot)
	assert(`SELECT count(*)=1 FROM memory_events WHERE bot_id=$1 AND job_id IS NULL AND operation='DELETE'`, bot)
	assert(`SELECT count(*)=1 FROM ai_audit_runs WHERE job_id=$1`, job)
	assert(`SELECT count(*)=1 FROM admin_audit_logs WHERE actor=$1`, room)

	scopePolicies, err := scopeinfra.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	conversations, err := conversation.NewRepo(pool, conversation.WithMemoryAuthorizationStamper(scopePolicies))
	if err != nil {
		t.Fatal(err)
	}
	if err := conversations.RecoverStaleJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if err := conversations.ReconcileOutgoing(ctx); err != nil {
		t.Fatal(err)
	}
	decisions, err := intent.NewDecisionsRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := decisions.RecoverInteractions(ctx); err != nil {
		t.Fatal(err)
	}
	assert(`SELECT count(*)=0 FROM intent_interactions WHERE conversation_id=$1`, room)
	assert(`SELECT count(*)=1 FROM messages WHERE bot_id=$1 AND direction='outgoing' AND id=$2`, bot, reply)
	assert(`SELECT status='cancelled' AND last_error_code='v4_reset' FROM message_jobs WHERE id=$1`, job)

	ingested, err := conversations.Ingest(ctx, conversationdomain.IngestInput{
		BotID: bot, Kind: conversationdomain.KindGroup, TargetID: 41, PlatformMessageID: 105,
		SenderID: 42, Text: "fresh request", DirectText: true,
	})
	if err != nil || ingested.JobID == 0 {
		t.Fatalf("fresh ingress: result=%+v err=%v", ingested, err)
	}
	fresh := ingested.MessageID
	claimed, err := conversations.ClaimReadyJobs(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	freshClaim := false
	for _, task := range claimed {
		if task.ID == ingested.JobID {
			freshClaim = true
		}
		if task.ID == job || task.ID == successfulJob {
			t.Errorf("old task %d was claimed again", task.ID)
		}
	}
	if !freshClaim {
		t.Fatal("newly ingested job was not claimable")
	}
	focus, err := decisions.ConfirmedFocusCandidates(ctx, intentdomain.Task{
		BotID: bot, TargetID: 41, ConversationID: room, Message: intentdomain.Message{RowID: fresh, SenderID: 42},
	})
	if err != nil || len(focus) != 0 {
		t.Fatalf("restored old focus: %v, %v", focus, err)
	}
	repo, err := memory.NewRepo(pool)
	if err != nil {
		t.Fatal(err)
	}
	scope := memorydomain.ExtractionScope{BotID: bot, ConversationID: room, ScopeType: "group", ScopeID: 41, AuthorizationEventID: currentEpoch}
	messages, err := repo.ListUnregisteredMessages(ctx, bot, room, currentEpoch, 10)
	if err != nil || len(messages) != 2 || messages[0].ID != fresh || messages[1].ID != source {
		t.Fatalf("eligible messages=%v err=%v (excluded sources=%d/%d/%d)", messages, err, forgotten, recalled, stale)
	}
	if n, err := repo.CreateExtractionJobs(ctx, scope, messages, 0); err != nil || n != 2 {
		t.Fatalf("create extraction jobs: count=%d err=%v", n, err)
	}
	if n, err := repo.CreateExtractionJobs(ctx, scope, messages, 0); err != nil || n != 0 {
		t.Fatalf("double registration: count=%d err=%v", n, err)
	}
	for _, expected := range []int64{fresh, source} {
		batch, ok, err := repo.ClaimReadyExtractionBatch(ctx, memorydomain.ExtractionClaimOptions{MaxMessages: 5, MaxRunes: 1000, Lease: time.Minute})
		if err != nil || !ok || len(batch.Messages) != 1 || batch.Messages[0].ID != expected {
			t.Fatalf("claim %d: messages=%v found=%v err=%v", expected, batch.Messages, ok, err)
		}
		if err := repo.ValidateExtractionBatch(ctx, batch); err != nil {
			t.Fatal(err)
		}
		if expected == source {
			exec("UPDATE scope_policies SET allow_memory_write=false WHERE bot_id=$1", bot)
			if err := repo.ValidateExtractionBatch(ctx, batch); !errors.Is(err, memoryapp.ErrExtractionAuthorizationChanged) {
				t.Fatalf("validate revoked history batch: %v", err)
			}
			if err := repo.CancelExtractionBatch(ctx, batch, "authorization_changed"); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if _, err := repo.FinalizeExtractionBatch(ctx, batch, nil); err != nil {
			t.Fatal(err)
		}
	}
	if applied, err := db.Migrate(ctx, pool, migrations.FS); err != nil || len(applied) != 0 {
		t.Fatalf("second startup: applied=%v err=%v", applied, err)
	}
	assert(`SELECT count(*)=2 AND count(*) FILTER (WHERE status='done')=1 AND count(*) FILTER (WHERE status='cancelled' AND last_error_code='authorization_changed')=1 FROM memory_extraction_jobs WHERE bot_id=$1`, bot)
	if err := db.Down(ctx, pool, migration); err != nil {
		t.Fatal(err)
	}
	assert(`SELECT count(*)=0 FROM memories WHERE bot_id=$1`, bot)
	applyCutover()
	assert(`SELECT count(*)=6 FROM messages WHERE bot_id=$1`, bot)
	assert(`SELECT count(*)=0 FROM memory_extraction_jobs WHERE bot_id=$1`, bot)
	assert(`SELECT state_version=2 FROM memory_consent_grants WHERE proposal_id=$1`, proposal)
}
