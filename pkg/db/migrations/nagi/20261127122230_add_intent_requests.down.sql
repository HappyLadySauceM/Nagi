-- reverse: create index "intent_requests_origin_job_key" to table: "intent_requests"
DROP INDEX "intent_requests_origin_job_key";
-- reverse: create index "intent_requests_open_scope_key" to table: "intent_requests"
DROP INDEX "intent_requests_open_scope_key";
-- reverse: create "intent_requests" table
DROP TABLE "intent_requests";

DELETE FROM schema_migrations WHERE version=20261127122230;
