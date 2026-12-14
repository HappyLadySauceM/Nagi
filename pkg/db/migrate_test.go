//go:build integration

// Integration test for the migration runner, gated by NAGI_TEST_DSN.
// 迁移执行器的集成测试，以 NAGI_TEST_DSN 为门控。
package db_test

import (
	"context"
	"io/fs"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/HappyLadySauceM/Nagi/pkg/db/dbtest"
	"github.com/HappyLadySauceM/Nagi/pkg/db/migrations"
)

// TestMigrateAppliesAndReverses verifies that Migrate creates the core and
// pipeline tables, Down removes them again and re-running Migrate is idempotent.
// TestMigrateAppliesAndReverses 验证 Migrate 创建核心与流水线表、Down 再次移除、
// 重复执行 Migrate 幂等。
func TestMigrateAppliesAndReverses(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()

	// Idempotent: a second Migrate on an already-migrated database must succeed
	// and apply nothing.
	// 幂等：对已迁移数据库再次执行 Migrate 必须成功且不应用任何版本。
	if applied, err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("re-migrate should be idempotent: %v", err)
	} else if len(applied) != 0 {
		t.Fatalf("re-migrate should apply nothing, got %v", applied)
	}
	for _, table := range []string{
		"bot_accounts", "contacts", "qq_groups", "group_members", "scope_policies", "admin_audit_logs",
		"conversations", "messages", "message_jobs", "intent_decisions", "memories", "private_source_recalls",
		"memory_replacements", "memory_shared_preferences", "agent_outbound_messages", "agent_run_budgets",
		"ai_audit_runs", "ai_audit_events", "ai_audit_artifacts",
	} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT to_regclass($1) IS NOT NULL`, "public."+table,
		).Scan(&exists); err != nil {
			t.Fatalf("check table %s: %v", table, err)
		}
		if !exists {
			t.Fatalf("table %s should exist after Migrate", table)
		}
	}

	if err := db.Down(ctx, pool, migrations.FS); err != nil {
		t.Fatalf("down: %v", err)
	}
	for _, table := range []string{"messages", "conversations", "scope_policies", "bot_accounts", "private_source_recalls", "memory_shared_preferences"} {
		var exists bool
		if err := pool.QueryRow(ctx,
			`SELECT to_regclass($1) IS NOT NULL`, "public."+table,
		).Scan(&exists); err != nil {
			t.Fatalf("check table %s after down: %v", table, err)
		}
		if exists {
			t.Fatalf("table %s should not exist after Down", table)
		}
	}

	applied, err := db.Migrate(ctx, pool, migrations.FS)
	if err != nil {
		t.Fatalf("migrate again after down: %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	// Derive the expected version count from the embedded files so adding a
	// migration never requires editing this test: each version pairs one
	// up and one down file.
	// 从内嵌文件推导期望版本数，新增迁移无需修改本测试：每个版本包含一对 up/down 文件。
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	if want := len(entries) / 2; count != want {
		t.Fatalf("schema_migrations should record %d versions, got %d", want, count)
	}
	// After a full Down, the next Migrate must report every version as applied,
	// which is what the startup log relies on.
	// 完整 Down 之后的首次 Migrate 必须报告所有版本均已应用，启动日志依赖该返回值。
	if len(applied) != count {
		t.Fatalf("migrate after down should report %d applied versions, got %v", count, applied)
	}
}

func TestCheckVersionRejectsWrongRevisionAndMetadata(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	if err := db.CheckVersion(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE schema_migrations SET version=version+1 WHERE version=$1", db.RequiredVersion); err != nil {
		t.Fatal(err)
	}
	restore := func() {
		_, err := pool.Exec(ctx, "UPDATE schema_migrations SET version=$1 WHERE version=$1::bigint+1", db.RequiredVersion)
		if err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(restore)
	if err := db.CheckVersion(ctx, pool); err == nil {
		t.Fatal("unexpected migration revision accepted")
	}
	restore()
	if _, err := pool.Exec(ctx, "ALTER TABLE schema_migrations RENAME COLUMN applied_at TO wrong_column"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "ALTER TABLE schema_migrations RENAME COLUMN wrong_column TO applied_at"); err != nil {
			t.Error(err)
		}
	})
	if err := db.CheckVersion(ctx, pool); err == nil {
		t.Fatal("SQL-only metadata drift accepted")
	}
}

func TestEntAndSQLUseOneBoundedPool(t *testing.T) {
	pool := dbtest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if limit := pool.DB.Stats().MaxOpenConnections; limit != 4 {
		t.Fatalf("pool maximum=%d", limit)
	}
	// A single available connection makes an accidental second pool or pool call inside a transaction observable.
	// 仅允许一个连接，使额外连接池或事务内误用外层连接池能够被观测。
	pool.DB.SetMaxOpenConns(1)
	tx, err := pool.Client.Tx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	rows, err := tx.Client().QueryContext(ctx, "SELECT pg_backend_pid()")
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	if !rows.Next() {
		t.Fatal("transaction query returned no row")
	}
	if err := rows.Scan(&pid); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if _, err := tx.Client().BotAccount.Query().Count(ctx); err != nil {
		t.Fatal(err)
	}
	if open := pool.DB.Stats().OpenConnections; open != 1 {
		t.Fatalf("open connections=%d", open)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var outside int
	if err := pool.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&outside); err != nil {
		t.Fatal(err)
	}
	if outside != pid {
		t.Fatalf("Ent and SQL used separate pools: %d/%d", pid, outside)
	}
}

func TestUnifiedMemoryBackfillPreservesProfilesAndRollsBackNewWrites(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	apply := func(name, direction string) {
		t.Helper()
		sql, err := fs.ReadFile(migrations.FS, name+"."+direction+".sql")
		if err != nil {
			t.Fatal(err)
		}
		exec(string(sql))
	}
	apply("20261206223001_unified_memory_backfill", "down")
	exec(`INSERT INTO bot_accounts(bot_id) VALUES(99022623001)`)
	exec(`INSERT INTO conversations(id,bot_id,kind,target_id)
 VALUES('6d34e964-d756-4fe7-82e3-ce8a6cce8b7f',99022623001,'group',42)`)
	exec(`INSERT INTO scope_memory_authorization_events(id,bot_id,scope_type,scope_id,event_kind,authorized)
 VALUES(99022623001,99022623001,'group',42,'created',true)`)
	exec(`INSERT INTO messages(id,conversation_id,bot_id,direction,platform_message_id,sender_id,text_content,segments,memory_authorization_event_id)
 VALUES(99022623001,'6d34e964-d756-4fe7-82e3-ce8a6cce8b7f',99022623001,'incoming',101,102,'原始自述','[]',99022623001)`)
	const oldID = "faf1f85b-04c0-4b15-a306-d61a11e946ce"
	const newID = "7e2133fe-b2de-4840-997a-bcf7f67b5dbd"
	exec(`INSERT INTO personal_profile_observations(id,bot_id,user_id,source_message_id,authorization_event_id,predicate,value,portable,explicit,forget,created_at,pinned)
 VALUES($1,99022623001,102,99022623001,99022623001,'interest','修理相机',true,true,false,now(),true)`, oldID)
	exec(`INSERT INTO memories(memory_id,bot_id,visibility,owner_key,content,origin,source_message_id,status)
 VALUES('736a2507-21e2-4dbf-b73e-242e371cfa19',99022623001,'group','42','人工待核对','manual',99022623001,'candidate')`)
	const legacyPersonalID = "3caa2bba-9b6f-40fb-82e8-788d1319c96a"
	exec(`INSERT INTO memories(memory_id,bot_id,visibility,owner_key,content,origin,source_message_id,status,subject_type,subject_id)
 VALUES($1,99022623001,'group','42','个人偏好','manual',99022623001,'active','user','102')`, legacyPersonalID)
	apply("20261206223001_unified_memory_backfill", "up")
	assert := func(query string, args ...any) {
		t.Helper()
		var ok bool
		if err := tx.QueryRow(ctx, query, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("migration invariant=%t, %v", ok, err)
		}
	}
	assert(`SELECT EXISTS(SELECT 1 FROM memories m JOIN memory_fact_sources f ON f.memory_id=m.memory_id
 WHERE m.memory_id=$1 AND m.source_conversation_id='6d34e964-d756-4fe7-82e3-ce8a6cce8b7f'
 AND (m.structured_content->>'portable')::boolean AND m.content='修理相机' AND m.subject_id='102' AND m.status='active' AND m.pinned AND f.authorization_event_id=99022623001)`, oldID)
	assert(`SELECT EXISTS(SELECT 1 FROM memories WHERE memory_id='736a2507-21e2-4dbf-b73e-242e371cfa19' AND status='candidate')`)
	exec(`UPDATE memories SET content='修理胶片相机', pinned=false WHERE memory_id=$1`, oldID)
	exec(`INSERT INTO memories(memory_id,bot_id,visibility,owner_key,content,category,evidence_kind,structured_content,
 source_conversation_id,source_message_id,source_sender_id,subject_type,subject_id,origin,status)
 VALUES($1,99022623001,'conversation','6d34e964-d756-4fe7-82e3-ce8a6cce8b7f','小蓝','address','self_report',
 '{"profile":true,"explicit":true}','6d34e964-d756-4fe7-82e3-ce8a6cce8b7f',99022623001,102,'user','102','extraction','active')`, newID)
	exec(`INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id)
 VALUES(gen_random_uuid(),$1,99022623001,99022623001)`, newID)
	apply("20261206223001_unified_memory_backfill", "down")
	assert(`SELECT EXISTS(SELECT 1 FROM personal_profile_observations WHERE id=$1 AND value='修理胶片相机' AND NOT pinned AND NOT portable)`, oldID)
	assert(`SELECT EXISTS(SELECT 1 FROM personal_profile_observations WHERE id=$1 AND value='小蓝' AND explicit AND NOT portable)`, newID)
	assert(`SELECT EXISTS(SELECT 1 FROM memories WHERE memory_id=$1 AND content='个人偏好'
 AND status='archived' AND archive_previous_status='active' AND archive_reason='rollback_scope')`, legacyPersonalID)
	apply("20261206223001_unified_memory_backfill", "up")
	assert(`SELECT count(*)=2 FROM memories WHERE memory_id IN ($1,$2) AND structured_content @> '{"profile":true}'`, oldID, newID)
	const proposal = "922a8cbd-3520-42cb-8d97-22d2056543a1"
	const pending = "c4c0db46-b90c-4abd-ab16-7ebfa6141590"
	const target = "df2dd167-a07c-46a7-bbe6-3f79ae6de75e"
	exec(`INSERT INTO conversations(id,bot_id,kind,target_id) VALUES($1,99022623001,'group',43)`, target)
	exec(`INSERT INTO memory_consent_proposals(id,bot_id,memory_id,fact_version,subject_id,source_conversation_id,
 source_group_id,source_message_id,target_groups,target_conversations,display_digest,idempotency_key,status,expires_at)
 VALUES($1,99022623001,$3,1,102,'6d34e964-d756-4fe7-82e3-ce8a6cce8b7f',42,99022623001,'[43]',
   jsonb_build_object('43',$4::uuid),'fixture',$1::uuid::text,'confirmed',now()+interval '1 day'),
 ($2,99022623001,$3,1,102,'6d34e964-d756-4fe7-82e3-ce8a6cce8b7f',42,99022623001,'[43]',
   jsonb_build_object('43',$4::uuid),'fixture',$2::uuid::text,'pending',now()+interval '1 day')`, proposal, pending, newID, target)
	exec(`INSERT INTO memory_consent_grants(bot_id,memory_id,fact_version,subject_id,target_group_id,proposal_id,
 target_conversation_id,confirmed_at) VALUES(99022623001,$1,1,102,43,$2,$3,now())`, newID, proposal, target)
	apply("20261206223002_memory_consent_conversations", "down")
	assert(`SELECT EXISTS(SELECT 1 FROM memory_consent_grants WHERE proposal_id=$1 AND revoked_at IS NOT NULL)`, proposal)
	assert(`SELECT EXISTS(SELECT 1 FROM memory_consent_proposals WHERE id=$1 AND status='invalidated')`, pending)

}

func TestLegacyProfileForgetCutoffBackfill(t *testing.T) {
	pool := dbtest.Open(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(query string) {
		t.Helper()
		if _, err := tx.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	apply := func(direction string) {
		t.Helper()
		sql, err := fs.ReadFile(migrations.FS, "20261207003000_legacy_profile_forget_cutoff."+direction+".sql")
		if err != nil {
			t.Fatal(err)
		}
		exec(string(sql))
	}
	apply("down")
	exec(`INSERT INTO memory_events(id,bot_id,memory_id,operation,created_at)
 VALUES (gen_random_uuid(),99101,'faf1f85b-04c0-4b15-a306-d61a11e946ce','DELETE','2026-12-07 02:11Z'),
 (gen_random_uuid(),99101,'7e2133fe-b2de-4840-997a-bcf7f67b5dbd','DELETE','2026-12-07 02:12Z')`)
	exec(`INSERT INTO admin_audit_logs(actor,action,resource,created_at)
 VALUES ('admin','PATCH','/api/v1/memory-profiles/personal/99202/entries/faf1f85b-04c0-4b15-a306-d61a11e946ce','2026-12-07 02:11:01Z'),
 ('admin','PATCH','/api/v1/memory-profiles/group/99404/entries/7e2133fe-b2de-4840-997a-bcf7f67b5dbd','2026-12-07 02:12:01Z'),
 ('admin','PATCH','/api/v1/memory-profiles/personal/99303/entries/3caa2bba-9b6f-40fb-82e8-788d1319c96a','2026-12-07 02:13Z')`)
	apply("up")
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM forgotten_memories WHERE kind='profile_legacy_cutoff'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("legacy deletions converted=%d err=%v", count, err)
	}
	var exact bool
	if err := tx.QueryRow(ctx, `SELECT fingerprint=encode(sha256(convert_to(jsonb_build_array('99101','99202')::text,'UTF8')),'hex')
 AND forgotten_at='2026-12-07 02:11:00Z'::timestamptz AND permanent
 FROM forgotten_memories WHERE kind='profile_legacy_cutoff'`).Scan(&exact); err != nil || !exact {
		t.Fatalf("legacy cutoff did not preserve deletion provenance: %v %v", exact, err)
	}
	apply("down")
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM forgotten_memories WHERE kind='profile_legacy_cutoff'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("legacy cutoffs remaining after rollback=%d err=%v", count, err)
	}
}
