-- Rename typed metadata while preserving prompt text, wire evidence and fingerprints.
-- 重命名结构化元数据，保留提示词正文、线上请求与应答证据以及指纹。
CREATE FUNCTION pg_temp.systemone_rename_at(doc jsonb, path text[], old_value jsonb, new_value jsonb)
RETURNS jsonb LANGUAGE plpgsql IMMUTABLE STRICT AS $$
DECLARE
  key text := path[1];
  tail text[] := path[2:];
BEGIN
  IF cardinality(path)=0 THEN
    RETURN CASE WHEN doc=old_value THEN new_value ELSE doc END;
  ELSIF key='*' AND jsonb_typeof(doc)='array' THEN
    RETURN COALESCE((
      SELECT jsonb_agg(pg_temp.systemone_rename_at(item,tail,old_value,new_value) ORDER BY n)
      FROM jsonb_array_elements(doc) WITH ORDINALITY AS items(item,n)
    ),'[]'::jsonb);
  ELSIF jsonb_typeof(doc)='object' AND doc ? key THEN
    RETURN jsonb_set(doc,ARRAY[key],pg_temp.systemone_rename_at(doc->key,tail,old_value,new_value),false);
  END IF;
  RETURN doc;
END
$$;

CREATE FUNCTION pg_temp.systemone_rename(doc jsonb, old_value text, new_value text, VARIADIC paths text[])
RETURNS jsonb LANGUAGE plpgsql IMMUTABLE STRICT AS $$
DECLARE
  path text;
BEGIN
  FOREACH path IN ARRAY paths LOOP
    doc := pg_temp.systemone_rename_at(doc,string_to_array(path,'.'),to_jsonb(old_value),to_jsonb(new_value));
  END LOOP;
  RETURN doc;
END
$$;

ALTER TABLE intent_prompt_versions DROP CONSTRAINT intent_prompt_versions_provider_check;
UPDATE intent_prompt_versions SET provider='systemone',
  content=pg_temp.systemone_rename(content,'jev','systemone','Provider')
WHERE provider='jev';
ALTER TABLE intent_prompt_versions ADD CONSTRAINT intent_prompt_versions_provider_check
  CHECK (provider = ANY (ARRAY['systemone'::text, 'openai'::text]));

UPDATE system_settings SET payload=pg_temp.systemone_rename(payload,'jev','systemone',
  'Intent.Provider','Models.Profiles.*.Protocol')
WHERE payload IS DISTINCT FROM pg_temp.systemone_rename(payload,'jev','systemone',
  'Intent.Provider','Models.Profiles.*.Protocol');

WITH renamed AS (
  SELECT id,
    pg_temp.systemone_rename("before",'jev','systemone','Intent.Provider','Models.Profiles.*.Protocol',
      'Settings.Intent.Provider','Settings.Models.Profiles.*.Protocol','Sections.Intent.Provider') AS "before",
    pg_temp.systemone_rename("after",'jev','systemone','Intent.Provider','Models.Profiles.*.Protocol',
      'Settings.Intent.Provider','Settings.Models.Profiles.*.Protocol','Sections.Intent.Provider') AS "after"
  FROM admin_audit_logs WHERE resource IN ('settings','system_settings','/api/v1/settings')
)
UPDATE admin_audit_logs a SET "before"=r."before","after"=r."after" FROM renamed r
WHERE a.id=r.id AND (a."before",a."after") IS DISTINCT FROM (r."before",r."after");

UPDATE intent_decisions SET
  provider=CASE WHEN provider='jev' THEN 'systemone' ELSE provider END,
  reason_code=CASE WHEN reason_code='jev_unavailable' THEN 'systemone_unavailable' ELSE reason_code END
WHERE provider='jev' OR reason_code='jev_unavailable';

WITH renamed AS (
  SELECT id,pg_temp.systemone_rename(detail,'jev','systemone','Provider') AS detail
  FROM intent_decision_steps
)
UPDATE intent_decision_steps s SET detail=r.detail,
  reason_code=CASE WHEN s.reason_code='jev_unavailable' THEN 'systemone_unavailable' ELSE s.reason_code END
FROM renamed r WHERE s.id=r.id AND (s.reason_code='jev_unavailable' OR s.detail IS DISTINCT FROM r.detail);

WITH renamed AS (
  SELECT id,
    pg_temp.systemone_rename(input,'jev','systemone','group_participation_freeze.first.Protocol') AS input,
    pg_temp.systemone_rename(semantic,'jev_unavailable','systemone_unavailable','FailureCode') AS semantic,
    pg_temp.systemone_rename(prompt,'jev','systemone','Provider','Layers.*.Content.Provider') AS prompt,
    pg_temp.systemone_rename(rule,'jev_unavailable','systemone_unavailable','ReasonCode') AS rule
  FROM intent_decision_snapshots
)
UPDATE intent_decision_snapshots s SET input=r.input,semantic=r.semantic,prompt=r.prompt,rule=r.rule FROM renamed r
WHERE s.id=r.id AND (s.input,s.semantic,s.prompt,s.rule) IS DISTINCT FROM (r.input,r.semantic,r.prompt,r.rule);

WITH renamed AS (
  SELECT id,pg_temp.systemone_rename(
    pg_temp.systemone_rename(recovery_decision,'jev','systemone','Provider','Steps.*.Detail.Provider',
      'Snapshot.Input.group_participation_freeze.first.Protocol','Snapshot.Prompt.Provider',
      'Snapshot.Prompt.Layers.*.Content.Provider'),
    'jev_unavailable','systemone_unavailable','ReasonCode','Steps.*.ReasonCode',
    'Snapshot.Classification.FailureCode','Snapshot.HardRule.ReasonCode') AS recovery_decision
  FROM intent_decision_runs WHERE recovery_decision IS NOT NULL
)
UPDATE intent_decision_runs d SET recovery_decision=r.recovery_decision FROM renamed r
WHERE d.id=r.id AND d.recovery_decision IS DISTINCT FROM r.recovery_decision;

UPDATE intent_run_events SET data=jsonb_set(data,'{ReasonCode}','"systemone_unavailable"',false)
WHERE data->>'ReasonCode'='jev_unavailable';

CREATE FUNCTION pg_temp.systemone_rename_run(doc jsonb, old_provider text, new_provider text, old_code text, new_code text)
RETURNS jsonb LANGUAGE sql IMMUTABLE STRICT AS $$
  SELECT pg_temp.systemone_rename(
    pg_temp.systemone_rename(doc,old_provider,new_provider,
      'Provider','Nodes.*.Detail.Provider','Prompt.Content.Provider','Prompt.Layers.*.Content.Provider'),
    old_code,new_code,'Summary.ReasonCode','Nodes.*.ReasonCode','Replay.ReasonCode')
$$;

WITH renamed AS (
  SELECT id,pg_temp.systemone_rename_run(before_run,'jev','systemone','jev_unavailable','systemone_unavailable') AS before_run,
    pg_temp.systemone_rename_run(after_run,'jev','systemone','jev_unavailable','systemone_unavailable') AS after_run,
    pg_temp.systemone_rename(parameters,'jev','systemone','Provider') AS parameters
  FROM intent_replay_evaluations
)
UPDATE intent_replay_evaluations e SET before_run=r.before_run,after_run=r.after_run,parameters=r.parameters
FROM renamed r WHERE e.id=r.id AND (e.before_run,e.after_run,e.parameters) IS DISTINCT FROM (r.before_run,r.after_run,r.parameters);

WITH renamed AS (
  SELECT id,pg_temp.systemone_rename(input,'jev','systemone','config.provider') AS input,
    pg_temp.systemone_rename(pg_temp.systemone_rename(output,'jev','systemone','decision.Provider'),
      'jev_unavailable','systemone_unavailable','decision.ReasonCode') AS output
  FROM ai_audit_events WHERE stage='intent.decision'
)
UPDATE ai_audit_events e SET input=r.input,output=r.output FROM renamed r
WHERE e.id=r.id AND (e.input,e.output) IS DISTINCT FROM (r.input,r.output);

DROP FUNCTION pg_temp.systemone_rename_run(jsonb,text,text,text,text);
DROP FUNCTION pg_temp.systemone_rename(jsonb,text,text,text[]);
DROP FUNCTION pg_temp.systemone_rename_at(jsonb,text[],jsonb,jsonb);

INSERT INTO schema_migrations(version,name) VALUES (20261214090000,'systemone_naming');
