-- drop index "intent_requests_open_scope_key" from table: "intent_requests"
DROP INDEX "intent_requests_open_scope_key";
-- modify "intent_requests" table
ALTER TABLE "intent_requests" ADD COLUMN "thread_key" text NOT NULL DEFAULT '', ADD COLUMN "evidence_cursor" bigint NOT NULL DEFAULT 0;
-- Resume legacy waits at their origin with the same topic/sender fallback as new requests.
-- 旧请求从原消息继续取证，话题与发起人回退规则与新请求一致。
UPDATE intent_requests r SET evidence_cursor=j.incoming_message_id,
 thread_key=COALESCE('topic:' || i.topic_id, 'sender:' || r.origin_sender_id)
FROM message_jobs j LEFT JOIN group_topic_inputs i ON i.route_id=j.incoming_message_id
WHERE j.id=r.origin_job_id;
-- create index "intent_requests_open_thread_key" to table: "intent_requests"
CREATE UNIQUE INDEX "intent_requests_open_thread_key" ON "intent_requests" ("bot_id", "scope_type", "scope_id", "thread_key", "origin_sender_id") WHERE (state = 'open'::text);

INSERT INTO schema_migrations(version,name) VALUES (20261203072641,'intent_request_threads');
