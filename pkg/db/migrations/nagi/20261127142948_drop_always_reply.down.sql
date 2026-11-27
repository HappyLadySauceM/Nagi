/* 回滚材料：仅恢复 CHECK 约束；已迁移的 always_reply 行保留 intent_based，需人工评估是否回改。 */
-- reverse: modify "scope_policies" table
ALTER TABLE "scope_policies" DROP CONSTRAINT "scope_policies_reply_mode_check", ADD CONSTRAINT "scope_policies_reply_mode_check" CHECK (reply_mode = ANY (ARRAY['mention_only'::text, 'intent_based'::text, 'always_reply'::text, 'observe_only'::text]));

DELETE FROM schema_migrations WHERE version=20261127142948;
