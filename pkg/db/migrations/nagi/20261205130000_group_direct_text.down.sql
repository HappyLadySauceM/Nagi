ALTER TABLE "group_topic_routes" DROP COLUMN "direct_text";

DELETE FROM schema_migrations WHERE version=20261205130000;
