ALTER TABLE "message_jobs" DROP COLUMN "ingress_received_at";
ALTER TABLE "agent_outbound_messages" DROP COLUMN "platform_receipt_at";

DELETE FROM schema_migrations WHERE version=20261205034500;
