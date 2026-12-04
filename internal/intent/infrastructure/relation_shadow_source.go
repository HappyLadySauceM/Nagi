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
	return r.readRelationSource(ctx, source, age, limit, relationShadowScopeSQL)
}

func (r *DecisionsRepo) ReadGroupParticipationSource(ctx context.Context, source RelationShadowSource, age time.Duration, limit int) (domain.Input, []contracts.InteractionSnapshot, error) {
	return r.readRelationSource(ctx, source, age, limit, groupParticipationScopeSQL)
}

func (r *DecisionsRepo) readRelationSource(ctx context.Context, source RelationShadowSource, age time.Duration, limit int, scopeSQL string) (domain.Input, []contracts.InteractionSnapshot, error) {
	id, err := uuid.Parse(source.ConversationID)
	if err != nil || source.BotID <= 0 || source.GroupID <= 0 || source.OwnerSenderID <= 0 || source.OwnerSenderID == source.BotID || source.CurrentMessageRowID <= 0 || age <= 0 || age > 10*time.Minute || limit <= 0 || limit > 25 {
		return domain.Input{}, nil, ErrRelationShadowUnavailable
	}
	source.ConversationID = id.String()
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
 WHERE m.id=$1 AND m.conversation_id=$2 AND m.bot_id=$3 AND c.target_id=$4 AND c.kind='group'
 AND m.sender_id=$5 AND m.direction='incoming' AND m.control_kind=''
 AND p.enabled AND p.store_messages AND p.allow_history_read AND p.updated_at<=m.created_at`

const groupParticipationScopeSQL = ` FROM messages m
 JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
 JOIN LATERAL (
  SELECT enabled,store_messages,allow_history_read,reply_mode,send_permit_instance,version,updated_at
  FROM scope_policies WHERE bot_id=c.bot_id AND scope_type='group' AND scope_id IN (0,c.target_id)
  ORDER BY scope_id DESC LIMIT 1
 ) p ON p.enabled AND p.store_messages AND p.allow_history_read AND p.reply_mode='intent_based'
 WHERE m.id=$1 AND m.conversation_id=$2 AND m.bot_id=$3 AND c.target_id=$4 AND c.kind='group'
 AND m.sender_id=$5 AND m.direction='incoming' AND m.control_kind='' AND p.updated_at<=m.created_at`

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
		source.CurrentMessageRowID, source.ConversationID, source.BotID, source.GroupID, source.OwnerSenderID).
		Scan(&fence.triggerAt, &dbNow, &fence.permit, &fence.version, &fence.retention)
	if errors.Is(err, sql.ErrNoRows) {
		return in, nil, fence, ErrRelationShadowUnavailable
	}
	if err != nil {
		return in, nil, fence, err
	}
	fence.expiresAt = fence.triggerAt.Add(relationShadowFreshness)
	if fence.triggerAt.After(dbNow) || !dbNow.Before(fence.expiresAt) {
		return in, nil, fence, ErrRelationShadowStale
	}

	rows, err := tx.QueryContext(ctx, `WITH selected AS MATERIALIZED (
 SELECT id FROM messages WHERE id=$1
 UNION ALL (SELECT id FROM messages WHERE conversation_id=$2 AND bot_id=$3 AND id<$1 AND created_at BETWEEN $4 AND $5
  AND control_kind='' AND (direction='incoming' OR sent_status='sent')
  ORDER BY created_at DESC,id DESC LIMIT $6)
 ) SELECT m.id,m.sender_id,COALESCE(m.platform_message_id,0),m.created_at,m.text_content,`+relationShadowSegmentsSQL+`
 FROM selected JOIN messages m USING(id) ORDER BY m.created_at,m.id`, source.CurrentMessageRowID, source.ConversationID, source.BotID,
		fence.triggerAt.Add(-age), fence.triggerAt, limit)
	if err != nil {
		return in, nil, fence, err
	}
	defer rows.Close()
	in.Task = domain.Task{BotID: source.BotID, Kind: "group", TargetID: source.GroupID, ConversationID: source.ConversationID}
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
	active, err := readActiveInteractions(ctx, tx, contracts.InteractionQuery(source), fence.triggerAt)
	if err != nil {
		return domain.Input{}, nil, fence, err
	}
	for _, snapshot := range active {
		fence.expiresAt = minTime(fence.expiresAt, snapshot.ExpiresAt)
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
	err := r.pool.QueryRow(ctx, `SELECT statement_timestamp()<$10`+scopeSQL+`
 AND p.send_permit_instance=$6 AND p.version=$7 AND `+relationShadowRetentionSQL+`=$8 AND m.created_at=$9`,
		source.CurrentMessageRowID, source.ConversationID, source.BotID, source.GroupID, source.OwnerSenderID,
		fence.permit, fence.version, fence.retention, fence.triggerAt, fence.expiresAt).Scan(&fresh)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRelationShadowUnavailable
	}
	if err == nil && !fresh {
		return ErrRelationShadowStale
	}
	return err
}
