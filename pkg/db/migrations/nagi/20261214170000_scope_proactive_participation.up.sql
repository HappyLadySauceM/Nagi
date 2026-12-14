ALTER TABLE "scope_policies" ADD COLUMN "allow_proactive" boolean NOT NULL DEFAULT false,
  ADD COLUMN "proactive_version" bigint NOT NULL DEFAULT 0,
  ADD CONSTRAINT "scope_policies_allow_proactive_check" CHECK ((NOT allow_proactive) OR ((scope_type = 'group'::text) AND (scope_id > 0)));

INSERT INTO schema_migrations(version,name) VALUES (20261214170000,'scope_proactive_participation');
