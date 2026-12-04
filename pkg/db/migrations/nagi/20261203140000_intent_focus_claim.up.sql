ALTER TABLE agent_outbound_messages ADD COLUMN focus_claim_job_id bigint, ADD COLUMN focus_consumed_by uuid;
CREATE UNIQUE INDEX agent_outbound_focus_claim_job ON agent_outbound_messages(focus_claim_job_id) WHERE focus_claim_job_id IS NOT NULL;
INSERT INTO schema_migrations(version,name) VALUES (20261203140000,'intent_focus_claim');
