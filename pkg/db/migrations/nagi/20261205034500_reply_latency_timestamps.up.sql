ALTER TABLE "agent_outbound_messages" ADD COLUMN "platform_receipt_at" timestamptz NULL;
ALTER TABLE "message_jobs" ADD COLUMN "ingress_received_at" timestamptz NULL;

INSERT INTO schema_migrations(version,name) VALUES (20261205034500,'reply_latency_timestamps');
