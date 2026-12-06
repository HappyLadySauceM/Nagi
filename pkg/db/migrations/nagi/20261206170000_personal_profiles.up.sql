CREATE TABLE personal_profile_observations (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    bot_id bigint NOT NULL CONSTRAINT personal_profile_bot_fk REFERENCES bot_accounts(bot_id) ON DELETE CASCADE,
    user_id bigint NOT NULL CONSTRAINT personal_profile_observations_user_id_check CHECK (user_id > 0 AND user_id <> bot_id),
    source_message_id bigint NOT NULL CONSTRAINT personal_profile_source_fk REFERENCES messages(id) ON DELETE CASCADE,
    authorization_event_id bigint NOT NULL CONSTRAINT personal_profile_auth_fk REFERENCES scope_memory_authorization_events(id),
    predicate text NOT NULL CHECK (predicate IN ('address', 'interest', 'reply_style')),
    value text NOT NULL,
    portable boolean NOT NULL,
    explicit boolean NOT NULL,
    forget boolean NOT NULL,
    created_at timestamptz NOT NULL,
    archived_at timestamptz,
    superseded_at timestamptz,
    expires_at timestamptz,
    CONSTRAINT personal_profile_observations_value_check CHECK (char_length(value) BETWEEN 1 AND 60)
);
CREATE UNIQUE INDEX personal_profile_observations_source_key ON personal_profile_observations(source_message_id, predicate, value);
CREATE INDEX personal_profile_observations_owner ON personal_profile_observations(bot_id, user_id, predicate, created_at DESC);
CREATE INDEX messages_profile_interactions ON messages(bot_id, sender_id, created_at DESC)
    WHERE direction='incoming' AND memory_authorization_event_id IS NOT NULL;
INSERT INTO schema_migrations(version,name) VALUES (20261206170000,'personal_profiles');
