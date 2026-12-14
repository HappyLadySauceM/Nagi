package infrastructure

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db/ent"
	memory "github.com/HappyLadySauceM/Nagi/pkg/db/ent/memory"
	"github.com/HappyLadySauceM/Nagi/pkg/db/ent/predicate"
	"github.com/google/uuid"
)

// CoreVersion fingerprints metadata that can change the authorized core snapshot.
// CoreVersion 计算可改变授权快照的元数据指纹。
func (r *Repo) CoreVersion(ctx context.Context, in contracts.ProfileRequest) (string, error) {
	conv, err := uuid.Parse(in.ConversationID)
	if err != nil {
		return "", nil
	}
	job := contracts.ReplyJobFrom(ctx)
	claim, err := uuid.Parse(job.Claim)
	if err != nil || job.ID <= 0 || in.UserID <= 0 || in.UserID == in.BotID {
		return "", nil
	}
	var version string
	err = r.pool.QueryRow(ctx, `
 WITH target AS (
   SELECT c.id,c.bot_id,c.kind,c.target_id,p.id AS policy_id,p.version,p.memory_authorization_event_id
   FROM conversations c JOIN LATERAL (
     SELECT * FROM scope_policies p WHERE p.bot_id=c.bot_id AND p.scope_type=c.kind AND p.scope_id IN(0,c.target_id)
     ORDER BY p.scope_id DESC LIMIT 1
   ) p ON p.enabled AND p.store_messages AND p.allow_memory_read AND p.reply_mode<>'observe_only'
   WHERE c.id=$1 AND c.bot_id=$2 AND c.kind=$3 AND c.target_id=$4 AND (c.kind='group' OR c.target_id=$5)
   AND EXISTS(SELECT 1 FROM message_jobs j JOIN messages s ON s.id=j.incoming_message_id
     WHERE j.id=$6 AND j.claim_token=$7 AND j.status='processing' AND j.lease_expires_at>clock_timestamp()
     AND j.source_kind='incoming' AND NOT j.source_recalled AND s.direction='incoming' AND s.control_kind=''
     AND s.bot_id=c.bot_id AND s.conversation_id=c.id AND s.sender_id=$5)
 ), retention AS (
   SELECT COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0) AS days
 ), relevant AS MATERIALIZED (
   SELECT m.* FROM memories m JOIN target c ON c.id=m.source_conversation_id AND c.bot_id=m.bot_id
   WHERE m.status IN ('active','candidate') AND (
     m.subject_type='user' AND m.subject_id=$5::bigint::text OR
     m.subject_type='relationship' AND m.subject_id=concat($2::bigint,':',$5::bigint) OR
     m.subject_type='agent' AND m.subject_id=$2::bigint::text OR
     m.subject_type='group' AND c.kind='group' AND m.subject_id=c.target_id::text
   )
 )
 SELECT md5(jsonb_build_array(c.policy_id,c.version,c.memory_authorization_event_id,retention.days,
   (SELECT max(id) FROM scope_memory_authorization_events e WHERE e.bot_id=c.bot_id AND e.scope_type=c.kind AND e.scope_id=c.target_id AND e.event_kind='removed'),
   (SELECT jsonb_agg(g.id ORDER BY g.id) FROM group_source_recalls g
    JOIN messages source ON source.conversation_id=c.id AND source.bot_id=c.bot_id
      AND source.platform_message_id=g.platform_message_id AND source.sender_id=g.sender_id
    WHERE c.kind='group' AND g.bot_id=c.bot_id AND g.group_id=c.target_id AND EXISTS(
      SELECT 1 FROM relevant m WHERE m.source_message_id=source.id OR EXISTS(
        SELECT 1 FROM memory_fact_sources f WHERE f.memory_id=m.memory_id AND f.message_id=source.id))),
   (SELECT jsonb_agg(jsonb_build_array(m.memory_id,m.authorization_version,m.updated_at,m.status,m.pinned,
      m.expires_at IS NULL OR m.expires_at>statement_timestamp(),s.id,s.memory_authorization_event_id,
      retention.days=0 OR s.created_at>statement_timestamp()-make_interval(days=>retention.days)) ORDER BY m.memory_id)
    FROM relevant m LEFT JOIN messages s ON s.id=m.source_message_id),
   (SELECT jsonb_agg(jsonb_build_array(e.id,e.authorization_event_id,e.expires_at IS NULL OR e.expires_at>statement_timestamp(),
      c.kind='private' AND EXISTS(SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=s.id AND j.source_recalled),
      retention.days=0 OR s.created_at>statement_timestamp()-make_interval(days=>retention.days)) ORDER BY e.id)
    FROM relevant m JOIN memory_fact_sources e ON e.memory_id=m.memory_id JOIN messages s ON s.id=e.message_id)
 )::text)
 FROM target c CROSS JOIN retention`, conv, in.BotID, in.Kind, in.TargetID, in.UserID, job.ID, claim).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return version, err
}

func (r *Repo) CoreMemories(ctx context.Context, in contracts.ProfileRequest) ([]domain.Memory, error) {
	return r.coreMemories(ctx, in, 0, false)
}

func (r *Repo) IntentCoreFacts(ctx context.Context, in contracts.ProfileRequest, triggerID int64) ([]contracts.IntentCoreFact, error) {
	if in.Kind != "group" || triggerID <= 0 {
		return nil, nil
	}
	rows, err := r.coreMemories(ctx, in, triggerID, false)
	if err != nil {
		return nil, err
	}
	facts := make([]contracts.IntentCoreFact, 0, len(rows))
	for _, item := range rows {
		facts = append(facts, contracts.IntentCoreFact{
			IntentFact: contracts.IntentFact{ID: item.ID, Content: item.Content, UpdatedAt: item.UpdatedAt, SourceMessageID: item.SourceMessageID},
			Kind:       string(item.SubjectType), AuthorizationVersion: item.AuthorizationVersion,
		})
	}
	return facts, nil
}

func (r *Repo) coreMemories(ctx context.Context, in contracts.ProfileRequest, triggerID int64, groupOnly bool) ([]domain.Memory, error) {
	conversation, err := uuid.Parse(in.ConversationID)
	if err != nil {
		return nil, nil
	}
	if in.UserID <= 0 || in.UserID == in.BotID || in.Kind == "private" && in.UserID != in.TargetID {
		return nil, nil
	}
	relationship := memory.And(memory.SubjectType(string(domain.SubjectRelationship)), memory.SubjectID(fmt.Sprintf("%d:%d", in.BotID, in.UserID)),
		memory.Or(memory.EvidenceKind(string(domain.EvidenceSelfReport)),
			memory.And(memory.Origin(string(domain.OriginManual)), memory.ApprovedByNEQ(""))))
	agent := memory.And(memory.SubjectType(string(domain.SubjectAgent)), memory.SubjectID(strconv.FormatInt(in.BotID, 10)))
	subjects := []predicate.Memory{relationship}
	if triggerID == 0 {
		subjects = append(subjects, agent)
	}
	if in.Kind == "group" {
		subjects = append(subjects, memory.And(memory.SubjectType(string(domain.SubjectGroup)), memory.SubjectID(strconv.FormatInt(in.TargetID, 10))))
	}
	if groupOnly {
		if in.Kind != "group" {
			return nil, nil
		}
		subjects = subjects[len(subjects)-1:]
	}
	nodes, err := r.visibleMemoriesForTrigger(domain.SearchRequest{
		BotID: in.BotID, Kind: in.Kind, TargetID: in.TargetID, ConversationID: in.ConversationID,
		ReplyJob: contracts.ReplyJobFrom(ctx),
	}, triggerID).Where(memory.SourceConversationID(conversation), memory.VisibilityNEQ(string(domain.VisibilityBotShared)), memory.Or(subjects...),
		func(sel *entsql.Selector) {
			columns := sel.SelectedColumns()
			sel.SelectExpr(entsql.Expr("DISTINCT ON (" + sel.C(memory.FieldSubjectType) + ") " + columns[0])).
				AppendSelect(columns[1:]...)
		}).Order(ent.Asc(memory.FieldSubjectType), ent.Desc(memory.FieldPinned, memory.FieldConfidence, memory.FieldUpdatedAt),
		ent.Asc(memory.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	bySubject := make(map[domain.SubjectType]*ent.Memory, len(nodes))
	for _, row := range nodes {
		bySubject[domain.SubjectType(*row.SubjectType)] = row
	}
	rows := make([]*ent.Memory, 0, len(nodes))
	for _, subject := range []domain.SubjectType{domain.SubjectRelationship, domain.SubjectAgent, domain.SubjectGroup} {
		if row := bySubject[subject]; row != nil {
			rows = append(rows, row)
		}
	}

	return r.projectVisibleFacts(ctx, rows)
}

func (r *Repo) QueueCurrentLearning(ctx context.Context, in contracts.LearningRequest) (bool, error) {
	conversation, convErr := uuid.Parse(in.ConversationID)
	claim, claimErr := uuid.Parse(in.ClaimToken)
	if convErr != nil || claimErr != nil || in.BotID <= 0 || in.UserID <= 0 || in.UserID == in.BotID ||
		in.TargetID <= 0 || in.JobID <= 0 || in.Kind != "group" && in.Kind != "private" || in.Kind == "private" && in.TargetID != in.UserID {
		return false, nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if allowed, err := lockExtractionSettings(ctx, tx, in.SettingsRevision); err != nil || !allowed {
		return false, err
	}
	var seen string
	err = tx.QueryRow(ctx, `SELECT id::text FROM conversations WHERE id=$1 AND bot_id=$2 AND kind=$3 AND target_id=$4 FOR KEY SHARE`,
		conversation, in.BotID, in.Kind, in.TargetID).Scan(&seen)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := scopeinfra.LockMemoryAuthorization(ctx, tx, in.BotID, in.Kind, in.TargetID); err != nil {
		return false, err
	}
	event, authorized, err := scopeinfra.ResolveMemoryAuthorizationInTx(ctx, tx, in.BotID, in.Kind, in.TargetID)
	if err != nil || !authorized || event <= 0 {
		return false, err
	}
	var valid bool
	err = tx.QueryRow(ctx, `
 WITH source AS (
  SELECT s.id,s.bot_id,c.id AS conversation_id,c.kind,c.target_id,s.memory_authorization_event_id AS generation
  FROM message_jobs j JOIN messages s ON s.id=j.incoming_message_id
  JOIN conversations c ON c.id=s.conversation_id AND c.bot_id=s.bot_id
  WHERE j.id=$1 AND j.claim_token=$2 AND j.source_kind='incoming' AND j.status='processing' AND j.lease_expires_at>clock_timestamp()
  AND NOT j.source_recalled AND s.bot_id=$3 AND c.id=$4 AND c.kind=$5 AND c.target_id=$6
  AND s.direction='incoming' AND s.control_kind='' AND s.sender_id=$7 AND s.memory_authorization_event_id=$8
  AND (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM group_source_recalls g
    WHERE g.bot_id=c.bot_id AND g.group_id=c.target_id AND g.platform_message_id=s.platform_message_id AND g.sender_id=s.sender_id))
  AND (c.kind<>'private' OR NOT EXISTS(SELECT 1 FROM private_source_recalls g
    WHERE g.bot_id=c.bot_id AND g.peer_id=c.target_id AND g.platform_message_id=s.platform_message_id))
  FOR SHARE OF j,s
 ), queued AS (
  INSERT INTO memory_extraction_jobs(id,bot_id,conversation_id,scope_type,scope_id,message_id,authorization_event_id,next_run_at,expedited)
  SELECT gen_random_uuid(),bot_id,conversation_id,kind,target_id,id,generation,clock_timestamp(),true FROM source
  ON CONFLICT(message_id) WHERE message_id IS NOT NULL DO UPDATE SET
    expedited=true, next_run_at=CASE WHEN memory_extraction_jobs.attempts=0 THEN clock_timestamp() ELSE memory_extraction_jobs.next_run_at END,
    updated_at=clock_timestamp()
  WHERE memory_extraction_jobs.status='pending' AND NOT memory_extraction_jobs.expedited
  AND memory_extraction_jobs.authorization_event_id=EXCLUDED.authorization_event_id
  RETURNING id
 )
 SELECT EXISTS(SELECT 1 FROM queued) OR EXISTS(
  SELECT 1 FROM source s JOIN memory_extraction_jobs e ON e.message_id=s.id AND e.authorization_event_id=s.generation
  WHERE e.status IN ('pending','processing','done'))`,
		in.JobID, claim, in.BotID, conversation, in.Kind, in.TargetID, in.UserID, event).Scan(&valid)
	if err != nil {
		return false, err
	}
	return valid, tx.Commit(ctx)
}

// PreviewCoreSnapshot reads current scoped memory without a job lease, cache or usage updates.
// PreviewCoreSnapshot 读取当前作用域可用的记忆，不需要任务租约、缓存或用量写入。
func (r *Repo) PreviewCoreSnapshot(ctx context.Context, in contracts.ProfileRequest, triggerID int64, personal, group bool) (contracts.CoreSnapshot, error) {
	var out contracts.CoreSnapshot
	if personal {
		var err error
		out.Personal, err = r.PersonalProfile(ctx, in)
		if err != nil {
			return contracts.CoreSnapshot{}, err
		}
	}
	if group {
		records, err := r.coreMemories(ctx, in, triggerID, true)
		if err != nil {
			return contracts.CoreSnapshot{}, err
		}
		for _, item := range records {
			out.Memories = append(out.Memories, contracts.RecallItem{
				MemoryID: item.ID, Content: item.Content, SubjectType: string(item.SubjectType), SubjectID: item.SubjectID,
				SourceMessageID: item.SourceMessageID, SourceSenderID: item.SourceSenderID,
				UpdatedAt: item.UpdatedAt, AuthorizationVersion: item.AuthorizationVersion, Memory: item,
			})
		}
	}
	return out, nil
}
