package infrastructure

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

// Extraction sources remain eligible only while held by the retention and privacy rules.
// 提取来源仅在满足留存和隐私规则时有效。
const eligibleExtractionMessageSQL = `
	m.direction='incoming' AND m.control_kind='' AND m.sender_id>0 AND m.sender_id<>m.bot_id
	AND (COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0)=0
		OR m.created_at>statement_timestamp()-make_interval(days=>(
			SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1)))
	AND NOT EXISTS(SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=m.id AND j.source_recalled)
 AND ` + notForgottenSQL

const notForgottenSQL = `NOT EXISTS(SELECT 1 FROM group_source_recalls r WHERE c.kind='group'
		AND r.bot_id=m.bot_id AND r.group_id=c.target_id AND r.platform_message_id=m.platform_message_id AND r.sender_id=m.sender_id)
	AND NOT EXISTS(SELECT 1 FROM private_source_recalls r WHERE c.kind='private'
		AND r.bot_id=m.bot_id AND r.peer_id=c.target_id AND r.platform_message_id=m.platform_message_id)
	AND NOT EXISTS(SELECT 1 FROM forgotten_memory_origins f WHERE f.message_id=m.id)
	AND NOT EXISTS(SELECT 1 FROM forgotten_memories f WHERE f.kind='profile_legacy_cutoff'
		AND f.fingerprint=encode(sha256(convert_to(jsonb_build_array(m.bot_id::text,m.sender_id::text)::text,'UTF8')),'hex')
		AND m.created_at<=f.forgotten_at)`

const historicalExtractionMessageSQL = `(m.created_at < (SELECT applied_at FROM schema_migrations WHERE version=20261214190000))`

// ListUnregisteredMessages returns a bounded batch of incoming source identities with an authorization stamp and no extraction job.
// Message text is loaded only for a claimed batch under current authorization. The NOT EXISTS
// predicate is the durable dedupe: it deliberately has no id or time lower
// bound, so a message committed after an earlier scan remains eligible. LIMIT
// bounds each page and prevents unbounded scans.
// ListUnregisteredMessages 返回一批有持久授权戳且尚未建立提取任务的来源标识。
// 只有按当前授权认领批次时才加载消息正文。
// NOT EXISTS 是持久去重条件，刻意不设 id 或时间下界，因此晚于上次扫描才提交的
// 消息仍然可被发现；LIMIT 控制每页大小，避免无界扫描。
func (r *Repo) ListUnregisteredMessages(ctx context.Context, botID int64, conversationID string, authorizationEventID int64, limit int) ([]domain.ExtractionSourceMessage, error) {
	if botID <= 0 || conversationID == "" || authorizationEventID <= 0 || limit <= 0 {
		return nil, fmt.Errorf("memory: invalid extraction scan input")
	}
	rows, err := r.pool.Query(ctx, `
		SELECT m.id, m.bot_id, m.conversation_id::text, c.kind, c.target_id, m.sender_id,
			m.created_at, m.memory_authorization_event_id
		FROM messages m
		JOIN conversations c ON c.id = m.conversation_id
		JOIN scope_memory_authorization_events e
			ON e.id = m.memory_authorization_event_id
			AND e.bot_id = m.bot_id
			AND e.scope_type = c.kind
			AND (e.scope_id = c.target_id OR e.scope_id = 0)
		WHERE m.bot_id=$1 AND m.conversation_id=$2 AND `+eligibleExtractionMessageSQL+`
			AND m.memory_authorization_event_id=$3
			AND e.authorized = true
			AND NOT EXISTS (SELECT 1 FROM memory_extraction_jobs j WHERE j.message_id=m.id)
		ORDER BY `+historicalExtractionMessageSQL+`, (m.created_at >= statement_timestamp()-interval '5 minutes') DESC, m.id
		LIMIT $4`, botID, conversationID, authorizationEventID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]domain.ExtractionSourceMessage, 0)
	for rows.Next() {
		var item domain.ExtractionSourceMessage
		var eventID sql.NullInt64
		if err := rows.Scan(&item.ID, &item.BotID, &item.ConversationID, &item.ScopeType, &item.ScopeID, &item.SenderID, &item.CreatedAt, &eventID); err != nil {
			return nil, err
		}
		if eventID.Valid {
			item.AuthorizationEventID = eventID.Int64
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}
