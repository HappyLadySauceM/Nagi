ALTER TABLE memory_consent_proposals ADD COLUMN target_conversations jsonb;
ALTER TABLE memory_consent_grants ADD COLUMN target_conversation_id uuid,
    ADD CONSTRAINT memory_consent_grants_conversations_target_conversation
        FOREIGN KEY (target_conversation_id) REFERENCES conversations(id) ON DELETE SET NULL;

UPDATE memory_consent_grants g SET target_conversation_id=c.id
FROM conversations c
WHERE c.bot_id=g.bot_id AND c.kind='group' AND c.target_id=g.target_group_id
  AND EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id=c.id AND m.bot_id=c.bot_id
      AND m.created_at<=g.confirmed_at);

UPDATE memory_consent_proposals p SET target_conversations=(
    SELECT jsonb_object_agg(c.target_id::text,c.id)
    FROM conversations c
    WHERE c.bot_id=p.bot_id AND c.kind='group' AND p.target_groups @> jsonb_build_array(c.target_id)
      AND (EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id=c.id AND m.bot_id=c.bot_id
                   AND m.created_at<=p.created_at)
        OR EXISTS (SELECT 1 FROM memory_consent_grants g WHERE g.proposal_id=p.id AND g.target_conversation_id=c.id))
);

INSERT INTO schema_migrations(version,name) VALUES (20261206223002,'memory_consent_conversations');
