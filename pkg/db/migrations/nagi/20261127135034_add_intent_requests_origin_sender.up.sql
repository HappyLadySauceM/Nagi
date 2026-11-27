-- modify "intent_requests" table
ALTER TABLE "intent_requests" ADD COLUMN "origin_sender_id" bigint NOT NULL DEFAULT 0;

INSERT INTO schema_migrations(version,name) VALUES (20261127135034,'add_intent_requests_origin_sender');
