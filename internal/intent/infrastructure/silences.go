// PostgreSQL storage of directed personal silences.
// 定向个人静默的 PostgreSQL 存储。
package infrastructure

import (
	"context"
	"fmt"
	"time"

	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

// SilencesRepo persists personal silence commands in intent_silences.
// SilencesRepo 在 intent_silences 中持久化个人静默指令。
type SilencesRepo struct {
	pool *db.Pool
}

// NewSilencesRepo builds the repository; the pool must not be nil.
// NewSilencesRepo 构建仓库；pool 不能为 nil。
func NewSilencesRepo(pool *db.Pool) (*SilencesRepo, error) {
	if pool == nil {
		return nil, fmt.Errorf("intent: pool required")
	}
	return &SilencesRepo{pool: pool}, nil
}

// Silence activates or extends the personal silence of one sender.
// Silence 激活或延长一个发送者的个人静默。
func (r *SilencesRepo) Silence(ctx context.Context, botID int64, kind string, scopeID int64, userID int64, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 4 * time.Hour
	}
	_, err := r.pool.Client.ExecContext(ctx, `INSERT INTO intent_silences
	 (id, bot_id, conversation_id, scope_type, scope_id, user_id, state, expires_at, source_message_id)
	 SELECT gen_random_uuid(), $1, c.id, $2, $3, $4, 'active', clock_timestamp() + make_interval(secs => $5), 0
	 FROM conversations c WHERE c.bot_id=$1 AND c.kind=$2 AND c.target_id=$3
	 ON CONFLICT (bot_id, scope_type, scope_id, user_id) WHERE state='active'
	 DO UPDATE SET expires_at = EXCLUDED.expires_at, updated_at = now()`, botID, kind, scopeID, userID, int64(ttl.Seconds()))
	if err != nil {
		return fmt.Errorf("intent: silence sender: %w", err)
	}
	return nil
}

// Lift ends the personal silence of one sender.
// Lift 结束一个发送者的个人静默。
func (r *SilencesRepo) Lift(ctx context.Context, botID int64, kind string, scopeID int64, userID int64) error {
	_, err := r.pool.Client.ExecContext(ctx, `UPDATE intent_silences s
	 SET state='lifted', updated_at=now()
	 WHERE s.state='active' AND s.bot_id=$1 AND s.scope_type=$2 AND s.scope_id=$3 AND s.user_id=$4`,
		botID, kind, scopeID, userID)
	if err != nil {
		return fmt.Errorf("intent: lift silence: %w", err)
	}
	return nil
}

// Silenced reports whether an unexpired personal silence is active for the sender.
// Silenced 报告该发送者是否存在未过期的个人静默。
func (r *SilencesRepo) Silenced(ctx context.Context, botID int64, kind string, scopeID int64, userID int64) (bool, error) {
	rows, err := r.pool.Client.QueryContext(ctx, `SELECT EXISTS (SELECT 1 FROM intent_silences
	 WHERE state='active' AND bot_id=$1 AND scope_type=$2 AND scope_id=$3 AND user_id=$4 AND expires_at > clock_timestamp())`,
		botID, kind, scopeID, userID)
	if err != nil {
		return false, fmt.Errorf("intent: load silence: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	var active bool
	if err := rows.Scan(&active); err != nil {
		return false, err
	}
	return active, nil
}
