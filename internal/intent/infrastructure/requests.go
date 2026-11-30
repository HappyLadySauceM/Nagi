// PostgreSQL coordination of wait requests backing the intent scheduler.
// 支撑意图调度的等待请求 PostgreSQL 协调。
package infrastructure

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

// RequestsRepo persists and coordinates wait requests in intent_requests.
// RequestsRepo 在 intent_requests 中持久化并协调等待请求。
type RequestsRepo struct {
	pool *db.Pool
}

// NewRequestsRepo builds the repository; the pool must not be nil.
// NewRequestsRepo 构建仓库；pool 不能为 nil。
func NewRequestsRepo(pool *db.Pool) (*RequestsRepo, error) {
	if pool == nil {
		return nil, fmt.Errorf("intent: pool required")
	}
	return &RequestsRepo{pool: pool}, nil
}

const requestColumns = `r.id, r.bot_id, r.conversation_id::text, r.scope_type, r.scope_id, r.origin_job_id, r.origin_sender_id,
 r.state, r.reason_code, r.scene_id, r.total_score, r.scores, r.merged_message_ids, r.last_message_id,
 r.wait_started_at, r.wait_expires_at, r.reevaluations, r.state_version, r.created_at, r.updated_at`

// requestReturningColumns is the column list for INSERT ... RETURNING where
// the target table carries no alias.
// requestReturningColumns 供 INSERT ... RETURNING 使用，此时目标表没有别名。
var requestReturningColumns = strings.ReplaceAll(requestColumns, "r.", "")

func scanRequest(scanner interface{ Scan(...any) error }) (domain.RequestRecord, error) {
	var record domain.RequestRecord
	var scores, merged []byte
	err := scanner.Scan(&record.ID, &record.BotID, &record.ConversationID, &record.Kind, &record.ScopeID,
		&record.OriginJobID, &record.OriginSenderID, &record.State, &record.ReasonCode, &record.SceneID, &record.TotalScore,
		&scores, &merged, &record.LastMessageID, &record.WaitStartedAt, &record.WaitExpiresAt,
		&record.Reevaluations, &record.StateVersion, &record.CreatedAt, &record.UpdatedAt)
	if err != nil {
		return record, err
	}
	if len(scores) > 0 {
		_ = json.Unmarshal(scores, &record.Scores)
	}
	if len(merged) > 0 {
		_ = json.Unmarshal(merged, &record.MergedMessageIDs)
	}
	return record, nil
}

// OpenRequest loads the open wait request of one scope, if any.
// OpenRequest 读取一个作用域当前未决的等待请求（若存在）。
func (r *RequestsRepo) OpenRequest(ctx context.Context, botID int64, kind string, scopeID int64) (domain.RequestRecord, bool, error) {
	rows, err := r.pool.Client.QueryContext(ctx, `SELECT `+requestColumns+` FROM intent_requests r
	 WHERE r.bot_id=$1 AND r.scope_type=$2 AND r.scope_id=$3 AND r.state='open'`, botID, kind, scopeID)
	if err != nil {
		return domain.RequestRecord{}, false, fmt.Errorf("intent: open request: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return domain.RequestRecord{}, false, err
		}
		return domain.RequestRecord{}, false, nil
	}
	record, err := scanRequest(rows)
	if err != nil {
		return domain.RequestRecord{}, false, err
	}
	return record, true, nil
}

// CreateRequest inserts one open request. When another open request already
// covers the scope, the existing row wins and is returned instead.
// CreateRequest 插入一个未决请求。若该作用域已存在未决请求，
// 以已有行为准并原样返回。
func (r *RequestsRepo) CreateRequest(ctx context.Context, record domain.RequestRecord, waitExpiresAt time.Time) (domain.RequestRecord, bool, error) {
	scores, _ := json.Marshal(record.Scores)
	merged, _ := json.Marshal(record.MergedMessageIDs)
	rows, err := r.pool.Client.QueryContext(ctx, `INSERT INTO intent_requests
	 (id, bot_id, conversation_id, origin_job_id, origin_sender_id, scope_type, scope_id, state, scene_id, total_score, scores,
	  merged_message_ids, last_message_id, wait_started_at, wait_expires_at)
	 VALUES (gen_random_uuid(),$1,$2,$3,$4,$5,$6,'open',$7,$8,$9,$10,$11,now(),$12)
	 ON CONFLICT (bot_id, scope_type, scope_id) WHERE state='open'
	 DO UPDATE SET state_version=intent_requests.state_version
	 RETURNING `+requestReturningColumns,
		record.BotID, record.ConversationID, record.OriginJobID, record.OriginSenderID, record.Kind, record.ScopeID,
		record.SceneID, record.TotalScore, scores, merged, record.LastMessageID, waitExpiresAt)
	if err != nil {
		return domain.RequestRecord{}, false, fmt.Errorf("intent: create request: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return domain.RequestRecord{}, false, err
		}
		return domain.RequestRecord{}, false, fmt.Errorf("intent: create request returned no row")
	}
	record, err = scanRequest(rows)
	if err != nil {
		return domain.RequestRecord{}, false, err
	}
	return record, true, nil
}

// MergeMessage appends one message to the open request and pushes the next
// wait deadline. It fails when the request is no longer open.
// MergeMessage 把一条消息并入未决请求并推进下一个等待期限；
// 请求不再未决时失败。
func (r *RequestsRepo) MergeMessage(ctx context.Context, requestID string, messageID int64, waitExpiresAt time.Time) error {
	result, err := r.pool.Client.ExecContext(ctx, `UPDATE intent_requests
	 SET merged_message_ids = COALESCE(merged_message_ids,'[]'::jsonb) || to_jsonb($2::bigint),
	     last_message_id=$2, wait_expires_at=$3, state_version=state_version+1, updated_at=now()
	 WHERE id=$1::uuid AND state='open'`, requestID, messageID, waitExpiresAt)
	if err != nil {
		return fmt.Errorf("intent: merge message: %w", err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return fmt.Errorf("intent: request %s not open", requestID)
	}
	return nil
}

// RescheduleRequest records a finished re-evaluation and the next deadline.
// RescheduleRequest 记录一次完成的重评估与下一个期限。
func (r *RequestsRepo) RescheduleRequest(ctx context.Context, requestID string, reevaluations int, waitExpiresAt time.Time) error {
	result, err := r.pool.Client.ExecContext(ctx, `UPDATE intent_requests
	 SET reevaluations=$2, wait_expires_at=$3, state_version=state_version+1, updated_at=now()
	 WHERE id=$1::uuid AND state='open'`, requestID, reevaluations, waitExpiresAt)
	if err != nil {
		return fmt.Errorf("intent: reschedule request: %w", err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return fmt.Errorf("intent: request %s not open", requestID)
	}
	return nil
}

// FinishRequest closes the request with a terminal state and reason.
// FinishRequest 以终态与原因关闭请求。
func (r *RequestsRepo) FinishRequest(ctx context.Context, requestID, state, reasonCode string) error {
	if state != domain.RequestStateDone && state != domain.RequestStateCancelled {
		return fmt.Errorf("intent: invalid terminal request state %q", state)
	}
	result, err := r.pool.Client.ExecContext(ctx, `UPDATE intent_requests
	 SET state=$2, reason_code=$3, state_version=state_version+1, updated_at=now()
	 WHERE id=$1::uuid`, requestID, state, reasonCode)
	if err != nil {
		return fmt.Errorf("intent: finish request: %w", err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return fmt.Errorf("intent: request %s missing", requestID)
	}
	return nil
}

// CancelStaleForScope cancels the open request whose origin job already
// reached a terminal state without closing it, returning whether a row was
// cancelled. Crashed runs leave this combination behind.
// CancelStaleForScope 在来源任务已终止而请求仍未决时取消该请求，
// 返回是否发生取消。崩溃的运行会留下这种组合。
func (r *RequestsRepo) CancelStaleForScope(ctx context.Context, botID int64, kind string, scopeID int64) (bool, error) {
	result, err := r.pool.Client.ExecContext(ctx, `UPDATE intent_requests r
	 SET state='cancelled', reason_code=$4, state_version=state_version+1, updated_at=now()
	 WHERE r.state='open' AND r.bot_id=$1 AND r.scope_type=$2 AND r.scope_id=$3
	   AND EXISTS (SELECT 1 FROM message_jobs j WHERE j.id=r.origin_job_id AND j.status IN ('done','failed','cancelled'))`,
		botID, kind, scopeID, domain.RequestReasonStale)
	if err != nil {
		return false, fmt.Errorf("intent: cancel stale request: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// CancelByMessageIDs cancels open requests that merged any of the given
// messages and cancels their still-pending origin jobs in one transaction.
// It returns the cancelled request ids.
// CancelByMessageIDs 取消并入了指定消息的未决请求，并在同一事务内取消
// 仍处 pending 的来源任务；返回被取消的请求 id。
func (r *RequestsRepo) CancelByMessageIDs(ctx context.Context, messageIDs []int64, reasonCode string) ([]string, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	tx, err := r.pool.Client.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("intent: cancel by message: %w", err)
	}
	defer tx.Rollback()
	encoded, err := json.Marshal(messageIDs)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `UPDATE intent_requests r
	 SET state='cancelled', reason_code=$2, state_version=state_version+1, updated_at=now()
	 WHERE r.state='open' AND EXISTS (
	   SELECT 1 FROM jsonb_array_elements_text(COALESCE(r.merged_message_ids,'[]'::jsonb)) e(value)
	   WHERE e.value::bigint = ANY(SELECT value::bigint FROM jsonb_array_elements_text($1::jsonb)))
	 RETURNING r.id::text, r.origin_job_id`, encoded, reasonCode)
	if err != nil {
		return nil, fmt.Errorf("intent: cancel by message: %w", err)
	}
	var cancelled []string
	var jobIDs []int64
	for rows.Next() {
		var id string
		var jobID int64
		if err := rows.Scan(&id, &jobID); err != nil {
			rows.Close()
			return nil, err
		}
		cancelled = append(cancelled, id)
		jobIDs = append(jobIDs, jobID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(jobIDs) > 0 {
		jobJSON, _ := json.Marshal(jobIDs)
		if _, err := tx.ExecContext(ctx, `UPDATE message_jobs j SET status='cancelled', updated_at=now()
		 WHERE j.status='pending' AND j.id = ANY(SELECT value::bigint FROM jsonb_array_elements_text($1::jsonb))`, jobJSON); err != nil {
			return nil, fmt.Errorf("intent: cancel origin jobs: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return cancelled, nil
}
