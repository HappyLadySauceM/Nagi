-- reverse: create index "memory_research_participant_identity" to table: "memory_research_participants"
DROP INDEX "memory_research_participant_identity";
-- reverse: create index "memory_research_participant_challenge" to table: "memory_research_participants"
DROP INDEX "memory_research_participant_challenge";
-- reverse: create "memory_research_participants" table
DROP TABLE "memory_research_participants";
-- reverse: create "memory_research_studies" table
DROP TABLE "memory_research_studies";

DELETE FROM schema_migrations WHERE version=20261207000000;
