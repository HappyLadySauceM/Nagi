DROP INDEX agent_outbound_focus_claim_job;
ALTER TABLE agent_outbound_messages DROP COLUMN focus_consumed_by, DROP COLUMN focus_claim_job_id;
DELETE FROM schema_migrations WHERE version=20261203140000;
