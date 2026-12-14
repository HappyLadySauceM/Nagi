-- This migration made no persistent schema changes. Recover deleted data and
-- original consent/job state by restoring a pre-upgrade backup on the previous version.
-- 此迁移未持久修改表结构。要恢复已删数据和原同意或任务状态，须在旧版恢复升级前的备份。
DELETE FROM schema_migrations WHERE version=20261214190000;
