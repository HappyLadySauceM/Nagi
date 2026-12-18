package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

type InboundPreviewRepo struct {
	pool          *db.Pool
	retentionDays func() int
}

var _ contracts.InboundPreviewSource = (*InboundPreviewRepo)(nil)

func NewInboundPreviewRepo(pool *db.Pool, retentionDays func() int) *InboundPreviewRepo {
	return &InboundPreviewRepo{pool: pool, retentionDays: retentionDays}
}

// The explicit scope overrides the account template, including a disabled override.
// 独立作用域策略优先于账号模板，独立禁用的作用域同样适用。
const inboundPreviewSourceSQL = ` FROM messages m
 JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
 JOIN LATERAL (
  SELECT * FROM scope_policies WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN(0,c.target_id)
  ORDER BY scope_id DESC LIMIT 1
 ) p ON p.enabled AND p.store_messages
 WHERE m.direction='incoming' AND m.control_kind='' AND m.sender_id<>c.bot_id
 AND c.kind IN ('private','group') AND (c.kind='group' OR c.target_id=m.sender_id)
 AND m.created_at<=statement_timestamp() AND ($1::timestamptz IS NULL OR m.created_at>=$1)
 AND (` + previewRetentionDaysSQL + `=0 OR m.created_at>=statement_timestamp()-make_interval(days=>` + previewRetentionDaysSQL + `))
 AND ` + previewUnrecalledSQL

const previewRetentionDaysSQL = `COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0)`

const previewUnrecalledSQL = `NOT EXISTS(SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=m.id AND j.source_recalled)
 AND NOT EXISTS(SELECT 1 FROM group_source_recalls r WHERE c.kind='group'
  AND r.bot_id=c.bot_id AND r.group_id=c.target_id AND r.platform_message_id=m.platform_message_id AND r.sender_id=m.sender_id)
 AND NOT EXISTS(SELECT 1 FROM private_source_recalls r WHERE c.kind='private'
  AND r.bot_id=c.bot_id AND r.peer_id=c.target_id AND r.platform_message_id=m.platform_message_id)`

const inboundPreviewTupleSQL = ` AND c.bot_id=$2 AND c.kind=$3 AND c.target_id=$4 AND m.sender_id=$5`

func (r *InboundPreviewRepo) cutoff() any {
	if days := r.retentionDays(); days > 0 {
		return time.Now().AddDate(0, 0, -days)
	}
	return nil
}

func (r *InboundPreviewRepo) ResolveInbound(ctx context.Context, rowID int64, scopes []access.Scope) (access.Scope, error) {
	var found access.Scope
	if rowID <= 0 || len(scopes) == 0 {
		return found, access.ErrDenied
	}
	tuples, err := json.Marshal(scopes)
	if err != nil {
		return found, err
	}
	err = r.pool.QueryRow(ctx, `SELECT c.bot_id,c.kind,c.target_id,m.sender_id`+inboundPreviewSourceSQL+`
 AND m.id=$2 AND EXISTS(SELECT 1 FROM jsonb_to_recordset($3::jsonb) a(bot_id bigint,kind text,target_id bigint,sender_id bigint)
  WHERE a.bot_id=c.bot_id AND a.kind=c.kind AND a.target_id=c.target_id AND a.sender_id=m.sender_id)`, r.cutoff(), rowID, tuples).
		Scan(&found.BotID, &found.Kind, &found.TargetID, &found.SenderID)
	if errors.Is(err, sql.ErrNoRows) {
		return found, access.ErrDenied
	}
	return found, err
}

func (r *InboundPreviewRepo) ListInbound(ctx context.Context, s access.Scope, before int64, limit int) (contracts.InboundPage, error) {
	if before < 0 || limit < 1 || limit > 50 {
		return contracts.InboundPage{}, access.ErrDenied
	}
	rows, err := r.pool.Query(ctx, `SELECT m.id,m.created_at`+inboundPreviewSourceSQL+inboundPreviewTupleSQL+`
 AND ($6::bigint=0 OR m.id<$6) ORDER BY m.id DESC LIMIT $7`,
		r.cutoff(), s.BotID, s.Kind, s.TargetID, s.SenderID, before, limit+1)
	if err != nil {
		return contracts.InboundPage{}, err
	}
	defer rows.Close()
	out := contracts.InboundPage{Items: make([]contracts.InboundItem, 0, limit)}
	for rows.Next() {
		var item contracts.InboundItem
		if err := rows.Scan(&item.RowID, &item.CreatedAt); err != nil {
			return contracts.InboundPage{}, err
		}
		if len(out.Items) == limit {
			out.NextBeforeRowID = out.Items[limit-1].RowID
			break
		}
		out.Items = append(out.Items, item)
	}
	return out, rows.Err()
}

func (r *InboundPreviewRepo) ReadInbound(ctx context.Context, s access.Scope, rowID int64, withHistory bool) (contracts.InboundContext, error) {
	return r.ReadInboundQuoteAuthors(ctx, s, rowID, withHistory, nil)
}

func (r *InboundPreviewRepo) ReadInboundQuoteAuthors(ctx context.Context, s access.Scope, rowID int64, withHistory bool, quoteAuthors []int64) (contracts.InboundContext, error) {
	tx, err := r.pool.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return contracts.InboundContext{}, err
	}
	defer tx.Rollback()
	out, err := r.readInbound(ctx, tx, s, rowID, withHistory, quoteAuthors)
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}

func (r *InboundPreviewRepo) readInbound(ctx context.Context, tx *sql.Tx, s access.Scope, rowID int64, withHistory bool, quoteAuthors []int64) (out contracts.InboundContext, err error) {
	out.Scope, out.WithHistory, out.QuoteAuthors = s, withHistory, quoteAuthors
	in := &out.Input
	in.Task = domain.Task{BotID: s.BotID, Kind: s.Kind, TargetID: s.TargetID}
	trigger := &in.Task.Message
	trigger.RowID, trigger.SenderID = rowID, s.SenderID
	p := &in.Policy
	p.Enabled, p.StoreMessages, p.ScopeType, p.ScopeID = true, true, scope.ScopeType(s.Kind), s.TargetID
	var raw []byte
	cutoff := r.cutoff()
	var dbCutoff *time.Time
	err = tx.QueryRowContext(ctx, `SELECT c.id,m.created_at,COALESCE(m.platform_message_id,0),m.text_content,`+relationShadowSegmentsSQL+`,
 p.send_permit_instance,p.version,p.reply_mode,p.allow_history_read,p.allow_memory_read,
 (c.kind='group' AND p.scope_id=c.target_id AND p.allow_proactive),p.proactive_version,p.min_reply_interval_ms,p.max_replies_per_hour,
 CASE WHEN `+previewRetentionDaysSQL+`>0 THEN statement_timestamp()-make_interval(days=>`+previewRetentionDaysSQL+`) END,
 EXISTS(SELECT 1 FROM intent_silences s WHERE s.bot_id=c.bot_id AND s.scope_type=c.kind AND s.scope_id=c.target_id
  AND s.user_id=m.sender_id AND s.state='active' AND s.expires_at>statement_timestamp())`+
		inboundPreviewSourceSQL+inboundPreviewTupleSQL+` AND m.id=$6`,
		cutoff, s.BotID, s.Kind, s.TargetID, s.SenderID, rowID).
		Scan(&in.Task.ConversationID, &trigger.CreatedAt, &trigger.MessageID, &trigger.Text, &raw,
			&out.PolicyKey, &p.Version, &p.ReplyMode, &p.AllowHistoryRead, &p.AllowMemoryRead, &p.AllowProactive, &p.ProactiveVersion,
			&p.MinReplyIntervalMS, &p.MaxRepliesPerHour, &dbCutoff, &out.Silenced)
	if errors.Is(err, sql.ErrNoRows) {
		return out, access.ErrDenied
	}
	if err != nil {
		return out, err
	}
	if err = json.Unmarshal(raw, &trigger.Segments); err != nil {
		return out, err
	}
	in.Task.Segments, in.Task.ReplyMode, in.Now = trigger.Segments, p.ReplyMode, trigger.CreatedAt
	if p.AllowProactive {
		err = tx.QueryRowContext(ctx, `WITH activity AS (
 SELECT CASE WHEN status IN ('sent','unknown','sending') AND updated_at<=$2 THEN updated_at END AS spoke_at,created_at AS reserved_at
 FROM agent_outbound_messages WHERE conversation_id=$1 AND status IN ('prepared','sending','sent','unknown') AND created_at<=$2
 UNION ALL
 SELECT created_at,created_at FROM messages WHERE conversation_id=$1 AND direction='outgoing'
  AND outbound_id IS NULL AND sent_status IN ('sent','unknown') AND created_at<=$2
 )
 SELECT COALESCE(max(spoke_at),'0001-01-01 00:00:00+00'::timestamptz),
    count(*) FILTER(WHERE reserved_at>$2::timestamptz-interval '1 hour') FROM activity`,
			in.Task.ConversationID, in.Now).Scan(&in.Activity.LastReplyAt, &in.Activity.RepliesLastHour)
		if err != nil {
			return out, err
		}
		in.Engine.AllowProactive, in.Activity.Known = true, true
	}
	p.AllowHistoryRead = p.AllowHistoryRead && withHistory
	in.HistoryWindowSkipped = !p.AllowHistoryRead
	if s.Kind == "group" && p.AllowHistoryRead {
		// A historical preview can omit messages outside the current grants.
		// 当前授权范围可能无法覆盖群聊的完整历史。
		in.HistoryWindowSkipped = true
	}
	if dbCutoff != nil {
		if settingsCutoff, set := cutoff.(time.Time); !set || dbCutoff.After(settingsCutoff) {
			cutoff = *dbCutoff
		}
	}
	if p.AllowHistoryRead {
		query := contracts.InteractionQuery{
			BotID: s.BotID, Kind: s.Kind, TargetID: s.TargetID, OwnerSenderID: s.SenderID,
			ConversationID: in.Task.ConversationID, CurrentMessageRowID: rowID,
		}
		out.Turns, err = readInteractionSnapshots(ctx, tx, query, in.Now, true, true, cutoff)
		if err != nil {
			return out, err
		}
		in.Recent, err = readInboundPreviewHistory(ctx, tx, out, cutoff)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func readInboundPreviewHistory(ctx context.Context, tx *sql.Tx, snapshot contracts.InboundContext, cutoff any) ([]domain.Message, error) {
	task := snapshot.Input.Task
	turnRows := make([]int64, 0, 24)
	for _, interaction := range snapshot.Turns {
		for _, turn := range interaction.CompletedTurns {
			turnRows = append(turnRows, turn.SourceMessageRowID, turn.ReplyMessageRowID)
			turnRows = append(turnRows, turn.SupplementMessageRowIDs...)
		}
	}
	quoteAuthors, err := json.Marshal(snapshot.QuoteAuthors)
	if err != nil {
		return nil, err
	}
	ids, err := json.Marshal(turnRows)
	if err != nil {
		return nil, err
	}
	// Reuse only row identities from the original decision. Read content under current grants.
	// 原决策只提供消息标识，正文按当前授权和撤回状态重新读取。
	rows, err := tx.QueryContext(ctx, `WITH allowed AS (
 SELECT $4::bigint AS sender_id
 UNION SELECT value::bigint FROM jsonb_array_elements_text(COALESCE(NULLIF($8::jsonb,'null'),'[]'::jsonb))
), recorded AS (
 SELECT snapshot.input#>'{group_participation_freeze,messages}' AS refs
 FROM message_jobs job JOIN intent_decisions decision ON decision.job_id=job.id
 JOIN intent_decision_snapshots snapshot ON snapshot.decision_id=decision.id
 WHERE job.incoming_message_id=$5 AND jsonb_typeof(snapshot.input#>'{group_participation_freeze,messages}')='array'
 ORDER BY decision.id DESC LIMIT 1
), authorized AS (
 SELECT m.id FROM recorded
 CROSS JOIN LATERAL jsonb_to_recordset(recorded.refs) ref("RowID" bigint,"PlatformMessageID" bigint,"SenderID" bigint)
 JOIN messages m ON m.id=ref."RowID" AND m.platform_message_id=ref."PlatformMessageID" AND m.sender_id=ref."SenderID"
 JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
 WHERE c.id=$2 AND c.bot_id=$3 AND c.kind='group' AND m.id<$5 AND m.created_at<=$6 AND m.control_kind=''
 AND `+previewUnrecalledSQL+`
 AND (m.direction='incoming' AND m.sender_id IN (SELECT sender_id FROM allowed)
      OR m.direction='outgoing' AND m.sender_id=$3 AND m.sent_status='sent' AND EXISTS(
        SELECT 1 FROM agent_outbound_messages o JOIN message_jobs j ON j.id=o.job_id
        JOIN messages src ON src.id=j.incoming_message_id AND src.conversation_id=c.id AND src.bot_id=c.bot_id
        WHERE o.id=m.outbound_id AND o.status='sent' AND o.platform_message_id=m.platform_message_id AND NOT j.source_recalled
          AND src.sender_id IN (SELECT sender_id FROM allowed) AND src.control_kind=''
          AND ($7::timestamptz IS NULL OR src.created_at>=$7)
          AND NOT EXISTS(SELECT 1 FROM group_source_recalls r WHERE r.bot_id=c.bot_id AND r.group_id=c.target_id
             AND r.platform_message_id=src.platform_message_id AND r.sender_id=src.sender_id)))
), selected AS (
 SELECT id FROM authorized
 UNION
 SELECT value::bigint AS id FROM jsonb_array_elements_text($1::jsonb)
 UNION (
  SELECT DISTINCT m.id FROM messages trigger
  JOIN LATERAL jsonb_array_elements(trigger.segments) seg ON seg->>'type'='reply'
  JOIN messages m ON m.conversation_id=trigger.conversation_id AND m.bot_id=trigger.bot_id
    AND m.platform_message_id::text=seg#>>'{data,id}'
  JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
  WHERE trigger.id=$5 AND m.id<$5 AND m.created_at<=$6 AND m.direction='incoming' AND m.control_kind=''
   AND m.sender_id<>$4 AND m.sender_id IN (SELECT sender_id FROM allowed)
   AND ($7::timestamptz IS NULL OR m.created_at>=$7) AND `+previewUnrecalledSQL+`
   AND NOT EXISTS(SELECT 1 FROM messages duplicate WHERE duplicate.conversation_id=m.conversation_id AND duplicate.bot_id=m.bot_id
      AND duplicate.platform_message_id=m.platform_message_id AND duplicate.id<>m.id)
  LIMIT 8
 )
 UNION (
  SELECT m.id FROM messages m JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
  WHERE (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM recorded)) AND c.id=$2 AND c.bot_id=$3 AND m.sender_id=$4 AND m.id<$5 AND m.created_at BETWEEN $6::timestamptz-interval '10 minutes' AND $6
  AND m.direction='incoming' AND m.control_kind='' AND `+previewUnrecalledSQL+`
  AND ($7::timestamptz IS NULL OR m.created_at>=$7)
  ORDER BY m.id DESC LIMIT 16)
 ) SELECT m.id,m.sender_id,COALESCE(m.platform_message_id,0),m.created_at,
 CASE WHEN m.sender_id IN ($3,$4) OR m.id IN (SELECT id FROM authorized) THEN m.text_content ELSE '' END,
 CASE WHEN m.sender_id IN ($3,$4) OR m.id IN (SELECT id FROM authorized) THEN `+relationShadowSegmentsSQL+` ELSE '[]'::jsonb END
 FROM selected JOIN messages m USING(id)
 WHERE m.conversation_id=$2 AND m.bot_id=$3 AND m.id<$5 AND m.created_at<=$6
 AND ($7::timestamptz IS NULL OR m.created_at>=$7)
 ORDER BY m.created_at,m.id`, ids, task.ConversationID, task.BotID, task.Message.SenderID, task.Message.RowID, task.Message.CreatedAt, cutoff, string(quoteAuthors))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history []domain.Message
	for rows.Next() {
		var m domain.Message
		var raw []byte
		if err := rows.Scan(&m.RowID, &m.SenderID, &m.MessageID, &m.CreatedAt, &m.Text, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &m.Segments); err != nil {
			return nil, err
		}
		m.IsBot = m.SenderID == task.BotID
		history = append(history, m)
	}
	omitInvalidSubjectReplies(history, snapshot.Turns)
	return history, rows.Err()
}

func (r *InboundPreviewRepo) RecheckInbound(ctx context.Context, original contracts.InboundContext) error {
	current, err := r.ReadInboundQuoteAuthors(ctx, original.Scope, original.Input.Task.Message.RowID, original.WithHistory, original.QuoteAuthors)
	return verifyInboundSnapshot(current, original, err)
}

// RecheckDisclosure reads the source and all selected memory proofs on the locked settings transaction.
// RecheckDisclosure 在设置行已锁定的同一事务内读取来源和所选记忆的证据。
func (r *InboundPreviewRepo) RecheckDisclosure(ctx context.Context, tx *sql.Tx, original contracts.InboundContext, ids []int64) error {
	current, err := r.readInbound(ctx, tx, original.Scope, original.Input.Task.Message.RowID, original.WithHistory, original.QuoteAuthors)
	if err := verifyInboundSnapshot(current, original, err); err != nil {
		return err
	}
	valid, err := r.memorySourcesCurrent(ctx, tx, original.Input.Task, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !valid[id] {
			return access.ErrDenied
		}
	}
	return nil
}

func verifyInboundSnapshot(current, original contracts.InboundContext, err error) error {
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current, original) {
		return access.ErrDenied
	}
	return nil
}

func (r *InboundPreviewRepo) MemorySourcesCurrent(ctx context.Context, task domain.Task, ids []int64) (map[int64]bool, error) {
	return r.memorySourcesCurrent(ctx, r.pool.DB, task, ids)
}

func (r *InboundPreviewRepo) memorySourcesCurrent(ctx context.Context, reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, task domain.Task, ids []int64) (map[int64]bool, error) {
	valid := make(map[int64]bool)
	if len(ids) == 0 {
		return valid, nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := reader.QueryContext(ctx, `SELECT m.id`+inboundPreviewSourceSQL+inboundPreviewTupleSQL+`
 AND m.conversation_id=$6 AND m.id<$7 AND m.created_at<=$8 AND p.allow_memory_read
 AND m.id IN (SELECT value::bigint FROM jsonb_array_elements_text($9::jsonb))`,
		r.cutoff(), task.BotID, task.Kind, task.TargetID, task.Message.SenderID,
		task.ConversationID, task.Message.RowID, task.Message.CreatedAt, raw)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		valid[id] = true
	}
	return valid, rows.Err()
}

// SearchMessages applies the same recall and retention checks as inbound evaluation.
// SearchMessages 复用入站评估的撤回与留存检查，并额外要求会话可读历史。
func (r *InboundPreviewRepo) SearchMessages(ctx context.Context, s access.Scope, q contracts.MessageQuery) (contracts.MessagePage, error) {
	const limit = 20
	rows, err := r.pool.Query(ctx, `SELECT m.id,m.created_at,
 substring(m.text_content FROM greatest(1,strpos(lower(m.text_content),lower($8::text))-120) FOR 600)`+inboundPreviewSourceSQL+inboundPreviewTupleSQL+`
 AND p.allow_history_read AND m.created_at >= $6 AND ($7::bigint=0 OR m.id<$7)
 AND btrim(m.text_content)<>'' AND strpos(lower(m.text_content),lower($8::text))>0
 ORDER BY m.id DESC LIMIT $9`, r.cutoff(), s.BotID, s.Kind, s.TargetID, s.SenderID, q.Since, q.Before, q.Keyword, limit+1)
	if err != nil {
		return contracts.MessagePage{}, err
	}
	defer rows.Close()
	page := contracts.MessagePage{Items: make([]contracts.MessageMatch, 0, limit)}
	for rows.Next() {
		if len(page.Items) == limit {
			page.NextBeforeRowID = page.Items[limit-1].RowID
			break
		}
		var item contracts.MessageMatch
		if err := rows.Scan(&item.RowID, &item.CreatedAt, &item.Excerpt); err != nil {
			return contracts.MessagePage{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}
