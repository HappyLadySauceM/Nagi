package infrastructure

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

const profileRecallCheck = `
 AND (c.kind<>'group' OR NOT EXISTS(
    SELECT 1 FROM group_source_recalls recall
    WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id
    AND recall.platform_message_id=s.platform_message_id AND recall.sender_id=s.sender_id))`

const profileScopeJoins = `
 JOIN conversations c ON c.id=s.conversation_id AND c.bot_id=s.bot_id
 LEFT JOIN scope_policies direct ON direct.bot_id=c.bot_id AND direct.scope_type=c.kind AND direct.scope_id=c.target_id
 LEFT JOIN scope_policies template ON template.bot_id=c.bot_id AND template.scope_type=c.kind AND template.scope_id=0`

const profileScopeAuthorized = `
 AND COALESCE(direct.enabled,template.enabled,false)
 AND COALESCE(direct.store_messages,template.store_messages,false)
 AND COALESCE(direct.allow_memory_write,template.allow_memory_write,false)
 AND COALESCE(direct.allow_memory_read,template.allow_memory_read,false)
 AND COALESCE(direct.reply_mode,template.reply_mode,'observe_only')<>'observe_only'
 AND s.memory_authorization_event_id=CASE WHEN direct.bot_id IS NOT NULL THEN direct.memory_authorization_event_id ELSE
 GREATEST(template.memory_authorization_event_id, (SELECT max(e.id) FROM scope_memory_authorization_events e
 WHERE e.bot_id=c.bot_id AND e.scope_type=c.kind AND e.scope_id=c.target_id AND e.event_kind='removed')) END
 AND (COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0)=0
 OR s.created_at>statement_timestamp()-make_interval(days=>COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0)))`

const profileInteraction = ` AND EXISTS(SELECT 1 FROM message_jobs j JOIN agent_outbound_messages o ON o.job_id=j.id
     WHERE j.incoming_message_id=s.id AND NOT j.source_recalled AND o.status='sent'
     AND o.bot_id=s.bot_id AND o.conversation_id=c.id AND o.target_kind=c.kind AND o.target_id=c.target_id)`

// storeProfileObservation is called under the memory mutation and extraction source locks.
// storeProfileObservation 由同时持有记忆变更锁与提取来源授权锁的调用方执行。
func (r *Repo) storeProfileObservation(ctx context.Context, tx *db.Tx, scope domain.ExtractionScope, candidate domain.Memory) error {
	if candidate.ProfileProposal == nil || candidate.SubjectType != domain.SubjectUser || candidate.ReviewReason != "" || candidate.Confidence < 0.8 {
		return nil
	}
	actual, sender, text, expires, err := factSourceState(ctx, tx, scope.BotID, candidate.SourceMessageID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if actual != scope || !sourceMatchesExtractionScope(candidate, actual, sender) {
		return nil
	}
	observation, ok := domain.VerifiedProfile(text, *candidate.ProfileProposal)
	if !ok {
		return nil
	}
	if scope.ScopeType != "group" {
		observation.Portable = false
	}
	allowed, err := r.canStoreProfileObservation(ctx, tx, scope, candidate.SourceMessageID, sender, observation)
	if err != nil || !allowed {
		return err
	}
	var inserted bool
	err = tx.QueryRow(ctx, `WITH inserted AS (
 INSERT INTO personal_profile_observations(bot_id,user_id,source_message_id,authorization_event_id,predicate,value,portable,explicit,forget,created_at,expires_at,superseded_at)
 SELECT s.bot_id,s.sender_id,s.id,s.memory_authorization_event_id,$4,$5,$6,$7,$8,s.created_at,$9,
 CASE WHEN NOT $8 AND EXISTS(
    SELECT 1 FROM personal_profile_observations newer JOIN messages n ON n.id=newer.source_message_id
    WHERE newer.bot_id=s.bot_id AND newer.user_id=s.sender_id AND newer.predicate=$4
    AND (newer.created_at,newer.source_message_id)>(s.created_at,s.id)
    AND ((newer.portable AND $6) OR (NOT newer.portable AND NOT $6 AND n.conversation_id=s.conversation_id))
    AND ((newer.forget AND lower(newer.value)=lower($5)) OR (NOT newer.forget AND $4<>'interest'))) THEN statement_timestamp() END
 FROM messages s`+profileScopeJoins+`
 WHERE s.id=$1 AND s.bot_id=$2 AND s.memory_authorization_event_id=$3
 AND s.created_at>=(SELECT applied_at FROM schema_migrations WHERE version=20261206170000)`+profileScopeAuthorized+profileRecallCheck+`
 ON CONFLICT(source_message_id,predicate,value) DO NOTHING
 RETURNING *
 ), superseded AS (
 UPDATE personal_profile_observations older SET superseded_at=statement_timestamp()
 FROM inserted newer, messages old_source
 WHERE older.bot_id=newer.bot_id AND older.user_id=newer.user_id AND older.predicate=newer.predicate
 AND older.source_message_id=old_source.id AND older.superseded_at IS NULL AND NOT older.forget
 AND (older.created_at,older.source_message_id)<(newer.created_at,newer.source_message_id)
 AND ((older.portable AND newer.portable) OR (NOT older.portable AND NOT newer.portable AND old_source.conversation_id=$10::uuid))
 AND ((newer.forget AND lower(older.value)=lower(newer.value)) OR (NOT newer.forget AND newer.predicate<>'interest'))
 RETURNING 1
 )
 SELECT EXISTS(SELECT 1 FROM inserted)`,
		candidate.SourceMessageID, scope.BotID, scope.AuthorizationEventID,
		observation.Predicate, observation.Value, observation.Portable, observation.Explicit,
		observation.Forget, memoryNullableTime(expires), scope.ConversationID).Scan(&inserted)
	if err == nil && inserted && observation.Forget {
		err = applyExplicitProfileForget(ctx, tx, scope, sender, observation)
	}
	return err
}

const profileEvidenceJoins = ` JOIN messages s ON s.id=f.source_message_id AND s.memory_authorization_event_id=f.authorization_event_id` + memoryEvidenceScopeJoins

const profileNotSuperseded = `
 AND NOT EXISTS(
    SELECT 1 FROM personal_profile_observations newer JOIN messages n ON n.id=newer.source_message_id
    WHERE newer.bot_id=f.bot_id AND newer.user_id=f.user_id AND newer.predicate=f.predicate
    AND (newer.created_at,newer.source_message_id)>(f.created_at,f.source_message_id)
    AND ((newer.portable AND f.portable) OR (NOT newer.portable AND NOT f.portable AND n.conversation_id=c.id))
    AND ((newer.forget AND lower(newer.value)=lower(f.value)) OR (NOT newer.forget AND f.predicate<>'interest')))`

// profileAdmission tests whether enough authorized replies were actually delivered to build a profile.
// profileAdmission 检查是否已实际送达足够的获准回复，可据此建立档案。
func profileAdmission(botID, userID, scopeKind, conversationID string) string {
	return `EXISTS (
    SELECT 1 FROM messages s` + profileScopeJoins + `
    WHERE s.bot_id=` + botID + ` AND s.sender_id=` + userID + ` AND s.direction='incoming' AND s.control_kind=''
    AND s.memory_authorization_event_id IS NOT NULL AND (c.kind='group' OR c.target_id=` + userID + `)
    AND ((` + scopeKind + `='group' AND c.kind='group') OR c.id=` + conversationID + `)
    ` + profileScopeAuthorized + profileRecallCheck + profileInteraction + `
    HAVING count(*)>=3
    AND min((s.created_at AT TIME ZONE 'Asia/Shanghai')::date)<>max((s.created_at AT TIME ZONE 'Asia/Shanghai')::date))`
}

// currentProfile groups evidence by the current speaker and keeps scope-specific preferences first.
// currentProfile 按当前发言人汇集证据，优先采用当前会话偏好。
var currentProfile = `WITH target AS (
 SELECT c.id,c.kind
 FROM conversations c
 JOIN LATERAL (
    SELECT enabled,allow_memory_read,reply_mode FROM scope_policies p
    WHERE p.bot_id=c.bot_id AND p.scope_type=c.kind AND p.scope_id IN (0,c.target_id)
    ORDER BY p.scope_id DESC LIMIT 1) policy ON policy.enabled AND policy.allow_memory_read AND policy.reply_mode<>'observe_only'
 WHERE c.bot_id=$1 AND c.kind=$3 AND c.target_id=$4 AND c.id=$5::uuid
 AND (c.kind='group' OR c.target_id=$2)
), eligible AS MATERIALIZED (
 SELECT f.id, f.predicate, f.value, f.portable, f.explicit, f.created_at, GREATEST(f.created_at,f.lifecycle_at) AS updated_at, f.source_message_id, c.id=target.id AS local
 FROM target, personal_profile_observations f` + profileEvidenceJoins + `
 WHERE f.bot_id=$1 AND f.user_id=$2 AND s.bot_id=f.bot_id AND s.sender_id=f.user_id
 AND f.archived_at IS NULL AND f.superseded_at IS NULL AND NOT f.forget
 AND (c.id=target.id OR (f.portable AND c.kind='group' AND target.kind='group'))
 ` + factSourceConditions + profileNotSuperseded + `
), admitted AS (
 SELECT * FROM eligible WHERE explicit OR ` + profileAdmission("$1", "$2", "$3", "$5::uuid") + `
), dedup AS (
 SELECT DISTINCT ON (predicate,CASE WHEN predicate='interest' THEN lower(value) ELSE '' END) *
 FROM admitted ORDER BY predicate, CASE WHEN predicate='interest' THEN lower(value) ELSE '' END,
 local DESC,created_at DESC,source_message_id DESC,id
), visible_profile AS (
 SELECT id,predicate,value,portable,created_at,updated_at FROM (
    SELECT dedup.*,row_number() OVER (PARTITION BY predicate ORDER BY local DESC,created_at DESC,source_message_id DESC,id) AS position
    FROM dedup
 ) ranked
 WHERE position<=CASE WHEN predicate='interest' THEN 2 ELSE 1 END
)`

func (r *Repo) PersonalProfile(ctx context.Context, in contracts.ProfileRequest) ([]contracts.ProfileItem, error) {
	conversation, err := uuid.Parse(in.ConversationID)
	if err != nil || in.BotID <= 0 || in.UserID <= 0 || in.UserID == in.BotID || in.TargetID <= 0 || (in.Kind != "group" && in.Kind != "private") {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, currentProfile+` SELECT id,predicate,value,portable,created_at,updated_at FROM visible_profile ORDER BY predicate,created_at DESC,id`,
		in.BotID, in.UserID, in.Kind, in.TargetID, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contracts.ProfileItem
	for rows.Next() {
		var item contracts.ProfileItem
		if err := rows.Scan(&item.ID, &item.Predicate, &item.Value, &item.Portable, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, item := range out {
		r.noteMaintenanceUse(maintenanceUse{id: item.ID, profile: true})
	}
	return out, nil
}

func validateDeliveryProfile(ctx context.Context, tx contracts.DeliveryTransaction, scope contracts.DeliveryScope, read contracts.ReadDependency) (bool, error) {
	var valid bool
	err := tx.QueryRowContext(ctx, currentProfile+`SELECT EXISTS(
 SELECT 1 FROM visible_profile p WHERE p.id=$6::uuid AND p.updated_at=$7
 AND EXISTS(SELECT 1 FROM messages inbound WHERE inbound.id=$8 AND inbound.conversation_id=$5::uuid
     AND inbound.bot_id=$1 AND inbound.sender_id=$2 AND inbound.direction='incoming' AND inbound.control_kind=''))`,
		scope.BotID, read.ProfileUserID, scope.Kind, scope.TargetID, scope.ConversationID, read.ID, read.UpdatedAt, scope.InboundMessageID).Scan(&valid)
	return valid, err
}
