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

const profileExplicitEvidence = `COALESCE(m.structured_content->'explicit_request_sources' @> jsonb_build_array(f.message_id),false)`

// allProfileRows projects profile membership and evidence from the unified store.
// allProfileRows 从统一记忆库投影档案成员及其证据。
const allProfileRows = `(SELECT m.memory_id AS id, m.bot_id, m.source_sender_id AS user_id,
 f.message_id AS source_message_id,m.source_conversation_id,f.authorization_event_id,m.category AS predicate,m.content,COALESCE(NULLIF(m.structured_content->>'value',''),m.content) AS value,
 COALESCE((m.structured_content->>'portable')::boolean,false) AS portable,
 COALESCE((m.structured_content->>'protected')::boolean,false) OR m.category IN ('address','reply_style') AS protected,
 (m.origin='extraction' AND COALESCE(m.evidence_kind,'')<>'self_report') AS observation_only,
 COALESCE(m.structured_content->>'confirmation'='pending',false) AS disputed,
 m.status AS status,m.status='deleted' AS forget,m.created_at,m.archived_at,
 CASE WHEN m.status='superseded' THEN m.updated_at END AS superseded_at,
 f.expires_at,m.pinned,m.updated_at AS lifecycle_at,m.purge_after,m.archive_reason,
 m.maintenance_reviewed_at,m.recall_count,m.last_recalled_at,m.effective_use_count,m.last_effective_use_at,m.xmin,
 COALESCE(m.evidence_kind,'') AS evidence_kind
 FROM memories m JOIN LATERAL (
 SELECT f.message_id,f.authorization_event_id,f.expires_at FROM memory_fact_sources f` + factSourceJoins + `
 WHERE f.memory_id=m.memory_id AND s.bot_id=m.bot_id AND s.sender_id=m.source_sender_id
 AND c.id=m.source_conversation_id
 ` + learningDisplayPredicate + `
 ORDER BY COALESCE((true` + factSourceConditions + `),false) DESC, (f.message_id=m.source_message_id) DESC, f.message_id LIMIT 1
 ) f ON true
 WHERE m.subject_type='user' AND m.subject_id=m.source_sender_id::text
 AND m.structured_content @> '{"profile":true}')`

const profileRows = `(SELECT * FROM ` + allProfileRows + ` profile WHERE NOT disputed)`

const profileEvidenceJoins = ` JOIN messages s ON s.id=f.source_message_id AND s.conversation_id=f.source_conversation_id AND s.memory_authorization_event_id=f.authorization_event_id` + memoryEvidenceScopeJoins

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
 SELECT f.id, f.predicate, f.value, f.content, f.evidence_kind, false AS portable, f.created_at, GREATEST(f.created_at,f.lifecycle_at) AS updated_at, f.source_message_id
 FROM target, ` + profileRows + ` f` + profileEvidenceJoins + `
 WHERE f.bot_id=$1 AND f.user_id=$2 AND s.bot_id=f.bot_id AND s.sender_id=f.user_id
 AND f.status='active' AND NOT f.observation_only
 AND c.id=target.id
 ` + factSourceConditions + `
), visible_profile AS (
 SELECT id,predicate,value,content,evidence_kind,portable,created_at,updated_at,source_message_id FROM eligible
 ORDER BY created_at DESC,source_message_id DESC,id LIMIT 8
)`

func (r *Repo) PersonalProfile(ctx context.Context, in contracts.ProfileRequest) ([]contracts.ProfileItem, error) {
	conversation, err := uuid.Parse(in.ConversationID)
	if err != nil || in.BotID <= 0 || in.UserID <= 0 || in.UserID == in.BotID || in.TargetID <= 0 || (in.Kind != "group" && in.Kind != "private") {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, currentProfile+` SELECT id,predicate,value,content,evidence_kind,portable,created_at,updated_at,source_message_id FROM visible_profile ORDER BY predicate,created_at DESC,id`,
		in.BotID, in.UserID, in.Kind, in.TargetID, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contracts.ProfileItem
	for rows.Next() {
		var item contracts.ProfileItem
		if err := rows.Scan(&item.ID, &item.Predicate, &item.Value, &item.Content, &item.EvidenceKind, &item.Portable, &item.CreatedAt, &item.UpdatedAt, &item.SourceMessageID); err != nil {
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
