DROP TABLE intent_interaction_receipts;
DROP TABLE intent_interactions;
ALTER TABLE intent_interaction_turns DROP COLUMN state, DROP COLUMN kind, DROP COLUMN expected_slots,
 DROP COLUMN transitions, DROP COLUMN expires_at, DROP COLUMN claim_job_id, DROP COLUMN claim_anchor;
DELETE FROM schema_migrations WHERE version=20261205120000;
