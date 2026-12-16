-- A metadata journal independent of the decision sequence. Never copy message or tool payloads.
-- 独立于决策序号的元数据日志，不复制消息与工具载荷。
CREATE TABLE console_activity (
  position bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  bot_id bigint NOT NULL, conversation_id uuid NOT NULL, message_id bigint, job_id bigint,
  resource text NOT NULL, kind text NOT NULL, state text NOT NULL,
  budget jsonb, occurred_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX console_activity_bot ON console_activity(bot_id, position);
CREATE INDEX console_activity_expiry ON console_activity(occurred_at);

CREATE FUNCTION console_record() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  bot bigint; conv uuid; msg bigint; job bigint; entity text; event text;
  phase text; usage_info jsonb;
BEGIN
  IF TG_TABLE_NAME='memories' THEN entity:=NEW.memory_id::text;
  ELSE entity:=NEW.id::text; END IF;
  IF TG_TABLE_NAME='messages' THEN
    IF NEW.control_kind<>'' OR NEW.direction<>'incoming' THEN RETURN NULL; END IF;
    bot:=NEW.bot_id; conv:=NEW.conversation_id; msg:=NEW.id;
    event:='message.received'; phase:='received';
  ELSIF TG_TABLE_NAME='agent_outbound_messages' THEN
    bot:=NEW.bot_id; conv:=NEW.conversation_id; job:=NEW.job_id;
    event:='delivery.updated'; phase:=NEW.status;
  ELSIF TG_TABLE_NAME='ai_audit_events' THEN
    IF NEW.stage NOT IN ('agent.context','agent.generation','tool.execute','worker.process') THEN RETURN NULL; END IF;
    SELECT bot_id,conversation_id,job_id INTO bot,conv,job FROM ai_audit_runs WHERE id=NEW.run_id;
    phase:=NEW.status;
    event:=CASE NEW.stage WHEN 'agent.context' THEN 'memory.recall'
      WHEN 'agent.generation' THEN 'generation' WHEN 'tool.execute' THEN 'tool' ELSE 'worker' END
      || CASE WHEN phase='started' THEN '.started' ELSE '.completed' END;
    IF NEW.stage='agent.generation' AND phase='succeeded' THEN
      SELECT jsonb_object_agg(key,value) INTO usage_info FROM jsonb_each(
        CASE WHEN jsonb_typeof(NEW.output)='object' THEN NEW.output ELSE '{}'::jsonb END)
      WHERE key IN ('context_requested','context_window','peak_input','input_budget','input_usage','output_usage')
        AND jsonb_typeof(value)='number';
    END IF;
  ELSIF TG_TABLE_NAME='intent_run_events' THEN
    SELECT conversation_id, job_id INTO conv,job FROM intent_decision_runs WHERE id=NEW.run_id;
    bot:=NEW.bot_id; entity:=NEW.run_id::text;
    event:=CASE WHEN NEW.kind='end' THEN 'decision.completed' ELSE 'decision.started' END;
    phase:=COALESCE(NULLIF(NEW.data->>'Decision',''),NEW.data->>'State',NEW.kind);
  ELSIF TG_TABLE_NAME='message_jobs' THEN
    IF NOT NEW.source_recalled OR OLD.source_recalled THEN RETURN NULL; END IF;
    SELECT bot_id,conversation_id INTO bot,conv FROM messages WHERE id=NEW.incoming_message_id;
    msg:=NEW.incoming_message_id; job:=NEW.id; event:='message.recalled'; phase:='recalled';
  ELSIF TG_TABLE_NAME='memories' THEN
    bot:=NEW.bot_id; conv:=NEW.source_conversation_id; event:='memory.changed'; phase:=NEW.status;
  ELSE
    bot:=NEW.bot_id; conv:=NEW.conversation_id; msg:=NEW.message_id;
    event:='learning.updated'; phase:=NEW.status;
  END IF;
  IF conv IS NULL OR bot IS NULL THEN RETURN NULL; END IF;
  IF job IS NOT NULL THEN
    SELECT m.id INTO msg FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id
     WHERE j.id=job AND m.conversation_id=conv AND m.bot_id=bot AND m.control_kind='';
    IF msg IS NULL THEN RETURN NULL; END IF;
  END IF;
  -- Allocate positions in commit order per account at the end of the transaction.
  -- 在事务末尾按账号串行分配位置，避免乱序提交漏掉事件。
  PERFORM pg_advisory_xact_lock(195134,hashint8(bot));
  INSERT INTO console_activity(bot_id,conversation_id,message_id,job_id,resource,kind,state,budget)
    VALUES(bot,conv,msg,job,entity,event,phase,usage_info);
  PERFORM pg_notify('intent_live',bot::text);
  RETURN NULL;
END $$;
CREATE CONSTRAINT TRIGGER console_messages_insert AFTER INSERT ON messages DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION console_record();
CREATE CONSTRAINT TRIGGER console_agent_outbound_messages_insert AFTER INSERT ON agent_outbound_messages DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION console_record();
CREATE CONSTRAINT TRIGGER console_agent_outbound_messages_update AFTER UPDATE ON agent_outbound_messages DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION console_record();
CREATE CONSTRAINT TRIGGER console_ai_audit_events_insert AFTER INSERT ON ai_audit_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION console_record();
CREATE CONSTRAINT TRIGGER console_ai_audit_events_update AFTER UPDATE ON ai_audit_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION console_record();
CREATE CONSTRAINT TRIGGER console_intent_run_events_insert AFTER INSERT ON intent_run_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION console_record();
CREATE CONSTRAINT TRIGGER console_message_jobs_update AFTER UPDATE ON message_jobs DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.source_recalled IS DISTINCT FROM NEW.source_recalled) EXECUTE FUNCTION console_record();
CREATE CONSTRAINT TRIGGER console_memories_insert AFTER INSERT ON memories DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION console_record();
CREATE CONSTRAINT TRIGGER console_memories_update AFTER UPDATE ON memories DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION console_record();
CREATE CONSTRAINT TRIGGER console_memory_extraction_jobs_insert AFTER INSERT ON memory_extraction_jobs DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION console_record();
CREATE CONSTRAINT TRIGGER console_memory_extraction_jobs_update AFTER UPDATE ON memory_extraction_jobs DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION console_record();
INSERT INTO schema_migrations(version,name) VALUES (20261216090000,'console_activity');
