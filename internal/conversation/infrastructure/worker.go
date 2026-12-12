// Bounded worker pool with database-enforced conversation ordering.
// 有界工作器池，由数据库限制会话任务顺序。
package infrastructure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	auditcontracts "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	auditdomain "github.com/HappyLadySauceM/Nagi/internal/audit/domain"
	"github.com/HappyLadySauceM/Nagi/internal/conversation/application"
	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outbound "github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
)

// auditSafeSegments removes inline media bytes before segments enter local audit
// JSON. Only stable references may be persisted; raw bytes must stay in object storage.
// auditSafeSegments 在消息段进入本地审计 JSON 前移除内联媒体字节。
// 仅允许持久化稳定引用，原始字节必须留在对象存储。
func auditSafeSegments(segments []obdomain.Segment) []obdomain.Segment {
	if len(segments) == 0 {
		return nil
	}
	safe := make([]obdomain.Segment, 0, len(segments))
	for _, segment := range segments {
		copySegment := segment
		if len(segment.Data) > 0 {
			data := make(map[string]string, len(segment.Data))
			for key, value := range segment.Data {
				if key == "file" && strings.HasPrefix(value, "base64://") {
					data[key] = "[inline]"
					continue
				}
				data[key] = value
			}
			copySegment.Data = data
		}
		safe = append(safe, copySegment)
	}
	return safe
}

// JobProcessor executes the decision pipeline for one job.
// JobProcessor 为单个任务执行决策流水线。
type JobProcessor interface {
	Process(ctx context.Context, job domain.Job) error
}

// WorkerOptions bounds the worker pool.
// WorkerOptions 限定工作器池。
type WorkerOptions struct {
	RenewInterval time.Duration
	Concurrency   int
	MaxPending    int
	PollInterval  time.Duration
	MaxAttempts   int
	RetryBackoff  time.Duration
	// Identity may be nil, in which case traces carry no user dimension.
	// Identity 可为 nil，此时 trace 不携带用户维度。
	Identity *observability.Identities
	// Audit persists local run facts. A write failure is terminal for the job:
	// downstream models and tools must not run without an auditable record.
	// Audit 持久化本地运行事实。写入失败会终止任务：没有可审计记录时，
	// 不得继续调用下游模型或工具。
	Audit auditcontracts.AIRecorder
	// ConfigVersion returns the immutable settings revision used for one run.
	// ConfigVersion 返回本次运行使用的不可变配置修订号。
	ConfigVersion func() int64
	// PrepareRun captures execution settings and their revision together.
	// PrepareRun 一并捕获执行配置及其修订号。
	PrepareRun func(context.Context) (context.Context, int64)
	// ResumeDelivery drains a durable outbound slot independently of generation.
	// ResumeDelivery 独立于生成池续办持久化的出站槽。
	ResumeDelivery        func(context.Context) (bool, error)
	InterruptDecisionRuns func(context.Context) error
	// AfterJobDone observes successful, committed jobs under a shutdown-bound deadline.
	// AfterJobDone 在受停机取消和时限约束的上下文中观测成功提交的任务。
	AfterJobDone func(context.Context, domain.Job) error
	// OnJobCommitted may schedule diagnostic work using the shutdown context.
	// OnJobCommitted 可使用停机上下文调度仅观察的诊断任务。
	OnJobCommitted func(jobCtx, shutdown context.Context, job domain.Job)
}

// Worker polls pending jobs from the database and processes them within a global concurrency bound.
// Worker 从数据库轮询待处理任务，在全局并发上限内处理。
type Worker struct {
	repo      application.Repository
	processor JobProcessor
	opts      WorkerOptions
	logger    *slog.Logger

	pending atomic.Int64
}

// NewWorker validates options and builds the worker.
// NewWorker 校验选项并构建工作器。
func NewWorker(repo application.Repository, processor JobProcessor, opts WorkerOptions, logger *slog.Logger) (*Worker, error) {
	if repo == nil || processor == nil || logger == nil {
		return nil, fmt.Errorf("conversation: worker dependencies required")
	}
	if opts.RenewInterval <= 0 {
		opts.RenewInterval = 30 * time.Second
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = 4
	}
	if opts.MaxPending <= 0 {
		opts.MaxPending = 1000
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 200 * time.Millisecond
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = 5
	}
	if opts.RetryBackoff <= 0 {
		opts.RetryBackoff = 5 * time.Second
	}
	return &Worker{repo: repo, processor: processor, opts: opts, logger: logger}, nil
}

// Run recovers stale jobs and loops until ctx is cancelled; it drains in-flight
// jobs before returning so shutdown never cuts a decision pipeline mid-flight.
// Run 先恢复遗留任务，随后循环直至 ctx 取消；返回前排空在途任务，
// 保证退出不会中断正在执行的决策流水线。
func (w *Worker) Run(ctx context.Context) error {
	if router, ok := w.repo.(interface {
		RouteNext(context.Context) (bool, error)
	}); ok {
		routerCtx, stopRouter := context.WithCancel(ctx)
		routerDone := make(chan struct{})
		defer func() { stopRouter(); <-routerDone }()
		go func() {
			defer close(routerDone)
			ticker := time.NewTicker(w.opts.PollInterval)
			defer ticker.Stop()
			for routerCtx.Err() == nil {
				for i := 0; i < w.opts.MaxPending; i++ {
					work, cancel := context.WithTimeout(routerCtx, 5*time.Second)
					more, err := router.RouteNext(work)
					cancel()
					if err != nil {
						w.logger.Warn("route group input failed", "error", err)
						break
					}
					if !more {
						break
					}
				}
				select {
				case <-routerCtx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	}
	if w.opts.ResumeDelivery != nil {
		resumeDone := make(chan struct{})
		resumeCtx, stopResume := context.WithCancel(ctx)
		defer func() { stopResume(); <-resumeDone }()
		go func() {
			defer close(resumeDone)
			timer := time.NewTicker(w.opts.PollInterval)
			defer timer.Stop()
			for resumeCtx.Err() == nil {
				for i := 0; i < w.opts.MaxPending; i++ {
					attempt, cancel := context.WithTimeout(resumeCtx, 35*time.Second)
					more, err := w.opts.ResumeDelivery(attempt)
					cancel()
					if err != nil {
						w.logger.Warn("resume outbound delivery failed", "error", err)
						break
					}
					if !more {
						break
					}
				}
				select {
				case <-resumeCtx.Done():
					return
				case <-timer.C:
				}
			}
		}()
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	active := map[string]context.CancelFunc{}
	renewalCtx, stopRenewal := context.WithCancel(context.Background())
	defer stopRenewal()
	renewDone := make(chan struct{})
	defer func() { stopRenewal(); <-renewDone }()
	go func() {
		defer close(renewDone)
		ticker := time.NewTicker(w.opts.RenewInterval)
		defer ticker.Stop()
		for {
			select {
			case <-renewalCtx.Done():
				return
			case <-ticker.C:
				mu.Lock()
				tokens := make([]string, 0, len(active))
				for token := range active {
					tokens = append(tokens, token)
				}
				mu.Unlock()
				if renewer, ok := w.repo.(interface {
					RenewClaims(context.Context, []string) ([]string, error)
				}); ok {
					c, cancel := context.WithTimeout(renewalCtx, 5*time.Second)
					renewed, err := renewer.RenewClaims(c, tokens)
					cancel()
					good := map[string]bool{}
					if err == nil {
						for _, token := range renewed {
							good[token] = true
						}
					}
					mu.Lock()
					for _, token := range tokens {
						if !good[token] {
							if job, ok := active[token]; ok {
								job()
							}
						}
					}
					mu.Unlock()
				}
			}
		}
	}()
	defer wg.Wait()
	nextRecovery := time.Time{}
	ticker := time.NewTicker(w.opts.PollInterval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return nil
		}
		if time.Now().After(nextRecovery) {
			nextRecovery = time.Now().Add(30 * time.Second)
			if err := w.repo.RecoverStaleJobs(ctx, domain.RecoveryPolicy{MaxAttempts: w.opts.MaxAttempts, RetryBackoff: w.opts.RetryBackoff}); err != nil {
				w.logger.Warn("recover expired claims failed", "error", err)
			}
			if w.opts.InterruptDecisionRuns != nil {
				if err := w.opts.InterruptDecisionRuns(ctx); err != nil {
					w.logger.Warn("interrupt stale decision runs failed", "error", err)
				}
			}
			if repair, ok := w.repo.(interface{ ReconcileOutgoing(context.Context) error }); ok {
				if err := repair.ReconcileOutgoing(ctx); err != nil {
					w.logger.Warn("reconcile outgoing history failed", "error", err)
				}
			}
		}
		free := w.opts.Concurrency - int(w.pending.Load())
		if free > 0 {
			if free > w.opts.MaxPending {
				free = w.opts.MaxPending
			}
			jobs, err := w.repo.ClaimReadyJobs(ctx, free)
			if err != nil {
				w.logger.Warn("claim jobs failed", "error", err)
			} else {
				for _, job := range jobs {
					jobCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
					jobCtx = auditcontracts.WithMediaRepairContext(jobCtx, ctx)
					mu.Lock()
					active[job.ClaimToken] = cancel
					mu.Unlock()
					w.pending.Add(1)
					wg.Add(1)
					go func(job domain.Job) {
						defer wg.Done()
						defer w.pending.Add(-1)
						defer cancel()
						defer func() { mu.Lock(); delete(active, job.ClaimToken); mu.Unlock() }()
						w.process(jobCtx, ctx, job)
					}(job)
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// process executes the pipeline and records the outcome; panics become failures.
// The job runs on a detached context so graceful shutdown drains in-flight work
// and their terminal state writes instead of severing them.
// process 执行流水线并记录结果；panic 转为任务失败。
// 任务在脱离取消的上下文上执行，优雅关停会等待在途任务及其终态回写完成。
func (w *Worker) process(ctx, shutdown context.Context, job domain.Job) {
	committed := false
	// Only the persisted handoff can parent an attempt, even if the worker has an ambient span.
	// 即使工作器带有上下文 span，也只有已持久化的交接 span 能作为本次处理的父级。
	jobCtx := trace.ContextWithSpanContext(ctx, trace.SpanContext{})
	jobCtx = observability.TraceContext{TraceParent: job.TraceParent, TraceState: job.TraceState}.Restore(jobCtx)
	traceName := "nagi.message.process"
	if trace.SpanContextFromContext(jobCtx).IsValid() {
		traceName = "nagi.message.receive"
	}
	jobCtx = observability.WithTraceName(jobCtx, traceName)
	jobCtx, span := tracer().Start(jobCtx, "nagi.message.process", trace.WithSpanKind(trace.SpanKindConsumer))
	defer span.End()
	observability.SetTraceName(span, traceName)
	// A job without a stored context predates trace propagation; marking it
	// keeps legacy traffic distinguishable from broken propagation.
	// 没有存储上下文的任务早于追踪传播；标注后可将其与传播故障区分开。
	span.SetAttributes(
		attribute.Int64("nagi.job_id", job.ID),
		attribute.Int64("nagi.message_id", job.MessageID),
		attribute.String("nagi.conversation_id", job.ConversationID),
		attribute.String("nagi.scope_type", string(job.Kind)),
		attribute.Bool("nagi.legacy_task", job.TraceParent == ""),
	)
	// The queued message is the worker's input; body export follows the
	// content gate, so a redacted deployment still shows ids and timing.
	// 队列中的消息是工作器的输入；正文导出遵循开关，
	// 因此脱敏部署仍能看到 ID 与耗时。
	observability.RecordObservation(span, "langfuse.observation.input", map[string]any{
		"job_id":          job.ID,
		"message_id":      job.MessageID,
		"conversation_id": job.ConversationID,
		"scope_type":      string(job.Kind),
		"legacy_task":     job.TraceParent == "",
		"text":            job.Message.Text,
	})
	identity := w.opts.Identity.For(job.BotID, job.Message.SenderID, job.TargetID)
	identity.SessionID = job.ConversationID
	observability.SetIdentity(span, identity)
	// Child spans (intent, agent, send) receive the same identity through
	// baggage so Langfuse can filter every observation by session and user.
	// 子 span（意图、生成、发送）通过 baggage 获得同样的身份属性，
	// 使 Langfuse 能按会话与用户过滤每个观测。
	jobCtx = observability.WithIdentity(jobCtx, identity)
	jobCtx = auditcontracts.WithSideEffectState(jobCtx)
	configVersion := int64(0)
	if w.opts.PrepareRun != nil {
		jobCtx, configVersion = w.opts.PrepareRun(jobCtx)
	} else if w.opts.ConfigVersion != nil {
		configVersion = w.opts.ConfigVersion()
	}
	var auditRun auditdomain.AIRun
	var auditEvent auditdomain.AIEvent
	finishAudit := func(status, code string) error {
		if w.opts.Audit == nil || auditRun.ID == "" {
			return nil
		}
		auditcontracts.FinishPendingModelMedia(jobCtx)
		output, err := json.Marshal(map[string]any{"status": status, "error_code": code})
		if err != nil {
			return fmt.Errorf("encode audit output: %w", err)
		}
		if auditEvent.ID != "" {
			if err := w.opts.Audit.FinishEvent(jobCtx, auditEvent.ID, status, code, output); err != nil {
				return fmt.Errorf("finish audit event: %w", err)
			}
		}
		if err := w.opts.Audit.FinishRun(jobCtx, auditRun.ID, status, code); err != nil {
			return fmt.Errorf("finish audit run: %w", err)
		}
		return nil
	}
	defer func() {
		if rec := recover(); rec != nil {
			if committed {
				w.logger.Error("post-completion observer panicked", "job_id", job.ID, "panic", fmt.Sprint(rec))
				return
			}
			w.logger.Error("job processor panicked", "job_id", job.ID, "panic", fmt.Sprint(rec))
			span.RecordError(fmt.Errorf("panic: %v", rec))
			span.SetStatus(codes.Error, "panic")
			if err := finishAudit("failed", "panic"); err != nil {
				span.RecordError(err)
				w.logger.Error("finish audit after panic failed", "job_id", job.ID, "error", err)
			}
			code, attempts := "panic", w.opts.MaxAttempts
			if auditcontracts.SideEffectOccurred(jobCtx) {
				code, attempts = "side_effect_audit_unknown", 1
			}
			w.finish(jobCtx, job.ID, job.ClaimToken, "failed", code, attempts)
		}
	}()
	if w.opts.Audit != nil {
		var err error
		auditRun, err = w.opts.Audit.StartRun(jobCtx, auditdomain.AIRun{
			OperationID:    fmt.Sprintf("job:%d:claim:%s", job.ID, job.ClaimToken),
			JobID:          job.ID,
			BotID:          job.BotID,
			ConversationID: job.ConversationID,
			TraceID:        span.SpanContext().TraceID().String(),
			ConfigVersion:  configVersion,
		})
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "audit_start_failed")
			w.logger.Error("start local ai audit failed", "job_id", job.ID, "error", err)
			w.finish(jobCtx, job.ID, job.ClaimToken, "failed", "audit_start_failed")
			return
		}
		jobCtx = auditcontracts.WithRun(jobCtx, w.opts.Audit, auditRun.ID)
		auditInput := map[string]any{
			"job_id": job.ID, "message_id": job.MessageID, "conversation_id": job.ConversationID,
			"scope_type": string(job.Kind), "target_id": job.TargetID, "sender_id": job.Message.SenderID,
		}
		if observability.ContentEnabled() && !observability.ContentSuppressed(jobCtx) {
			auditInput["segments"] = auditSafeSegments(job.Message.Segments)
			auditInput["text"] = job.Message.Text
		} else {
			auditInput["content_redacted"] = "observability_export_disabled"
		}
		if !job.ClaimedAt.IsZero() {
			auditInput["claimed_at"] = job.ClaimedAt
			auditInput["ready_at"] = job.ReadyAt
		}
		input, marshalErr := json.Marshal(observability.Redact(auditInput))
		if marshalErr != nil {
			span.RecordError(marshalErr)
			span.SetStatus(codes.Error, "audit_start_failed")
			w.finish(jobCtx, job.ID, job.ClaimToken, "failed", "audit_start_failed")
			return
		}
		auditEvent, err = w.opts.Audit.RecordEvent(jobCtx, auditdomain.AIEvent{
			RunID: auditRun.ID, OperationID: "worker.process", Sequence: 0,
			SchemaVersion: 1, Stage: "worker.process", Input: input,
		})
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "audit_start_failed")
			w.logger.Error("start local ai audit event failed", "job_id", job.ID, "error", err)
			if finishErr := finishAudit("failed", "audit_start_failed"); finishErr != nil {
				w.logger.Error("finish partial local ai audit failed", "job_id", job.ID, "error", finishErr)
			}
			w.finish(jobCtx, job.ID, job.ClaimToken, "failed", "audit_start_failed")
			return
		}
	}
	finishAddressCorrection := func(err error) bool {
		var gate *outbound.GateError
		if !errors.As(err, &gate) || gate.Reason != outbound.GateAddressCorrected {
			return false
		}
		if auditErr := finishAudit("cancelled", gate.Reason); auditErr != nil {
			w.logger.Warn("finish reply address correction audit failed", "job_id", job.ID, "error", auditErr)
		}
		return true
	}
	if err := w.processor.Process(jobCtx, job); err != nil {
		if finishAddressCorrection(err) {
			return
		}
		if errors.Is(err, intentcontracts.ErrReplyInputDeferred) {
			if auditErr := finishAudit("done", "reply_input_deferred"); auditErr != nil {
				w.logger.Warn("finish deferred reply audit failed", "job_id", job.ID, "error", auditErr)
			}
			return
		}
		// A WAIT decision parks the job back into the pending queue without
		// counting a failed attempt; the claim is released by the reschedule.
		// WAIT 决策把任务放回 pending 队列且不计失败尝试；认领随重排队一并释放。
		var waitReschedule *domain.WaitRescheduleError
		if errors.As(err, &waitReschedule) {
			rescheduler, canReschedule := w.repo.(interface {
				RescheduleJob(context.Context, int64, string, time.Time) error
			})
			if !canReschedule {
				w.logger.Error("repo cannot reschedule jobs for wait decisions", "job_id", job.ID)
				span.SetStatus(codes.Error, "wait_reschedule_unsupported")
				w.finish(jobCtx, job.ID, job.ClaimToken, "failed", "wait_reschedule_unsupported")
				return
			}
			if rescheduleErr := rescheduler.RescheduleJob(jobCtx, job.ID, job.ClaimToken, waitReschedule.Until); rescheduleErr != nil {
				w.logger.Warn("reschedule waiting job failed", "job_id", job.ID, "error", rescheduleErr)
				span.RecordError(rescheduleErr)
				span.SetStatus(codes.Error, "wait_reschedule_failed")
				if auditErr := finishAudit("failed", "wait_reschedule_failed"); auditErr != nil {
					span.RecordError(auditErr)
				}
				w.finish(jobCtx, job.ID, job.ClaimToken, "failed", "wait_reschedule_failed")
				return
			}
			observability.RecordObservation(span, "langfuse.observation.output", map[string]any{
				"status":                 "done",
				"wait_rescheduled_until": waitReschedule.Until.UTC().Format(time.RFC3339),
			})
			if auditErr := finishAudit("done", "wait_rescheduled"); auditErr != nil {
				span.RecordError(auditErr)
				w.logger.Error("finish audit after wait reschedule failed", "job_id", job.ID, "error", auditErr)
				w.finish(jobCtx, job.ID, job.ClaimToken, "failed", "audit_finish_failed")
				return
			}
			// The job is already pending with a cleared claim, so completion
			// bookkeeping is skipped on purpose.
			// 任务已回到 pending 且认领已清空，因此刻意跳过完成记账。
			return
		}
		if errors.Is(err, outbound.ErrContinuation) {
			if err := finishAudit("done", outbound.GatePending); err != nil {
				w.logger.Warn("finish handed-off audit failed", "job_id", job.ID, "error", err)
			}
			return
		}
		failureCode := "process_error"
		maxAttempts := w.opts.MaxAttempts
		var gate *outbound.GateError
		if errors.As(err, &gate) && gate.Reason == outbound.GateStale {
			failureCode, maxAttempts = gate.Reason, 1
		}
		var noRetry interface{ StopJobRetry() bool }
		if errors.As(err, &noRetry) && noRetry.StopJobRetry() {
			failureCode, maxAttempts = "decision_persistence_failed", 1
		}
		var resume interface{ ResumeWaitDecision() bool }
		if errors.As(err, &resume) && resume.ResumeWaitDecision() {
			failureCode, maxAttempts = "decision_resume", w.opts.MaxAttempts
		}
		var uncertain *auditcontracts.SideEffectUncertainError
		if errors.Is(err, intentcontracts.ErrReplyResultUnknown) {
			failureCode, maxAttempts = intentcontracts.ReplyResultUnknownCode, 1
		} else if errors.Is(err, outbound.ErrPartialDelivery) {
			failureCode, maxAttempts = "partial", 1
		} else if errors.Is(err, auditcontracts.ErrModelMediaStart) {
			failureCode = auditcontracts.ModelMediaStartFailureCode
			maxAttempts = 1
		} else if errors.As(err, &uncertain) || auditcontracts.SideEffectOccurred(jobCtx) {
			failureCode = "side_effect_audit_unknown"
			maxAttempts = 1
		}
		w.logger.Warn("job processed with failure", "job_id", job.ID, "error", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, failureCode)
		observability.RecordObservation(span, "langfuse.observation.output", map[string]any{
			"status": "failed",
		})
		if errors.Is(err, auditcontracts.ErrModelMediaStart) {
			finishCtx, cancel := context.WithTimeout(context.WithoutCancel(jobCtx), 5*time.Second)
			defer cancel()
			jobCtx = finishCtx
		}
		if auditErr := finishAudit("failed", failureCode); auditErr != nil {
			span.RecordError(auditErr)
			span.SetStatus(codes.Error, "audit_finish_failed")
			w.logger.Error("finish local ai audit failed", "job_id", job.ID, "error", auditErr)
			w.finish(jobCtx, job.ID, job.ClaimToken, "failed", failureCode, maxAttempts)
			return
		}
		w.finish(jobCtx, job.ID, job.ClaimToken, "failed", failureCode, maxAttempts)
		return
	}
	if reader, ok := w.repo.(interface {
		DeliveryError(context.Context, int64) error
	}); ok {
		if err := reader.DeliveryError(jobCtx, job.ID); err != nil {
			if finishAddressCorrection(err) {
				return
			}
			span.RecordError(err)
			span.SetStatus(codes.Error, "delivery_incomplete")
			if auditErr := finishAudit("failed", "delivery_incomplete"); auditErr != nil {
				span.RecordError(auditErr)
				span.SetStatus(codes.Error, "audit_finish_failed")
				w.logger.Error("finish local ai audit failed", "job_id", job.ID, "error", auditErr)
				w.finish(jobCtx, job.ID, job.ClaimToken, "failed", "audit_finish_failed")
				return
			}
			w.finish(jobCtx, job.ID, job.ClaimToken, "failed", "delivery_incomplete")
			return
		}
	}
	if err := finishAudit("done", ""); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "audit_finish_failed")
		w.logger.Error("finish local ai audit failed", "job_id", job.ID, "error", err)
		code, attempts := "audit_finish_failed", w.opts.MaxAttempts
		if auditcontracts.SideEffectOccurred(jobCtx) {
			code, attempts = "side_effect_audit_unknown", 1
		}
		w.finish(jobCtx, job.ID, job.ClaimToken, "failed", code, attempts)
		return
	}
	observability.RecordObservation(span, "langfuse.observation.output", map[string]any{
		"status": "done",
	})
	if w.finish(jobCtx, job.ID, job.ClaimToken, "done", "") != nil {
		return
	}
	committed = true
	if w.opts.OnJobCommitted != nil && shutdown.Err() == nil {
		w.opts.OnJobCommitted(jobCtx, shutdown, job)
	}
	if w.opts.AfterJobDone == nil {
		return
	}
	// Claim renewal can cancel jobCtx after the commit releases the claim.
	// 提交释放认领后，续租流程可能取消 jobCtx。
	observeCtx, cancel := context.WithTimeout(context.WithoutCancel(jobCtx), 2*time.Second)
	defer cancel()
	stop := context.AfterFunc(shutdown, cancel)
	defer stop()
	if shutdown.Err() != nil {
		cancel()
	}
	if err := w.opts.AfterJobDone(observeCtx, job); err != nil {
		w.logger.Warn("post-completion observation failed", "job_id", job.ID, "error", err)
	}
}

// finish records the terminal job state inside its own span so a completed job
// is never mistaken for a delivered message.
// finish 在独立 span 中记录任务终态，避免把任务完成误认为消息已送达。
func (w *Worker) finish(ctx context.Context, jobID int64, claim, status, code string, maxAttempts ...int) error {
	ctx, span := tracer().Start(ctx, "nagi.message.finalize")
	defer span.End()
	span.SetAttributes(attribute.String("nagi.job.status", status))
	if code != "" {
		span.SetAttributes(attribute.String("nagi.error_code", code))
	}
	observability.RecordObservation(span, "langfuse.observation.output", map[string]any{
		"status":     status,
		"error_code": code,
	})
	var err error
	if status == "done" {
		err = w.repo.CompleteJob(ctx, jobID, claim)
	} else {
		attempts := w.opts.MaxAttempts
		if len(maxAttempts) > 0 {
			attempts = maxAttempts[0]
		}
		err = w.repo.FailJob(ctx, jobID, code, w.opts.RetryBackoff, attempts, claim)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "persist_terminal_state")
		w.logger.Warn("record job outcome failed", "job_id", jobID, "status", status, "error", err)
	}
	return err
}
