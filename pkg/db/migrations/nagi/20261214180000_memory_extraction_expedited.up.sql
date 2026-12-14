ALTER TABLE "memory_extraction_jobs" ADD COLUMN "expedited" boolean NOT NULL DEFAULT false;

INSERT INTO schema_migrations(version,name) VALUES (20261214180000,'memory_extraction_expedited');
