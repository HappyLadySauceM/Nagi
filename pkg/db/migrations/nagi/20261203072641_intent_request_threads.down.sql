-- Drain parallel open requests before downgrading; the old unique index rejects them atomically.
-- 降级前先结清同一作用域并行的未决请求，旧唯一索引会原子拒绝冲突。
-- Back up thread_key and evidence_cursor before downgrade to restore exact attribution and progress.
-- 降级前备份 thread_key 和 evidence_cursor，以便恢复准确的话题及进度。
-- reverse: create index "intent_requests_open_thread_key" to table: "intent_requests"
DROP INDEX "intent_requests_open_thread_key";
-- reverse: modify "intent_requests" table
ALTER TABLE "intent_requests" DROP COLUMN "evidence_cursor", DROP COLUMN "thread_key";
-- reverse: drop index "intent_requests_open_scope_key" from table: "intent_requests"
CREATE UNIQUE INDEX "intent_requests_open_scope_key" ON "intent_requests" ("bot_id", "scope_type", "scope_id") WHERE (state = 'open'::text);

DELETE FROM schema_migrations WHERE version=20261203072641;
