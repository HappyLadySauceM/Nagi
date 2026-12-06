ALTER TABLE memories DROP CONSTRAINT memories_subject_type_check,
    ADD CONSTRAINT memories_subject_type_check
    CHECK (subject_type IS NULL OR subject_type IN ('user','group','unknown','relationship','agent'));

INSERT INTO schema_migrations(version,name) VALUES (20261206223003,'unified_memory_subjects');
