package infrastructure

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
)

const extractionJobColumns = `
	j.id::text, j.bot_id, j.conversation_id::text, j.scope_type, j.scope_id,
	j.message_id, j.authorization_event_id, j.status, j.attempts, j.round_attempts,
	j.next_run_at, COALESCE(j.last_error_code, ''), j.manual_retries,
	(j.message_id IS NOT NULL AND EXISTS(SELECT 1 FROM messages m WHERE m.id=j.message_id)) AS source_available,
	COALESCE((SELECT m.memory_authorization_event_id FROM messages m WHERE m.id=j.message_id), 0) AS message_authorization_event_id,
	j.created_at, j.updated_at, j.extraction_payload,COALESCE(j.learning_report->>'batch',''),COALESCE((j.learning_report->>'tokens')::int,0),COALESCE((j.learning_report->>'signals')::int,0),COALESCE((j.learning_report->>'size')::int,0),
 COALESCE((j.learning_report->>'threads')::int,0),COALESCE((j.learning_report->>'continued')::int,0),COALESCE((j.learning_report->>'rejected')::int,0),
 COALESCE((j.learning_report->>'images')::int,0),COALESCE((j.learning_report->>'read_images')::int,0)`

// ListExtractionJobs returns one page of extraction jobs for management.
// ListExtractionJobs 返回一页管理用提取任务。
func (r *Repo) ListExtractionJobs(ctx context.Context, f domain.ExtractionJobFilter) ([]domain.ExtractionJob, int64, error) {
	f = f.Normalized()
	if f.BotID <= 0 {
		return nil, 0, fmt.Errorf("memory: extraction job bot id required")
	}
	where := []string{"j.bot_id=$1"}
	args := []any{f.BotID}
	if f.ConversationID != "" {
		args = append(args, f.ConversationID)
		where = append(where, fmt.Sprintf("j.conversation_id::text=$%d", len(args)))
	}
	if f.Status != "" {
		args = append(args, f.Status)
		where = append(where, fmt.Sprintf("j.status=$%d", len(args)))
	}
	clause := strings.Join(where, " AND ")
	// Group before pagination so a completed batch and its sources stay together.
	// 先合并完成批次再分页，避免来源跨页分散。
	const key = "CASE WHEN j.status='done' THEN COALESCE(j.learning_report->>'batch',j.id::text) ELSE j.id::text END"
	var total int64
	if err := r.pool.QueryRow(ctx, "SELECT count(DISTINCT "+key+") FROM memory_extraction_jobs j WHERE "+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	query := `WITH batches AS (
 SELECT (array_agg(j.id ORDER BY j.created_at DESC,j.id DESC))[1] AS id,
 COALESCE(string_agg(j.message_id::text,'、' ORDER BY j.message_id),'') AS sources
 FROM memory_extraction_jobs j WHERE ` + clause + ` GROUP BY ` + key + `)
 SELECT ` + extractionJobColumns + `,b.sources FROM batches b JOIN memory_extraction_jobs j ON j.id=b.id ORDER BY j.created_at DESC, j.id DESC LIMIT $` + fmt.Sprint(len(args)+1) + ` OFFSET $` + fmt.Sprint(len(args)+2)
	args = append(args, f.Limit, f.Offset())
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := make([]domain.ExtractionJob, 0)
	for rows.Next() {
		item, err := scanExtractionJob(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

// GetExtractionJob returns one extraction job by identifier.
// GetExtractionJob 按 ID 返回一条提取任务。
func (r *Repo) GetExtractionJob(ctx context.Context, id string) (domain.ExtractionJob, bool, error) {
	row := r.pool.QueryRow(ctx, `SELECT `+extractionJobColumns+`,COALESCE(j.message_id::text,'') FROM memory_extraction_jobs j WHERE j.id=$1`, id)
	item, err := scanExtractionJob(row)
	if err == sql.ErrNoRows {
		return domain.ExtractionJob{}, false, nil
	}
	if err != nil {
		return domain.ExtractionJob{}, false, err
	}
	return item, true, nil
}

// RetryExtractionJob resets one failed job to pending only after rechecking its
// source message, current authorization generation and retry state under the
// shared memory-authorization lock and in one transaction.
// RetryExtractionJob 在同一记忆授权锁与同一事务内复核来源消息、当前授权代际和
// 重试状态后，才将一个失败任务重置为 pending，不重置累计尝试次数或超过手动重试上限。
func (r *Repo) RetryExtractionJob(ctx context.Context, id string, maxManualRetries int) (bool, error) {
	return r.retryExtractionJob(ctx, id, maxManualRetries, "failed")
}

// RecheckExtractionJob requeues a completed job under the original source and authorization.
// RecheckExtractionJob 在原来源及授权仍有效时，将已完成的提取任务重新排队。
func (r *Repo) RecheckExtractionJob(ctx context.Context, id string, maxManualRetries int) (bool, error) {
	return r.retryExtractionJob(ctx, id, maxManualRetries, "done")
}

func (r *Repo) retryExtractionJob(ctx context.Context, id string, maxManualRetries int, expectedStatus string) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var botID, scopeID, authorizationEventID int64
	var scopeType, status string
	var messageID sql.NullInt64
	var manualRetries int
	err = tx.QueryRow(ctx, `
		SELECT bot_id, scope_type, scope_id, message_id, authorization_event_id,
			status, manual_retries
		FROM memory_extraction_jobs
		WHERE id=$1`, id).Scan(&botID, &scopeType, &scopeID, &messageID, &authorizationEventID, &status, &manualRetries)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if status != expectedStatus || manualRetries >= maxManualRetries || !messageID.Valid {
		return false, nil
	}
	if err := scopeinfra.LockMemoryAuthorization(ctx, tx, botID, scopeType, scopeID); err != nil {
		return false, err
	}
	currentEventID, authorized, err := scopeinfra.ResolveMemoryAuthorizationInTx(ctx, tx, botID, scopeType, scopeID)
	if err != nil {
		return false, err
	}

	var lockedBotID, lockedScopeID, lockedAuthorizationEventID int64
	var lockedScopeType, lockedStatus string
	var lockedMessageID, lockedMessageEventID sql.NullInt64
	var lockedManualRetries int
	err = tx.QueryRow(ctx, `
		SELECT j.bot_id, j.scope_type, j.scope_id, j.message_id,
			j.authorization_event_id, j.status, j.manual_retries,
			m.memory_authorization_event_id
		FROM memory_extraction_jobs j
		JOIN messages m ON m.id=j.message_id AND m.bot_id=j.bot_id AND m.conversation_id=j.conversation_id
		WHERE j.id=$1
		FOR UPDATE OF j, m`, id).Scan(&lockedBotID, &lockedScopeType, &lockedScopeID, &lockedMessageID, &lockedAuthorizationEventID, &lockedStatus, &lockedManualRetries, &lockedMessageEventID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if lockedBotID != botID || lockedScopeType != scopeType || lockedScopeID != scopeID ||
		lockedStatus != expectedStatus || lockedManualRetries >= maxManualRetries ||
		!lockedMessageID.Valid || !lockedMessageEventID.Valid ||
		lockedAuthorizationEventID != authorizationEventID ||
		lockedMessageEventID.Int64 != authorizationEventID ||
		!authorized || currentEventID != authorizationEventID {
		return false, nil
	}

	result, err := tx.Exec(ctx, `
		UPDATE memory_extraction_jobs
		SET status='pending', round_attempts=0, next_run_at=clock_timestamp(),
			claim_token=NULL, lease_expires_at=NULL, last_error_code=NULL,
			manual_retries=manual_retries+1, updated_at=clock_timestamp()
		WHERE id=$1 AND status=$3 AND manual_retries < $2`, id, maxManualRetries, expectedStatus)
	if err != nil {
		return false, err
	}
	if result.RowsAffected() != 1 {
		return false, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

type extractionJobScanner interface {
	Scan(dest ...any) error
}

func scanExtractionJob(row extractionJobScanner) (domain.ExtractionJob, error) {
	var item domain.ExtractionJob
	var messageID sql.NullInt64
	var nextRunAt, createdAt, updatedAt time.Time
	var promptPayload []byte
	err := row.Scan(
		&item.ID, &item.BotID, &item.ConversationID, &item.ScopeType, &item.ScopeID,
		&messageID, &item.AuthorizationEventID, &item.Status, &item.Attempts, &item.RoundAttempts,
		&nextRunAt, &item.LastErrorCode, &item.ManualRetries, &item.SourceAvailable,
		&item.MessageAuthorizationEventID, &createdAt, &updatedAt, &promptPayload, &item.BatchID, &item.InputTokens, &item.Signals, &item.BatchSize, &item.ThreadCount, &item.Continued, &item.Rejected, &item.ImageCount, &item.ImagesRead, &item.BatchSources,
	)
	if err != nil {
		return domain.ExtractionJob{}, err
	}
	if messageID.Valid {
		item.MessageID = messageID.Int64
	}
	item.NextRunAt = nextRunAt
	item.CreatedAt = createdAt
	item.UpdatedAt = updatedAt
	if len(promptPayload) > 0 {
		snapshot, err := decodePromptSnapshot(promptPayload)
		if err != nil {
			return domain.ExtractionJob{}, err
		}
		item.PromptSnapshot = &snapshot
	}
	return item, nil
}
