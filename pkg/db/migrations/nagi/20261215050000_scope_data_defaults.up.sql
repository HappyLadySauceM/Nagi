ALTER TABLE scope_policies
  ALTER COLUMN allow_history_read SET DEFAULT true,
  ALTER COLUMN allow_memory_read SET DEFAULT true,
  ALTER COLUMN allow_memory_write SET DEFAULT true;
INSERT INTO schema_migrations(version,name) VALUES (20261215050000,'scope_data_defaults');
