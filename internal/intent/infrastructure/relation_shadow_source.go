package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

var (
	ErrRelationShadowUnavailable = errors.New("relation shadow: source unavailable or unauthorized")
	ErrRelationShadowStale       = errors.New("relation shadow: trigger or interaction snapshot expired")
)

const relationShadowFreshness = 90 * time.Second

// RelationShadowSource identifies a single stored group trigger and its owner.
type RelationShadowSource = contracts.InteractionQuery

// ReadRelationShadowSource reads one explicitly authorized group window in a
// single snapshot and fences it against policy changes before handing it back.
func (r *DecisionsRepo) ReadRelationShadowSource(ctx context.Context, source RelationShadowSource, age time.Duration, limit int) (domain.Input, []contracts.InteractionSnapshot, error) {
	if source.Kind != "group" {
		return domain.Input{}, nil, ErrRelationShadowUnavailable
	}
	return r.readRelationSource(ctx, source, age, limit, relationShadowScopeSQL)
}

func (r *DecisionsRepo) ReadGroupParticipationSource(ctx context.Context, source RelationShadowSource, age time.Duration, limit int) (domain.Input, []contracts.InteractionSnapshot, error) {
	return r.readRelationSource(ctx, source, age, limit, groupParticipationScopeSQL)
}

func (r *DecisionsRepo) readRelationSource(ctx context.Context, source RelationShadowSource, age time.Duration, limit int, scopeSQL string) (domain.Input, []contracts.InteractionSnapshot, error) {
	id, err := uuid.Parse(source.ConversationID)
	if err != nil || !validInteractionQuery(source) || age <= 0 || limit <= 0 || limit > 65536 || scopeSQL == relationShadowScopeSQL && (age > 10*time.Minute || limit > 25) {
		return domain.Input{}, nil, ErrRelationShadowUnavailable
	}
	source.ConversationID = id.String()
	if scopeSQL == groupParticipationScopeSQL {
		var authorized bool
		err := r.pool.QueryRow(ctx, "SELECT true"+scopeSQL, source.CurrentMessageRowID, source.ConversationID,
			source.BotID, source.TargetID, source.OwnerSenderID, source.Kind).Scan(&authorized)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Input{}, nil, ErrRelationShadowUnavailable
		}
		if err != nil {
			return domain.Input{}, nil, err
		}
		if err := r.recoverInteractionReceipts(ctx, source.ConversationID, source.OwnerSenderID); err != nil {
			return domain.Input{}, nil, err
		}
		if err := r.recoverInteractionState(ctx, source.ConversationID, source.OwnerSenderID); err != nil {
			return domain.Input{}, nil, err
		}
	}
	in, active, fence, err := r.readRelationShadowSource(ctx, source, age, limit, scopeSQL)
	if err != nil {
		return domain.Input{}, nil, err
	}
	if err := r.verifyRelationShadowSource(ctx, source, fence, scopeSQL); err != nil {
		return domain.Input{}, nil, err
	}
	return in, active, nil
}

type relationShadowFence struct {
	permit               string
	version, retention   int64
	triggerAt, expiresAt time.Time
}

// Keep explicit group opt-in separate from the account-wide group template.
const relationShadowScopeSQL = ` FROM messages m
 JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
 JOIN scope_policies p ON p.bot_id=c.bot_id AND p.scope_type='group' AND p.scope_id=c.target_id
 WHERE m.id=$1 AND m.conversation_id=$2 AND m.bot_id=$3 AND c.target_id=$4 AND c.kind=$6 AND c.kind='group'
 AND m.sender_id=$5 AND m.direction='incoming' AND m.control_kind=''
 AND p.enabled AND p.store_messages AND p.allow_history_read AND p.updated_at<=m.created_at`

const groupParticipationScopeSQL = ` FROM messages m
 JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
 ` + interactionPolicySQL + `
 WHERE m.id=$1 AND m.conversation_id=$2 AND m.bot_id=$3 AND c.target_id=$4 AND c.kind=$6
 AND (c.kind='group' OR c.target_id=m.sender_id) AND p.reply_mode='intent_based'
 AND m.sender_id=$5 AND m.direction='incoming' AND m.control_kind='' AND p.updated_at<=m.created_at
 AND NOT EXISTS (SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=m.id AND j.source_recalled)`

const relationShadowRetentionSQL = `COALESCE((SELECT retention_revision FROM intent_stream_heads WHERE bot_id=m.bot_id),0)`

// Extract only the segment facts the projection uses, preserving order and
// normalizing numeric QQ wire IDs without transferring attachment payloads.
const relationShadowSegmentsSQL = `(SELECT COALESCE(jsonb_agg(jsonb_build_object('Type',s->>'type','Data',
 CASE s->>'type' WHEN 'text' THEN jsonb_build_object('text',s->'data'->>'text')
 WHEN 'at' THEN jsonb_build_object('qq',s->'data'->>'qq')
 WHEN 'record' THEN jsonb_build_object('` + media.TranscriptMarker + `',COALESCE(s->'data'->>'` + media.TranscriptMarker + `',''))
 WHEN 'reply' THEN jsonb_build_object('id',s->'data'->>'id') ELSE '{}'::jsonb END) ORDER BY ord),'[]'::jsonb)
 FROM jsonb_array_elements(m.segments) WITH ORDINALITY AS parts(s,ord))`

func (r *DecisionsRepo) readRelationShadowSource(ctx context.Context, source RelationShadowSource, age time.Duration, limit int, scopeSQL string) (domain.Input, []contracts.InteractionSnapshot, relationShadowFence, error) {
	var in domain.Input
	var fence relationShadowFence
	tx, err := r.pool.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return in, nil, fence, err
	}
	defer tx.Rollback()
	var dbNow time.Time
	err = tx.QueryRowContext(ctx, `SELECT m.created_at,statement_timestamp(),p.send_permit_instance,p.version,`+relationShadowRetentionSQL+scopeSQL,
		source.CurrentMessageRowID, source.ConversationID, source.BotID, source.TargetID, source.OwnerSenderID, source.Kind).
		Scan(&fence.triggerAt, &dbNow, &fence.permit, &fence.version, &fence.retention)
	if errors.Is(err, sql.ErrNoRows) {
		return in, nil, fence, ErrRelationShadowUnavailable
	}
	if err != nil {
		return in, nil, fence, err
	}
	freshness := relationShadowFreshness
	if scopeSQL == groupParticipationScopeSQL {
		freshness = domain.GroupParticipationFreshness
	}
	fence.expiresAt = fence.triggerAt.Add(freshness)
	if fence.triggerAt.After(dbNow) || !dbNow.Before(fence.expiresAt) {
		return in, nil, fence, ErrRelationShadowStale
	}

	var asOf any = fence.triggerAt
	if scopeSQL == groupParticipationScopeSQL {
		asOf = nil
	}
	active, err := readActiveInteractions(ctx, tx, contracts.InteractionQuery(source), asOf, scopeSQL == groupParticipationScopeSQL)
	if err != nil {
		return domain.Input{}, nil, fence, err
	}
	anchors := map[int64]int64{}
	if scopeSQL == groupParticipationScopeSQL {
		for _, interaction := range active {
			for _, receipt := range interaction.CompletedTurns {
				anchors[receipt.ReplyMessageRowID] = receipt.SourceMessageRowID
				for _, row := range receipt.SupplementMessageRowIDs {
					anchors[row] = row
				}
			}
		}
	}
	quoted, err := json.Marshal(anchors)
	if err != nil {
		return in, nil, fence, err
	}

	rows, err := tx.QueryContext(ctx, `WITH quoted AS (
 SELECT reply.id AS reply_id,anchor.value::bigint AS source_id
 FROM messages trigger
 JOIN LATERAL jsonb_array_elements(trigger.segments) segment ON segment->>'type'='reply'
 JOIN messages reply ON reply.conversation_id=trigger.conversation_id AND reply.bot_id=trigger.bot_id
  AND reply.platform_message_id::text=segment#>>'{data,id}'
 LEFT JOIN LATERAL jsonb_each_text($7::jsonb) anchor ON anchor.key=reply.id::text
 WHERE trigger.id=$1 AND reply.id<trigger.id AND reply.created_at<=trigger.created_at
   AND reply.control_kind='' AND (reply.direction='incoming' OR reply.sent_status='sent')
   AND NOT EXISTS (SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=reply.id AND j.source_recalled)
   AND ($8 OR anchor.key IS NOT NULL)
   AND NOT EXISTS (SELECT 1 FROM messages duplicate WHERE duplicate.conversation_id=reply.conversation_id
    AND duplicate.bot_id=reply.bot_id AND duplicate.platform_message_id=reply.platform_message_id AND duplicate.id<>reply.id)
 ORDER BY reply.id
 LIMIT 8
), selected AS MATERIALIZED (
 SELECT id FROM messages WHERE id=$1
 UNION SELECT reply_id FROM quoted
 UNION SELECT source_id FROM quoted
 UNION SELECT key::bigint FROM jsonb_each_text($7::jsonb)
 UNION SELECT value::bigint FROM jsonb_each_text($7::jsonb)
 UNION (SELECT id FROM messages WHERE conversation_id=$2 AND bot_id=$3 AND id<$1 AND created_at BETWEEN $4 AND $5
  AND control_kind='' AND (direction='incoming' OR sent_status='sent')
  AND NOT EXISTS(SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=messages.id AND j.source_recalled)
  ORDER BY created_at DESC,id DESC LIMIT $6)
 ) SELECT m.id,m.sender_id,COALESCE(m.platform_message_id,0),m.created_at,
 CASE WHEN shared.blocked THEN '' ELSE m.text_content END,
 CASE WHEN shared.blocked THEN '[]'::jsonb ELSE `+relationShadowSegmentsSQL+` END
 FROM selected JOIN messages m USING(id)
 CROSS JOIN LATERAL (SELECT EXISTS(SELECT 1 FROM agent_outbound_messages o
   WHERE o.id=m.outbound_id AND `+memory.SharedPreferenceOutputSQL+`) AS blocked) shared
 WHERE m.conversation_id=$2 AND m.bot_id=$3 AND ($9::bigint=0 OR m.sender_id IN ($3,$9))
  AND (m.id=$1 OR NOT $8 OR (
   `+replyHistoryRetainedSQL+` AND
   ($9::bigint<>0 OR NOT EXISTS (SELECT 1 FROM group_source_recalls recall
     WHERE recall.bot_id=m.bot_id AND recall.group_id=$10 AND recall.platform_message_id=m.platform_message_id AND recall.sender_id=m.sender_id))
   AND ($9::bigint=0 OR NOT EXISTS (SELECT 1 FROM private_source_recalls recall
      WHERE recall.bot_id=m.bot_id AND recall.peer_id=$9 AND recall.platform_message_id=m.platform_message_id))
  ))
 ORDER BY m.created_at,m.id`, source.CurrentMessageRowID, source.ConversationID, source.BotID,
		fence.triggerAt.Add(-age), fence.triggerAt, limit, quoted, scopeSQL == groupParticipationScopeSQL, privateInteractionPeer(source), source.TargetID)
	if err != nil {
		return in, nil, fence, err
	}
	defer rows.Close()
	in.Task = domain.Task{BotID: source.BotID, Kind: source.Kind, TargetID: source.TargetID, ConversationID: source.ConversationID}
	in.Policy = scope.Policy{Enabled: true, StoreMessages: true, AllowHistoryRead: true}
	for rows.Next() {
		var msg domain.Message
		var raw []byte
		if err := rows.Scan(&msg.RowID, &msg.SenderID, &msg.MessageID, &msg.CreatedAt, &msg.Text, &raw); err != nil {
			return domain.Input{}, nil, fence, err
		}
		if err := json.Unmarshal(raw, &msg.Segments); err != nil {
			return domain.Input{}, nil, fence, err
		}
		msg.IsBot = msg.SenderID == source.BotID
		if msg.RowID == source.CurrentMessageRowID {
			in.Task.Message = msg
		} else {
			in.Recent = append(in.Recent, msg)
		}
	}
	if err := rows.Err(); err != nil {
		return domain.Input{}, nil, fence, err
	}
	rows.Close()
	if in.Task.Message.RowID == 0 {
		return domain.Input{}, nil, fence, ErrRelationShadowUnavailable
	}
	if scopeSQL != groupParticipationScopeSQL {
		for _, snapshot := range active {
			fence.expiresAt = minTime(fence.expiresAt, snapshot.ExpiresAt)
		}
	}
	if !dbNow.Before(fence.expiresAt) {
		return domain.Input{}, nil, fence, ErrRelationShadowStale
	}
	return in, active, fence, tx.Commit()
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func (r *DecisionsRepo) verifyRelationShadowSource(ctx context.Context, source RelationShadowSource, fence relationShadowFence, scopeSQL string) error {
	var fresh bool
	err := r.pool.QueryRow(ctx, `SELECT statement_timestamp()<$11`+scopeSQL+`
 AND p.send_permit_instance=$7 AND p.version=$8 AND `+relationShadowRetentionSQL+`=$9 AND m.created_at=$10`,
		source.CurrentMessageRowID, source.ConversationID, source.BotID, source.TargetID, source.OwnerSenderID, source.Kind,
		fence.permit, fence.version, fence.retention, fence.triggerAt, fence.expiresAt).Scan(&fresh)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRelationShadowUnavailable
	}
	if err == nil && !fresh {
		return ErrRelationShadowStale
	}
	return err
}

func privateInteractionPeer(source RelationShadowSource) int64 {
	if source.Kind == "private" {
		return source.TargetID
	}
	return 0
}
