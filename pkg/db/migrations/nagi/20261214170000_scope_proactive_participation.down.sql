ALTER TABLE "scope_policies" DROP CONSTRAINT "scope_policies_allow_proactive_check", DROP COLUMN "allow_proactive", DROP COLUMN "proactive_version";

DELETE FROM schema_migrations WHERE version=20261214170000;
