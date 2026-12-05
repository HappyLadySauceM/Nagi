ALTER TABLE "group_topic_routes" ADD COLUMN "direct_text" boolean NOT NULL DEFAULT false;

INSERT INTO schema_migrations(version,name) VALUES (20261205130000,'group_direct_text');
