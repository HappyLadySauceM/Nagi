ALTER TABLE scope_policies
  ALTER COLUMN allow_history_read SET DEFAULT false,
  ALTER COLUMN allow_memory_read SET DEFAULT false,
  ALTER COLUMN allow_memory_write SET DEFAULT false;
DELETE FROM schema_migrations WHERE version=20261215050000;
