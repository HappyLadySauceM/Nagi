CREATE TABLE recall_documents (
 message_id bigint PRIMARY KEY, bot_id bigint NOT NULL, root_id bigint NOT NULL,
 sender_id bigint NOT NULL, revision text NOT NULL, terms jsonb NOT NULL,
 concepts jsonb NOT NULL, attempts bigint NOT NULL DEFAULT 0,
 next_run timestamptz, updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX recall_roots ON recall_documents(bot_id,root_id);
CREATE INDEX recall_people ON recall_documents(bot_id,sender_id,message_id);
CREATE INDEX recall_due ON recall_documents(next_run);
CREATE INDEX recall_terms ON recall_documents USING gin(terms);
CREATE INDEX recall_concepts ON recall_documents USING gin(concepts);
INSERT INTO schema_migrations(version,name) VALUES (20261217080000,'recall_documents');
