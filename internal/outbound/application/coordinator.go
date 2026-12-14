// Package application coordinates reservations and settlements of the
// outbound delivery ledger.
// outbound/application 协调出站投递台账的预留与落定。
package application

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	outboundcontracts "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
)

// Repository persists the delivery ledger; implemented by infrastructure.
// Repository 持久化投递台账；由 infrastructure 实现。
type Repository interface {
	Reserve(ctx context.Context, in domain.ReserveInput) (domain.Record, error)
	MarkSending(ctx context.Context, id string, claim ...string) error
	Settle(ctx context.Context, id string, outcome Outcome, claim ...string) error
	HasDelivered(ctx context.Context, jobID int64) (bool, error)
}

// Request describes one message to reserve inside an agent run.
// Request 描述一次 Agent 运行内待预留的一条消息。
type Request struct {
	ClaimToken     string
	JobID          int64
	BotID          int64
	ConversationID string
	RunID          string
	ToolCallID     string
	Text           string
	TargetKind     string
	TargetID       int64
	Action         string
	Payload        string
	ChargeChars    int
	Limits         domain.Limits
}

// Outcome is the terminal state of one delivery attempt.
// Outcome 是一次投递尝试的终态。
type Outcome struct {
	ReceiptAt         *time.Time
	Status            domain.Status
	PlatformMessageID int64
	ErrorCode         string
}

// Coordinator is the single entry point for ledger writes.
// Coordinator 是台账写入的唯一入口。
type Coordinator struct {
	repo Repository
}

// NewCoordinator validates dependencies and builds the coordinator.
// NewCoordinator 校验依赖并构建协调器。
func NewCoordinator(repo Repository) (*Coordinator, error) {
	if repo == nil {
		return nil, fmt.Errorf("outbound: repository required")
	}
	return &Coordinator{repo: repo}, nil
}

// Reserve allocates the next sequence and run budget for one message. The
// repository performs the allocation under a per-job row lock, so concurrent
// callers of the same run never share a sequence or exceed the budget.
// Reserve 为一条消息分配下一个序号与回合预算。仓储在按任务的行锁下完成分配，
// 同一运行的并发调用不会复用序号或超额。
func (c *Coordinator) Reserve(ctx context.Context, req Request) (domain.Record, error) {
	if req.JobID <= 0 || req.BotID <= 0 {
		return domain.Record{}, fmt.Errorf("outbound: reserve requires job and bot id")
	}
	if req.ConversationID == "" {
		return domain.Record{}, fmt.Errorf("outbound: reserve requires conversation id")
	}
	if req.Text == "" && req.ChargeChars == 0 {
		return domain.Record{}, fmt.Errorf("outbound: reserve requires non-empty text")
	}
	if reads := memory.ConsentReads(ctx); len(reads) > 0 {
		if err := memory.ValidateCrossGroupOutput(ctx); err != nil {
			return domain.Record{}, err
		}
		var payload map[string]any
		if req.Payload == "" {
			payload = map[string]any{"message": req.Text, "segments": []map[string]any{{"type": "text", "data": map[string]string{"text": req.Text}}}}
		} else if err := json.Unmarshal([]byte(req.Payload), &payload); err != nil || payload == nil {
			return domain.Record{}, fmt.Errorf("outbound: invalid cross-group reply payload")
		}
		payload["cross_group_fact"] = true
		payload["consent_read_digest"] = memory.ConsentReadDigest(reads)
		wire, err := json.Marshal(payload)
		if err != nil {
			return domain.Record{}, err
		}
		req.Payload = string(wire)
	}
	if revision := outboundcontracts.ReplyInputRevision(ctx); revision > 0 {
		var payload map[string]any
		if req.Payload != "" {
			if err := json.Unmarshal([]byte(req.Payload), &payload); err != nil || payload == nil {
				return domain.Record{}, fmt.Errorf("outbound: invalid revised reply payload")
			}
		} else {
			payload = map[string]any{"message": req.Text}
		}
		payload["reply_input_revision"] = revision
		wire, err := json.Marshal(payload)
		if err != nil {
			return domain.Record{}, err
		}
		req.Payload = string(wire)
		req.ToolCallID = fmt.Sprintf("%s:inputs:%d", req.ToolCallID, revision)
	}
	return c.repo.Reserve(ctx, domain.ReserveInput{
		JobID:          req.JobID,
		ClaimToken:     req.ClaimToken,
		BotID:          req.BotID,
		ConversationID: req.ConversationID,
		RunID:          req.RunID,
		ToolCallID:     req.ToolCallID,
		Text:           req.Text,
		TargetKind:     req.TargetKind,
		TargetID:       req.TargetID,
		Action:         req.Action,
		Payload:        req.Payload,
		ChargeChars:    req.ChargeChars,
		Limits:         req.Limits,
	})
}

// MarkSending advances one reserved record to sending; the platform call must
// only happen after this succeeds.
// MarkSending 把一条已预留记录推进为 sending；只有调用成功后才能发起平台发送。
func (c *Coordinator) MarkSending(ctx context.Context, id string, claim ...string) error {
	if id == "" {
		return fmt.Errorf("outbound: mark sending requires record id")
	}
	return c.repo.MarkSending(ctx, id, claim...)
}

// RememberReceipt keeps the acknowledged platform ID available for recovery during settlement.
// RememberReceipt 结算期间保存已确认的平台 ID 供恢复使用。
func (c *Coordinator) RememberReceipt(ctx context.Context, id string, receipt int64, receivedAt time.Time, claim string) error {
	if repo, ok := c.repo.(interface {
		RememberReceipt(context.Context, string, int64, time.Time, string) error
	}); ok {
		return repo.RememberReceipt(ctx, id, receipt, receivedAt, claim)
	}
	return nil
}

// AttachStreamedFocus forwards a declaration for the confirmed first reply paragraph.
// AttachStreamedFocus 为已确认送达的首段转交回合声明。
func (c *Coordinator) AttachStreamedFocus(ctx context.Context, jobID int64, claim string, focus outboundcontracts.InteractionFocus) error {
	if repo, ok := c.repo.(interface {
		AttachStreamedFocus(context.Context, int64, string, outboundcontracts.InteractionFocus) error
	}); ok {
		return repo.AttachStreamedFocus(ctx, jobID, claim, focus)
	}
	return nil
}

// Settle records the terminal state of one sending record.
// Settle 记录一条 sending 记录的终态。
func (c *Coordinator) Settle(ctx context.Context, id string, outcome Outcome, claim ...string) error {
	if id == "" {
		return fmt.Errorf("outbound: settle requires record id")
	}
	if !outcome.Status.Settleable() {
		return fmt.Errorf("outbound: settle %s: %w", id, domain.ErrInvalidSettlement)
	}
	return c.repo.Settle(ctx, id, outcome, claim...)
}

// HasDelivered reports whether the job already has a record whose delivery is
// confirmed or unknown, which makes retrying the run unsafe.
// HasDelivered 报告该任务是否已有确认送达或结果不明的记录，
// 存在时重跑会产生重复消息。
func (c *Coordinator) HasDelivered(ctx context.Context, jobID int64) (bool, error) {
	if jobID <= 0 {
		return false, fmt.Errorf("outbound: has delivered requires job id")
	}
	return c.repo.HasDelivered(ctx, jobID)
}

// HasDeliveredTo reports whether this job already delivered to one concrete
// conversation target. Cross-conversation sends must not suppress the source
// conversation's own reply.
// HasDeliveredTo 报告该任务是否已向指定会话投递；跨会话发送不得吞掉来源会话的回复。
func (c *Coordinator) HasDeliveredTo(ctx context.Context, jobID int64, kind string, targetID int64) (bool, error) {
	if jobID <= 0 {
		return false, fmt.Errorf("outbound: has delivered requires job id")
	}
	if kind == "" || targetID <= 0 {
		return c.repo.HasDelivered(ctx, jobID)
	}
	if reader, ok := c.repo.(interface {
		HasDeliveredTo(context.Context, int64, string, int64) (bool, error)
	}); ok {
		return reader.HasDeliveredTo(ctx, jobID, kind, targetID)
	}
	return c.repo.HasDelivered(ctx, jobID)
}

// DeliveryError reports incomplete deliveries without replaying the run.
// DeliveryError 报告未完成的投递，避免重放整轮。
func (c *Coordinator) DeliveryError(ctx context.Context, jobID int64) error {
	if reader, ok := c.repo.(interface {
		DeliveryError(context.Context, int64) error
	}); ok {
		return reader.DeliveryError(ctx, jobID)
	}
	return fmt.Errorf("outbound: delivery summary unavailable")
}

// Cancel releases a reservation that has not reached the platform.
// Cancel 释放尚未进入平台调用的预留。
func (c *Coordinator) Cancel(ctx context.Context, id string, claim ...string) error {
	if repo, ok := c.repo.(interface {
		Cancel(context.Context, string, ...string) error
	}); ok {
		return repo.Cancel(ctx, id, claim...)
	}
	return fmt.Errorf("outbound: cancel unavailable")
}

// CancelPendingReplyInput refunds a prepared reply interrupted before its first write.
// CancelPendingReplyInput 退回首次写入前因待处理入站而中断的预留。
func (c *Coordinator) CancelPendingReplyInput(ctx context.Context, id, claim string) error {
	if repo, ok := c.repo.(interface {
		CancelPendingReplyInput(context.Context, string, string) error
	}); ok {
		return repo.CancelPendingReplyInput(ctx, id, claim)
	}
	return c.Cancel(ctx, id, claim)
}

// RecordDenied persists a run termination without claiming a platform attempt.
// RecordDenied 持久化运行拒绝原因，不将其算作平台发送尝试。
func (c *Coordinator) RecordDenied(ctx context.Context, jobID int64, reason string, claim ...string) error {
	if repo, ok := c.repo.(interface {
		RecordDenied(context.Context, int64, string, ...string) error
	}); ok {
		return repo.RecordDenied(ctx, jobID, reason, claim...)
	}
	return fmt.Errorf("outbound: outcome recorder unavailable")
}

// RecordRefusal attributes a refused tool call without blocking the job.
// RecordRefusal 记录被拒绝的工具调用，但不阻断任务。
func (c *Coordinator) RecordRefusal(ctx context.Context, jobID int64, reason string, claim ...string) error {
	if repo, ok := c.repo.(interface {
		RecordRefusal(context.Context, int64, string, ...string) error
	}); ok {
		return repo.RecordRefusal(ctx, jobID, reason, claim...)
	}
	return fmt.Errorf("outbound: refusal recorder unavailable")
}

// ValidateReserved checks a prepared message against the latest limits.
// ValidateReserved 使用最新额度检查已预留的消息。
func (c *Coordinator) ValidateReserved(ctx context.Context, id string, limits domain.Limits) error {
	if repo, ok := c.repo.(interface {
		ValidateReserved(context.Context, string, domain.Limits) error
	}); ok {
		return repo.ValidateReserved(ctx, id, limits)
	}
	return fmt.Errorf("outbound: reservation validation unavailable")
}
