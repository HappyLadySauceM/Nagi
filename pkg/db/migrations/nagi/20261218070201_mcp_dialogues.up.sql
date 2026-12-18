-- modify "mcp_clients" table
ALTER TABLE "mcp_clients" ADD COLUMN "record_content" boolean NOT NULL DEFAULT false;
-- modify "mcp_tool_audits" table
ALTER TABLE "mcp_tool_audits" ADD COLUMN "conversation_id" bigint NULL, ADD COLUMN "dialogue" jsonb NULL;
-- Group existing metadata without manufacturing message bodies.
-- 旧记录只分组，不回填任何问答正文。
WITH boundaries AS (
 SELECT id, client_id, client_version, scope,
   CASE WHEN started_at - lag(started_at) OVER (PARTITION BY client_id,client_version,scope ORDER BY id) <= interval '30 minutes'
     THEN NULL ELSE id END AS first_id
 FROM mcp_tool_audits
), threads AS (
 SELECT id, max(first_id) OVER (PARTITION BY client_id,client_version,scope ORDER BY id) AS thread
 FROM boundaries
)
UPDATE mcp_tool_audits a SET conversation_id=t.thread FROM threads t WHERE a.id=t.id;

-- create index "mcp_dialogue_turn_idx" to table: "mcp_tool_audits"
CREATE INDEX "mcp_dialogue_turn_idx" ON "mcp_tool_audits" ("conversation_id", "id");

INSERT INTO schema_migrations(version,name) VALUES (20261218070201,'mcp_dialogues');
