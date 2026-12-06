DROP INDEX memories_conversation_subject;
ALTER TABLE memories
    DROP COLUMN structured_content,
    DROP COLUMN evidence_kind,
    DROP COLUMN category,
    DROP COLUMN source_conversation_id;

DELETE FROM schema_migrations WHERE version=20261206223000;
