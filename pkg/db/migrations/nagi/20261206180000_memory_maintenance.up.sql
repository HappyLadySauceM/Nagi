ALTER TABLE memories
    DROP CONSTRAINT memories_status_check,
    ADD CONSTRAINT memories_status_check CHECK (status = ANY (ARRAY['candidate'::text,'active'::text,'superseded'::text,'deleted'::text,'archived'::text])),
    ADD COLUMN pinned boolean NOT NULL DEFAULT false,
    ADD COLUMN archived_at timestamptz,
    ADD COLUMN purge_after timestamptz,
    ADD COLUMN archive_reason text,
    ADD COLUMN archive_previous_status text,
    ADD COLUMN maintenance_reviewed_at timestamptz,
    ADD COLUMN recall_count bigint NOT NULL DEFAULT 0,
    ADD COLUMN last_recalled_at timestamptz;

CREATE INDEX memories_due_purge ON memories(purge_after,memory_id) WHERE purge_after IS NOT NULL;

CREATE TABLE memory_maintenance_runs (
    id uuid PRIMARY KEY,
    kind text NOT NULL,
    bot_id bigint NOT NULL,
    group_id bigint NOT NULL,
    user_id bigint NOT NULL DEFAULT 0,
    next_review_at timestamptz NOT NULL DEFAULT now(),
    claim uuid,
    lease_until timestamptz
);

CREATE UNIQUE INDEX memory_maintenance_scope ON memory_maintenance_runs(kind,bot_id,group_id,user_id);
CREATE INDEX memory_maintenance_due ON memory_maintenance_runs(next_review_at,id);

CREATE TABLE forgotten_memories (
    id uuid PRIMARY KEY,
    kind text NOT NULL,
    fingerprint text NOT NULL,
    reason text NOT NULL,
    forgotten_at timestamptz NOT NULL DEFAULT now(),
    permanent boolean NOT NULL DEFAULT false
);

CREATE UNIQUE INDEX forgotten_memories_fingerprint ON forgotten_memories(kind,fingerprint);

INSERT INTO schema_migrations(version,name) VALUES (20261206180000,'memory_maintenance');
