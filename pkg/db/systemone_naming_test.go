//go:build integration

package db_test

import (
	"context"
	"errors"
	"io/fs"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"github.com/HappyLadySauceM/Nagi/pkg/db/migrations"
)

func TestSystemOneNamingMigrationRoundTrip(t *testing.T) {
	const version = "20261214090000_systemone_naming"
	migration := fstest.MapFS{}
	for _, suffix := range []string{".up.sql", ".down.sql"} {
		name := version + suffix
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
	actor := strconv.FormatInt(bot, 10)
	auditID, decisionID := seedSystemOneMigration(t, pool, bot, actor)
	verify := func(t *testing.T, provider, reason, rejected string) {
		t.Helper()
		for _, check := range []struct {
			name  string
			query string
			args  []any
		}{
			{"settings and grants", `SELECT payload#>>'{Intent,Provider}'=$1 AND payload#>>'{Intent,Model}'='jev-latest'
 AND payload#>'{Models,Profiles,0}'=jsonb_build_object('Protocol',$1::text,'ID','jev','Model','jev',
 'BaseURL','https://example.invalid/jev','Secret','fixture-jev','Version',3,'VerifiedVersion',3)
 AND payload#>'{Models,Profiles,1}'='{"Protocol":"openai","Model":"jev"}'
 AND payload#>'{Models,Defaults}'='{"intent":"jev"}'
 AND payload->'intent_memory_grants'='[{"destination":"frozen-digest","generation":7}]'
 FROM system_settings WHERE id=1`, []any{provider}},
			{"settings audit", `SELECT "before"='{"Intent":{"Provider":"openai"}}'
 AND "after"=jsonb_build_object('Settings',jsonb_build_object('Intent',jsonb_build_object(
 'Provider',$1::text,'Model','jev')),'Note','jev')
 FROM admin_audit_logs WHERE actor=$2`, []any{provider, actor}},
			{"published prompt", `SELECT provider=$1 AND status='published' AND source='langfuse'
 AND source_ref='langfuse-verified:jev@1' AND hash='prompt-hash' AND note='jev'
 AND content=jsonb_build_object('Provider',$1::text,'SystemOne','{"Questions":{"choice":{"Instructions":"jev"}}}'::jsonb)
 FROM intent_prompt_versions WHERE bot_id=$2 AND version=1`, []any{provider, bot}},
			{"openai prompt", `SELECT provider='openai' AND content='{"Provider":"openai","OpenAI":{"SystemPrompt":"jev"}}'
 FROM intent_prompt_versions WHERE bot_id=$1 AND version=2`, []any{bot}},
			{"decision", `SELECT provider=$1 AND reason_code=$2 AND model='jev' AND decision='silent'
 FROM intent_decisions WHERE id=$3`, []any{provider, reason, decisionID}},
			{"decision step", `SELECT reason_code=$2 AND detail=jsonb_build_object('Provider',$1::text,'Model','jev')
 AND evidence='[{"Text":"jev_unavailable","Provider":"jev"}]'
 FROM intent_decision_steps WHERE decision_id=$3`, []any{provider, reason, decisionID}},
			{"frozen request and prompt", `SELECT input#>>'{group_participation_freeze,first,Protocol}'=$1
 AND (input#>'{group_participation_freeze,first}') - 'Protocol'::text =
 '{"Model":"jev","model_fingerprint":"frozen-digest","rendered_prompt":"jev","request":"jev","response":"jev","response_hash":"raw-response-hash"}'::jsonb
 AND input#>'{Task,Message}'='{"Text":"jev","Provider":"jev"}'
 AND prompt#>>'{Provider}'=$1 AND prompt#>>'{Layers,0,Content,Provider}'=$1
 AND prompt#>>'{Layers,0,Content,SystemOne,Template}'='jev' AND prompt->>'Hash'='prompt-hash'
 AND semantic->>'FailureCode'=$2 AND semantic#>>'{BackgroundEvidence,Destination}'='frozen-digest'
 FROM intent_decision_snapshots WHERE decision_id=$3`, []any{provider, reason, decisionID}},
			{"recovery", `SELECT recovery_decision->>'Provider'=$1 AND recovery_decision->>'ReasonCode'=$2
 AND recovery_decision#>>'{Steps,0,Detail,Provider}'=$1 AND recovery_decision#>>'{Steps,0,ReasonCode}'=$2
 AND recovery_decision#>>'{Snapshot,Input,group_participation_freeze,first,Protocol}'=$1
 AND recovery_decision#>>'{Snapshot,Prompt,Provider}'=$1 AND recovery_decision#>>'{Snapshot,Prompt,Hash}'='prompt-hash'
 FROM intent_decision_runs WHERE decision_id=$3`, []any{provider, reason, decisionID}},
			{"live event", `SELECT e.data=jsonb_build_object('ReasonCode',$1::text,'Decision','silent')
 FROM intent_run_events e JOIN intent_decision_runs r ON r.id=e.run_id WHERE r.decision_id=$2`, []any{reason, decisionID}},
			{"saved replay", `SELECT before_run->>'Provider'=$1 AND before_run#>>'{Summary,ReasonCode}'=$2
 AND before_run#>>'{Nodes,0,Detail,Provider}'=$1 AND before_run#>>'{Nodes,0,ReasonCode}'=$2
 AND before_run#>'{Nodes,0,Evidence}'='[{"Text":"jev"}]' AND before_run#>>'{Prompt,Content,Provider}'=$1
 AND after_run->>'Provider'='openai' AND after_run#>>'{Summary,ReasonCode}'=$2
 AND after_run#>>'{Replay,ReasonCode}'=$2 AND after_run#>>'{Delivery,Items,0,Text}'='jev_unavailable'
 AND parameters->>'Provider'=$1 AND parameters->>'Model'='jev' AND parameters->>'DestinationFingerprint'='frozen-digest'
 FROM intent_replay_evaluations WHERE decision_id=$3`, []any{provider, reason, decisionID}},
			{"decision audit", `SELECT input#>>'{config,provider}'=$1 AND input#>>'{config,model}'='jev'
 AND output#>>'{decision,Provider}'=$1 AND output#>>'{decision,ReasonCode}'=$2
 AND output#>'{decision,SystemOneWire}'='{"Provider":"jev","ReasonCode":"jev_unavailable"}'
 FROM ai_audit_events WHERE run_id=$3 AND stage='intent.decision'`, []any{provider, reason, auditID}},
		} {
			var matches bool
			if err := pool.QueryRow(ctx, check.query, check.args...).Scan(&matches); err != nil || !matches {
				t.Errorf("%s: metadata or preserved evidence differs, matched=%t, err=%v", check.name, matches, err)
			}
		}
		_, err := pool.Exec(ctx, "UPDATE intent_prompt_versions SET provider=$1 WHERE bot_id=$2 AND version=1", rejected, bot)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.ConstraintName != "intent_prompt_versions_provider_check" {
			t.Fatalf("prompt provider constraint did not reject %q: %v", rejected, err)
		}
	}

	for _, phase := range []struct {
		name, provider, reason, rejected string
		up                               bool
	}{
		{"up", "systemone", "systemone_unavailable", "jev", true},
		{"down", "jev", "jev_unavailable", "systemone", false},
		{"reapply", "systemone", "systemone_unavailable", "jev", true},
	} {
		t.Run(phase.name, func(t *testing.T) {
			if phase.up {
				if _, err := db.Migrate(ctx, pool, migration); err != nil {
					t.Fatal(err)
				}
				if err := db.CheckVersion(ctx, pool); err != nil {
					t.Fatal(err)
				}
			} else if err := db.Down(ctx, pool, migration); err != nil {
				t.Fatal(err)
			}
			verify(t, phase.provider, phase.reason, phase.rejected)
		})
	}
}

func seedSystemOneMigration(t *testing.T, pool *db.Pool, bot int64, actor string) (string, int64) {
	t.Helper()
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	var auditID, previousSettings string
	if err := pool.QueryRow(ctx, "SELECT COALESCE((SELECT payload::text FROM system_settings WHERE id=1),'')").Scan(&previousSettings); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, stmt := range []struct {
			query string
			arg   any
		}{
			{"DELETE FROM ai_audit_events WHERE run_id=NULLIF($1,'')::uuid", auditID},
			{"DELETE FROM ai_audit_runs WHERE id=NULLIF($1,'')::uuid", auditID},
			{"DELETE FROM admin_audit_logs WHERE actor=$1", actor},
			{"DELETE FROM intent_prompt_versions WHERE bot_id=$1", bot},
			{"DELETE FROM message_jobs WHERE incoming_message_id IN (SELECT id FROM messages WHERE bot_id=$1)", bot},
			{"DELETE FROM messages WHERE bot_id=$1", bot},
			{"DELETE FROM conversations WHERE bot_id=$1", bot},
			{"DELETE FROM bot_accounts WHERE bot_id=$1", bot},
		} {
			if _, err := pool.Exec(context.Background(), stmt.query, stmt.arg); err != nil {
				t.Error(err)
			}
		}
		if previousSettings == "" {
			if _, err := pool.Exec(context.Background(), "DELETE FROM system_settings WHERE id=1"); err != nil {
				t.Error(err)
			}
		} else if _, err := pool.Exec(context.Background(), "UPDATE system_settings SET payload=$1 WHERE id=1", previousSettings); err != nil {
			t.Error(err)
		}
	})
	exec(`INSERT INTO system_settings(id,payload) VALUES(1,'{"Intent":{"Provider":"jev","Model":"jev-latest"},
 "Models":{"Profiles":[{"Protocol":"jev","ID":"jev","Model":"jev","BaseURL":"https://example.invalid/jev",
 "Secret":"fixture-jev","Version":3,"VerifiedVersion":3},{"Protocol":"openai","Model":"jev"}],"Defaults":{"intent":"jev"}},
 "intent_memory_grants":[{"destination":"frozen-digest","generation":7}]}')
 ON CONFLICT(id) DO UPDATE SET payload=excluded.payload`)
	exec(`INSERT INTO admin_audit_logs(actor,action,resource,"before","after")
 VALUES($1,'PATCH','system_settings','{"Intent":{"Provider":"openai"}}',
 '{"Settings":{"Intent":{"Provider":"jev","Model":"jev"}},"Note":"jev"}')`, actor)
	exec(`INSERT INTO intent_prompt_versions(prompt_id,name,provider,bot_id,version,status,source,source_ref,hash,note,content)
 VALUES('intent.participation','fixture','jev',$1,1,'published','langfuse','langfuse-verified:jev@1','prompt-hash','jev',
 '{"Provider":"jev","SystemOne":{"Questions":{"choice":{"Instructions":"jev"}}}}'),
 ('intent.participation','fixture-openai','openai',$1,2,'published','local','','','',
 '{"Provider":"openai","OpenAI":{"SystemPrompt":"jev"}}')`, bot)

	exec("INSERT INTO bot_accounts(bot_id) VALUES($1)", bot)
	var decisionID int64
	if err := pool.QueryRow(ctx, `WITH room AS (
 INSERT INTO conversations(id,bot_id,kind,target_id) VALUES(gen_random_uuid(),$1,'group',1) RETURNING id
 ), inbound AS (
 INSERT INTO messages(conversation_id,bot_id,direction,sender_id,platform_message_id)
 SELECT id,$1,'incoming',2,3 FROM room RETURNING id
 ), job AS (
 INSERT INTO message_jobs(incoming_message_id,next_run_at) SELECT id,now() FROM inbound RETURNING id
 ) INSERT INTO intent_decisions(job_id,provider,model,decision,reason_code)
 SELECT id,'jev','jev','silent','jev_unavailable' FROM job RETURNING id`, bot).Scan(&decisionID); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO intent_decision_steps(decision_id,step_index,phase,reason_code,detail,evidence)
 VALUES($1,0,'classify','jev_unavailable','{"Provider":"jev","Model":"jev"}','[{"Text":"jev_unavailable","Provider":"jev"}]')`, decisionID)
	exec(`INSERT INTO intent_decision_snapshots(decision_id,input,semantic,prompt)
 VALUES($1,'{"group_participation_freeze":{"first":{"Protocol":"jev","Model":"jev","model_fingerprint":"frozen-digest",
 "rendered_prompt":"jev","request":"jev","response":"jev","response_hash":"raw-response-hash"}},
 "Task":{"Message":{"Text":"jev","Provider":"jev"}}}',
 '{"FailureCode":"jev_unavailable","BackgroundEvidence":{"Destination":"frozen-digest"}}',
 '{"Provider":"jev","Hash":"prompt-hash","Layers":[{"Content":{"Provider":"jev","SystemOne":{"Template":"jev"}}}]}')`, decisionID)
	exec(`WITH run AS (
 INSERT INTO intent_decision_runs(id,bot_id,conversation_id,job_id,claim_token,state,decision_id,started_at,recovery_decision)
 SELECT gen_random_uuid(),$1,m.conversation_id,j.id,gen_random_uuid(),'completed',d.id,now(),
 jsonb_build_object('Provider','jev','ReasonCode','jev_unavailable',
 'Steps','[{"ReasonCode":"jev_unavailable","Detail":{"Provider":"jev"}}]'::jsonb,
 'Snapshot',jsonb_build_object('Input',s.input,'Classification',s.semantic,'Prompt',s.prompt))
 FROM intent_decisions d JOIN message_jobs j ON j.id=d.job_id JOIN messages m ON m.id=j.incoming_message_id
 JOIN intent_decision_snapshots s ON s.decision_id=d.id WHERE d.id=$2 RETURNING id
 ) INSERT INTO intent_run_events(run_id,bot_id,position,sequence,kind,data,created_at)
 SELECT id,$1,1,1,'end','{"ReasonCode":"jev_unavailable","Decision":"silent"}',now() FROM run`, bot, decisionID)
	exec(`INSERT INTO intent_replay_evaluations(decision_id,bot_id,mode,before_run,after_run,parameters)
 VALUES($1,$2,'model','{"Provider":"jev","Summary":{"ReasonCode":"jev_unavailable"},
 "Nodes":[{"ReasonCode":"jev_unavailable","Detail":{"Provider":"jev"},"Evidence":[{"Text":"jev"}]}],
 "Prompt":{"Content":{"Provider":"jev"}}}',
 '{"Provider":"openai","Summary":{"ReasonCode":"jev_unavailable"},"Replay":{"ReasonCode":"jev_unavailable"},
 "Delivery":{"Items":[{"Text":"jev_unavailable"}]}}',
 '{"Provider":"jev","Model":"jev","DestinationFingerprint":"frozen-digest"}')`, decisionID, bot)
	if err := pool.QueryRow(ctx, `INSERT INTO ai_audit_runs(id,job_id,operation_id,bot_id,conversation_id)
 SELECT gen_random_uuid(),j.id,'systemone-migration:'||j.id,$1,m.conversation_id
 FROM intent_decisions d JOIN message_jobs j ON j.id=d.job_id JOIN messages m ON m.id=j.incoming_message_id
 WHERE d.id=$2 RETURNING id`, bot, decisionID).Scan(&auditID); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO ai_audit_events(id,run_id,operation_id,sequence,stage,input,output)
 VALUES(gen_random_uuid(),$1,'intent.decision',1,'intent.decision','{"config":{"provider":"jev","model":"jev"}}',
 '{"decision":{"Provider":"jev","ReasonCode":"jev_unavailable","SystemOneWire":{"Provider":"jev","ReasonCode":"jev_unavailable"}}}')`, auditID)
	return auditID, decisionID
}
