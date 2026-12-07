-- Older manual profile deletions kept the fact fingerprint but discarded the source IDs.
-- 旧版手动删除个人档案时保留事实指纹，但丢弃了来源 ID。
INSERT INTO forgotten_memories(id,kind,fingerprint,reason,forgotten_at,permanent)
SELECT gen_random_uuid(),'profile_legacy_cutoff',
       encode(sha256(convert_to(jsonb_build_array(e.bot_id::text,identity.parts[1])::text,'UTF8')),'hex'),
       'manual',max(e.created_at),true
FROM admin_audit_logs a
CROSS JOIN LATERAL regexp_match(a.resource,'^/api/v1/memory-profiles/personal/([0-9]+)/entries/([0-9a-f-]{36})$') identity(parts)
JOIN memory_events e ON e.memory_id::text=identity.parts[2] AND e.operation='DELETE' AND e.job_id IS NULL
WHERE a.action='PATCH' AND NOT EXISTS (
    SELECT 1 FROM forgotten_memory_origins o WHERE o.memory_id=e.memory_id AND o.category=''
)
GROUP BY e.bot_id,identity.parts[1];

INSERT INTO schema_migrations(version,name) VALUES (20261207003000,'legacy_profile_forget_cutoff');
