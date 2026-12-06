ALTER TABLE memories
    ADD COLUMN source_conversation_id uuid,
    ADD COLUMN category text,
    ADD COLUMN evidence_kind text,
    ADD COLUMN structured_content jsonb,
    ADD CONSTRAINT memories_conversations_source_conversation
        FOREIGN KEY (source_conversation_id) REFERENCES conversations(id) ON DELETE SET NULL;

CREATE INDEX memories_conversation_subject
    ON memories(bot_id, source_conversation_id, subject_type, subject_id, status);

INSERT INTO schema_migrations(version,name) VALUES (20261206223000,'unified_memory_model');
