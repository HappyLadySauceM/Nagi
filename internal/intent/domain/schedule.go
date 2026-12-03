// Speech-timing parameters: bounded waits, merge windows and re-evaluation
// budgets. Waiting never extends indefinitely.
// 发言时机参数：有界等待、合并窗口与重评估预算。等待绝不无限续期。
package domain

import "time"

// WaitTiming bounds how long one decision may wait before speaking or giving up.
// WaitTiming 限定单次决策在发言或放弃前可以等待的时长。
type WaitTiming struct {
	// OpenQuestionMS is the observation delay for group-open questions.
	// OpenQuestionMS 是群体开放问题的观察延迟。
	OpenQuestionMS int
	// MergeIdleMS is the quiet gap that closes a fragmented-message merge window.
	// MergeIdleMS 是结束碎片消息合并窗口的静默间隔。
	MergeIdleMS int
	// MergeMaxMS bounds one merge window from its first message.
	// MergeMaxMS 限制一个合并窗口自首条消息起的最长时长。
	MergeMaxMS int
	// MaxReevaluations bounds how many times one request may be re-decided.
	// MaxReevaluations 限定一个请求最多可重新决策的次数。
	MaxReevaluations int
	// MaxWaitMS bounds the total wait of one request.
	// MaxWaitMS 限定一个请求的总等待时长。
	MaxWaitMS int64
}

// DefaultWaitTiming returns the initial engineering suggestions from the
// design document.
// DefaultWaitTiming 返回设计文档的初始工程建议。
func DefaultWaitTiming() WaitTiming {
	return WaitTiming{
		OpenQuestionMS:   10000,
		MergeIdleMS:      2500,
		MergeMaxMS:       8000,
		MaxReevaluations: 3,
		MaxWaitMS:        60000,
	}
}

// WaitState is the persisted coordination state of one waiting request.
// WaitState 是一个等待请求的持久化协调状态。
type WaitState struct {
	StartedAt     time.Time
	Reevaluations int
}

// WaitOutcome names what the scheduler should do with a wait request.
// WaitOutcome 表示调度器应如何处置一个等待请求。
type WaitOutcome string

// Supported outcomes.
// 受支持的处置。
const (
	WaitReschedule WaitOutcome = "reschedule"
	WaitExhausted  WaitOutcome = "exhausted"
)

// WaitDelayFor computes the next wait delay for a WAIT decision. The result is
// always positive and bounded by the request's total wait budget.
// WaitDelayFor 为 WAIT 决策计算下一次等待延迟。结果始终为正，
// 且受请求总等待预算约束。
func WaitDelayFor(in Input, cls Classification, state WaitState, now time.Time) (time.Duration, WaitOutcome) {
	started := state.StartedAt
	if started.IsZero() {
		started = now
	}
	remaining := time.Duration(in.Engine.Wait.MaxWaitMS)*time.Millisecond - now.Sub(started)
	if remaining <= 0 {
		return 0, WaitExhausted
	}
	delay := waitDelayForClass(in, cls)
	if delay > remaining {
		delay = remaining
	}
	if delay <= 0 {
		return 0, WaitExhausted
	}
	if state.Reevaluations >= in.Engine.Wait.MaxReevaluations {
		return 0, WaitExhausted
	}
	return delay, WaitReschedule
}

// waitDelayForClass picks the base delay from the classified scene.
// waitDelayForClass 按分类场景选择基础延迟。
func waitDelayForClass(in Input, cls Classification) time.Duration {
	if cls.Incomplete() {
		return time.Duration(in.Engine.Wait.MergeIdleMS) * time.Millisecond
	}
	delay := time.Duration(in.Engine.Wait.OpenQuestionMS) * time.Millisecond
	if in.Task.Kind == "group" && in.Policy.AllowHistoryRead && cls.Class() == SceneClassC {
		history, _ := in.HistoryBeforeCurrent()
		var speaker int64
		for _, m := range history {
			if m.IsBot || m.SenderID <= 0 || m.CreatedAt.IsZero() || m.CreatedAt.After(in.Now) || in.Now.Sub(m.CreatedAt) > 15*time.Second {
				continue
			}
			if speaker != 0 && m.SenderID != speaker {
				return delay + delay/2
			}
			speaker = m.SenderID
		}
	}
	return delay
}
