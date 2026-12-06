// RescheduleJob parks a claimed job back into the pending queue with a future
// next_run_at, keeping attempts unchanged and releasing the claim.
// RescheduleJob 把已认领任务放回 pending 队列并推后 next_run_at，
// 保持 attempts 不变并释放认领。
package infrastructure

import (
	"context"
	"fmt"
	"time"
)

func (r *Repo) RescheduleJob(ctx context.Context, jobID int64, claim string, until time.Time) error {
	if claim == "" {
		return fmt.Errorf("conversation: claim required")
	}
	tag, err := r.pool.Exec(ctx, `UPDATE message_jobs
	 SET status=CASE WHEN source_recalled THEN 'cancelled' ELSE 'pending' END, last_error_code=CASE WHEN source_recalled THEN 'source_recalled' END, claim_token=NULL, lease_expires_at=NULL, next_run_at=$3, updated_at=now()
	 WHERE id=$1 AND claim_token=$2::uuid AND status='processing'`, jobID, claim, until)
	if err != nil {
		return fmt.Errorf("conversation: reschedule job: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("conversation: job %d not owned for reschedule", jobID)
	}
	return nil
}
