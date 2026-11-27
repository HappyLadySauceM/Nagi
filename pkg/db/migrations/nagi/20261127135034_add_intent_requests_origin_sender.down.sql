-- reverse: modify "intent_requests" table
ALTER TABLE "intent_requests" DROP COLUMN "origin_sender_id";

DELETE FROM schema_migrations WHERE version=20261127135034;
