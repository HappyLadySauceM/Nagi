-- reverse: create index "group_source_recalls_identity" to table: "group_source_recalls"
DROP INDEX "group_source_recalls_identity";
-- reverse: create "group_source_recalls" table
DROP TABLE "group_source_recalls";
-- reverse: modify "message_jobs" table
ALTER TABLE "message_jobs" DROP COLUMN "source_recalled";

DELETE FROM schema_migrations WHERE version=20261206160000;
