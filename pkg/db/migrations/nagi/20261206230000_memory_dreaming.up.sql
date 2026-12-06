ALTER TABLE memory_maintenance_runs ADD COLUMN requested_trigger text NOT NULL DEFAULT '';
ALTER TABLE memories ADD COLUMN effective_use_count bigint NOT NULL DEFAULT 0,
    ADD COLUMN last_effective_use_at timestamptz;

CREATE TABLE memory_maintenance_jobs (
    id uuid PRIMARY KEY,
    run_id uuid NOT NULL REFERENCES memory_maintenance_runs(id) ON DELETE CASCADE,
    bot_id bigint NOT NULL,
    scope_kind text NOT NULL,
    scope_id bigint NOT NULL,
    trigger_kind text NOT NULL,
    status text NOT NULL CHECK (status IN ('running','succeeded','failed')),
    items_examined integer NOT NULL DEFAULT 0,
    items_changed integer NOT NULL DEFAULT 0,
    action_counts jsonb NOT NULL DEFAULT '{}'::jsonb,
    reserved_tokens integer NOT NULL DEFAULT 0,
    input_tokens integer,
    output_tokens integer,
    error_code text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    retried_at timestamptz
);
CREATE INDEX memory_maintenance_jobs_bot_date ON memory_maintenance_jobs(bot_id,created_at DESC,id);
CREATE INDEX memory_maintenance_jobs_created_at ON memory_maintenance_jobs(created_at);

CREATE TABLE memory_events (
    id uuid PRIMARY KEY,
    job_id uuid REFERENCES memory_maintenance_jobs(id) ON DELETE CASCADE,
    bot_id bigint NOT NULL,
    memory_id uuid NOT NULL,
    related_memory_id uuid,
    operation text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX memory_events_memory_date ON memory_events(bot_id,memory_id,created_at DESC,id);

CREATE TABLE forgotten_memory_origins (
    id uuid PRIMARY KEY,
    memory_id uuid NOT NULL,
    message_id bigint NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    category text NOT NULL DEFAULT '',
    subject_type text NOT NULL DEFAULT '',
    subject_id text NOT NULL DEFAULT ''
);
CREATE INDEX forgotten_memory_origins_source ON forgotten_memory_origins(message_id);
CREATE UNIQUE INDEX forgotten_memory_origins_memory_message ON forgotten_memory_origins(memory_id,message_id);

INSERT INTO schema_migrations(version,name) VALUES (20261206230000,'memory_dreaming');
