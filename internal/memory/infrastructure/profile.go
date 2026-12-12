package infrastructure

import (
	"context"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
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

const profileExplicitEvidence = `(COALESCE((m.structured_content->>'explicit')::boolean,false) AND f.message_id=m.source_message_id
 OR COALESCE(m.structured_content->'explicit_sources' @> jsonb_build_array(f.message_id),false))`

// profileRows projects profile membership and evidence from the unified store.
// profileRows 从统一记忆库投影档案成员及其证据。
const profileRows = `(SELECT m.memory_id AS id, m.bot_id, m.source_sender_id AS user_id,
 f.message_id AS source_message_id,m.source_conversation_id,f.authorization_event_id,m.category AS predicate,COALESCE(NULLIF(m.structured_content->>'value',''),m.content) AS value,
 COALESCE((m.structured_content->>'portable')::boolean,false) AS portable,
 f.explicit,
 COALESCE((m.structured_content->>'protected')::boolean,false) OR m.category IN ('address','reply_style') AS protected,
 (m.origin='extraction' AND COALESCE(m.evidence_kind,'')<>'self_report'
   OR m.status='candidate' AND NOT COALESCE((m.structured_content->>'admissible')::boolean,false)) AS observation_only,
 m.status AS status,m.status='deleted' AS forget,m.created_at,m.archived_at,
 CASE WHEN m.status='superseded' THEN m.updated_at END AS superseded_at,
 f.expires_at,m.pinned,m.updated_at AS lifecycle_at,m.purge_after,m.archive_reason,
 m.maintenance_reviewed_at,m.recall_count,m.last_recalled_at,m.effective_use_count,m.last_effective_use_at,m.xmin,
 COALESCE(m.evidence_kind,'') AS evidence_kind
 FROM memories m JOIN LATERAL (
 SELECT f.message_id,f.authorization_event_id,f.expires_at,` + profileExplicitEvidence + ` AS explicit FROM memory_fact_sources f` + factSourceJoins + `
 WHERE f.memory_id=m.memory_id AND s.bot_id=m.bot_id AND s.sender_id=m.source_sender_id
 AND c.id=m.source_conversation_id
 ` + learningDisplayPredicate + `
 ORDER BY COALESCE((true` + factSourceConditions + `),false) DESC, explicit DESC, (f.message_id=m.source_message_id) DESC, f.message_id LIMIT 1
 ) f ON true
 WHERE m.structured_content @> '{"profile":true}'
 AND COALESCE(m.structured_content->>'confirmation','')<>'pending')`

const profileEvidenceJoins = ` JOIN messages s ON s.id=f.source_message_id AND s.conversation_id=f.source_conversation_id AND s.memory_authorization_event_id=f.authorization_event_id` + memoryEvidenceScopeJoins

// profileAdmission tests whether enough authorized replies were actually delivered to build a profile.
// profileAdmission 检查是否已实际送达足够的获准回复，可据此建立档案。
func profileAdmission(botID, userID, scopeKind, conversationID string) string {
	return `EXISTS (
    SELECT 1 FROM messages s` + profileScopeJoins + `
    WHERE s.bot_id=` + botID + ` AND s.sender_id=` + userID + ` AND s.direction='incoming' AND s.control_kind=''
    AND s.memory_authorization_event_id IS NOT NULL AND (c.kind='group' OR c.target_id=` + userID + `)
    AND c.kind=` + scopeKind + ` AND c.id=` + conversationID + `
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
 SELECT f.id, f.predicate, f.value, f.evidence_kind, false AS portable, f.explicit, f.created_at, GREATEST(f.created_at,f.lifecycle_at) AS updated_at, f.source_message_id, c.id=target.id AS local
 FROM target, ` + profileRows + ` f` + profileEvidenceJoins + `
 WHERE f.bot_id=$1 AND f.user_id=$2 AND s.bot_id=f.bot_id AND s.sender_id=f.user_id
 AND f.archived_at IS NULL AND f.superseded_at IS NULL AND NOT f.forget AND NOT f.observation_only
 AND c.id=target.id
 ` + factSourceConditions + `
), admitted AS (
 SELECT * FROM eligible WHERE explicit OR ` + profileAdmission("$1", "$2", "$3", "$5::uuid") + `
), dedup AS (
 SELECT DISTINCT ON (predicate,lower(btrim(value))) *
 FROM admitted ORDER BY predicate,lower(btrim(value)),local DESC,(evidence_kind='self_report') DESC,created_at DESC,source_message_id DESC,id
), visible_profile AS (
 SELECT id,predicate,value,evidence_kind,portable,created_at,updated_at,source_message_id FROM dedup
 ORDER BY created_at DESC,source_message_id DESC,id LIMIT 8
)`

func (r *Repo) PersonalProfile(ctx context.Context, in contracts.ProfileRequest) ([]contracts.ProfileItem, error) {
	conversation, err := uuid.Parse(in.ConversationID)
	if err != nil || in.BotID <= 0 || in.UserID <= 0 || in.UserID == in.BotID || in.TargetID <= 0 || (in.Kind != "group" && in.Kind != "private") {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, currentProfile+` SELECT id,predicate,value,evidence_kind,portable,created_at,updated_at,source_message_id FROM visible_profile ORDER BY predicate,created_at DESC,id`,
		in.BotID, in.UserID, in.Kind, in.TargetID, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contracts.ProfileItem
	for rows.Next() {
		var item contracts.ProfileItem
		if err := rows.Scan(&item.ID, &item.Predicate, &item.Value, &item.EvidenceKind, &item.Portable, &item.CreatedAt, &item.UpdatedAt, &item.SourceMessageID); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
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
