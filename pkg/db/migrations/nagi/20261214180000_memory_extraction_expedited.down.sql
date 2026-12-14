ALTER TABLE "memory_extraction_jobs" DROP COLUMN "expedited";

DELETE FROM schema_migrations WHERE version=20261214180000;
