-- Back up dialogue and opt-in data before downgrade. Only the original audit metadata survives.
-- 降级前备份对话内容和开关，降级只保留原有审计元数据。
-- reverse: create index "mcp_dialogue_turn_idx" to table: "mcp_tool_audits"
DROP INDEX "mcp_dialogue_turn_idx";
-- reverse: modify "mcp_tool_audits" table
ALTER TABLE "mcp_tool_audits" DROP COLUMN "dialogue", DROP COLUMN "conversation_id";
-- reverse: modify "mcp_clients" table
ALTER TABLE "mcp_clients" DROP COLUMN "record_content";

DELETE FROM schema_migrations WHERE version=20261218070201;
