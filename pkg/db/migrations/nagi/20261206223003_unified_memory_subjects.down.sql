-- A rollback after creating relationship or agent memories requires a database backup.
-- 建立关系或 Agent 记忆后，必须准备数据库备份才能降级。
ALTER TABLE memories DROP CONSTRAINT memories_subject_type_check,
    ADD CONSTRAINT memories_subject_type_check
    CHECK (subject_type IS NULL OR subject_type IN ('user','group','unknown'));

DELETE FROM schema_migrations WHERE version=20261206223003;
