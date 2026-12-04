// Wait-request coordination model shared between the decision pipeline and
// the conversation worker queue.
// 等待请求协调模型：决策流水线与会话工作器队列共用。
package domain

import (
	"time"
)

// Request lifecycle states.
// 请求生命周期状态。
const (
	RequestStateOpen      = "open"
	RequestStateCancelled = "cancelled"
	RequestStateDone      = "done"
)

// Request terminal reason codes recorded beside the state.
// 随状态记录的终态原因码。
const (
	RequestReasonReply         = "reply"
	RequestReasonObserved      = "observed"
	RequestReasonTimeout       = "wait_timeout"
	RequestReasonRecalled      = "source_recalled"
	RequestReasonStopped       = "stop_requested"
	RequestReasonSupersede     = "superseded_by_explicit"
	RequestReasonStale         = "stale_origin_job"
	RequestReasonNoNewEvidence = "wait_no_new_evidence"
	RequestReasonResolved      = "resolved_by_others"
	RequestReasonMerged        = "merged_into_request"
)

// RequestRecord is one persisted wait request. Scores keep the breakdown that
// produced the WAIT decision for audit and replay.
// RequestRecord 是一条持久化的等待请求。Scores 保留产生 WAIT 决策的评分细目，
// 供审计与回放。
type RequestRecord struct {
	ID               string
	BotID            int64
	ConversationID   string
	Kind             string
	ScopeID          int64
	OriginJobID      int64
	OriginSenderID   int64
	ThreadKey        string
	EvidenceCursor   int64
	State            string
	ReasonCode       string
	SceneID          string
	TotalScore       int
	Scores           map[string]int
	MergedMessageIDs []int64
	LastMessageID    int64
	WaitStartedAt    time.Time
	WaitExpiresAt    time.Time
	Reevaluations    int
	StateVersion     int64
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Open reports whether the request still coordinates a pending wait.
// Open 报告请求是否仍在协调一次未决等待。
func (r RequestRecord) Open() bool { return r.State == RequestStateOpen }

// WaitFinish binds a terminal decision to the open request version it evaluated.
// WaitFinish 将终态决策绑定到评估时的未决请求版本。
type WaitFinish struct {
	RequestID string
	State     string
	Reason    string
	Version   int64
}

func (r RequestRecord) Finish(state, reason string) *WaitFinish {
	return &WaitFinish{RequestID: r.ID, Version: r.StateVersion, State: state, Reason: reason}
}
