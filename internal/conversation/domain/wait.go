// Wait-reschedule signal handed from the decision pipeline to the worker.
// 由决策流水线交给工作器的等待重排队信号。
package domain

import (
	"fmt"
	"time"
)

// WaitRescheduleError parks a claimed job back into the pending queue with a
// future next_run_at without counting a failed attempt. The worker treats it
// as a successful, deferred outcome.
// WaitRescheduleError 把已认领的任务放回 pending 队列并把 next_run_at 推后，
// 不计失败尝试。工作器把它视为一次成功的延期处理。
type WaitRescheduleError struct {
	Until time.Time
}

// Error implements error with a stable code for logs.
// Error 实现 error，供日志使用稳定代码。
func (e *WaitRescheduleError) Error() string {
	return fmt.Sprintf("conversation: wait rescheduled until %s", e.Until.UTC().Format(time.RFC3339))
}
