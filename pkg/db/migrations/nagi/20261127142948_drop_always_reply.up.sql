UPDATE scope_policies SET reply_mode='intent_based' WHERE reply_mode='always_reply';
-- modify "scope_policies" table
ALTER TABLE "scope_policies" DROP CONSTRAINT "scope_policies_reply_mode_check", ADD CONSTRAINT "scope_policies_reply_mode_check" CHECK (reply_mode = ANY (ARRAY['mention_only'::text, 'intent_based'::text, 'observe_only'::text]));

INSERT INTO schema_migrations(version,name) VALUES (20261127142948,'drop_always_reply');
