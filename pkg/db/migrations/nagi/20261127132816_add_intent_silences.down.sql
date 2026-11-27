-- reverse: create index "intent_silences_directed_key" to table: "intent_silences"
DROP INDEX "intent_silences_directed_key";
-- reverse: create "intent_silences" table
DROP TABLE "intent_silences";

DELETE FROM schema_migrations WHERE version=20261127132816;
