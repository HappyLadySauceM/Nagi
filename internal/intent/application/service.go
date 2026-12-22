// Package application implements the conversation decision pipeline.
// intent/application 实现会话决策流水线。
package application

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	media "github.com/HappyLadySauceM/Nagi/internal/media/contracts"
	memorycontracts "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	auditcontracts "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	outboundcontracts "github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	scopecontracts "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
)

// SemanticDecider answers the fixed scene-classification contract;
// implementations must be fail-closed on malformed or out-of-range responses.
// SemanticDecider 回答固定场景分类契约；实现必须对畸形或越界响应关闭式失败。
type SemanticDecider interface {
	Decide(ctx context.Context, in domain.Input) (domain.Classification, error)
}

// HistoryReader supplies authorized recent messages for decision context.
// HistoryReader 提供用于决策上下文的已授权近期消息。
type HistoryReader interface {
	RecentIntentMessages(ctx context.Context, conversationID string, limit int) ([]domain.Message, error)
}

// ActivityReader supplies bot reply metadata for the rate rules. It reads
// timestamps and counts only — never bodies.
// ActivityReader 为频率规则提供机器人发言元数据；仅读取时间戳与计数，不含正文。
type ActivityReader interface {
	BotReplyMeta(ctx context.Context, conversationID string) (lastReplyAt time.Time, repliesLastHour int, err error)
}

// DecisionRecorder persists final decisions for later evaluation.
// DecisionRecorder 持久化最终决策，供后续评估。
type DecisionRecorder interface {
	Record(ctx context.Context, jobID int64, decision domain.FinalDecision, claim ...string) error
}

// ReplyExecutor acts on reply decisions, e.g. generating and sending a response.
// ReplyExecutor 对回复决策执行动作，例如生成并发送回复。
type ReplyExecutor interface {
	ExecuteReply(ctx context.Context, task domain.Task, history []domain.Message) error
}

// TranscriptRecorder stores the corrected transcript of one inbound job.
// TranscriptRecorder 保存一条入站任务的修正转写。
type TranscriptRecorder interface {
	SaveTranscript(ctx context.Context, jobID int64, claim, text string) error
}

// SilenceStore persists directed personal silences.
// SilenceStore 持久化定向个人静默。
type SilenceStore interface {
	Silence(ctx context.Context, botID int64, kind string, scopeID int64, userID int64, ttl time.Duration) error
	Lift(ctx context.Context, botID int64, kind string, scopeID int64, userID int64) error
	Silenced(ctx context.Context, botID int64, kind string, scopeID int64, userID int64) (bool, error)
}

// semanticResultGuard revalidates disclosed memory before using a semantic answer.
// semanticResultGuard 在使用语义回答前复核已披露的记忆。
type semanticResultGuard interface {
	WithSemanticResult(context.Context, domain.Input, domain.Classification, func() error) (string, error)
}

// decisionPersistenceError stops the worker from replaying after a model action.
// decisionPersistenceError 在模型操作后阻止工作器自动重放。
type decisionPersistenceError struct{ cause error }

func (e decisionPersistenceError) Error() string    { return e.cause.Error() }
func (e decisionPersistenceError) Unwrap() error    { return e.cause }
func (decisionPersistenceError) StopJobRetry() bool { return true }

type decisionRecoveryJournal interface {
	SaveDecisionRecovery(context.Context, domain.Task, domain.FinalDecision) error
	LoadDecisionRecovery(context.Context, domain.Task) (domain.FinalDecision, bool, error)
	BeginDecisionReply(context.Context, domain.Task, string) (bool, error)
}

type decisionRunJournal interface {
	StartDecisionRun(context.Context, domain.Task) (string, bool, error)
	AppendDecisionStep(context.Context, domain.Task, string, int, string, contracts.LiveDecisionFacts) error
	RecordDecisionRun(context.Context, int64, domain.FinalDecision, string) error
	CommittedDecision(context.Context, int64, string) (domain.Decision, string, error)
	FailDecisionRun(context.Context, domain.Task, string, string, string) error
}

// RuntimeConfig is the per-call view of the editable settings. The decider
// reads it on every task so a saved change applies to the next decision
// without restarting the process.
// RuntimeConfig 是可编辑配置的单次调用视图。决策器在每个任务上读取它，
// 保存后的改动因此对下一次决策生效，无需重启进程。
type RuntimeConfig struct {
	GroupParticipation bool
	Enabled            bool
	AIEnabled          bool
	IntentTokens       int
	Provider           string
	Model              string
	Engine             domain.EngineConfig
}

// RuntimeConfigProvider reports the current runtime configuration; nil means
// the static options are authoritative.
// RuntimeConfigProvider 报告当前运行配置；nil 表示以静态 Options 为准。
type RuntimeConfigProvider func() RuntimeConfig

type runtimeConfigKey struct{}

// WithRuntimeConfig fixes the decision settings for one execution.
// WithRuntimeConfig 固定单次执行的决策配置。
func WithRuntimeConfig(ctx context.Context, cfg RuntimeConfig) context.Context {
	return context.WithValue(ctx, runtimeConfigKey{}, cfg)
}

type TopicHistory func(context.Context, domain.Task, []int64) ([]domain.Message, error)

// Options configure the decider.
// Options 配置决策器。
type Options struct {
	TopicHistory TopicHistory
	Media        media.Transcriber
	Transcripts  TranscriptRecorder
	Semantic     SemanticDecider
	History      HistoryReader
	Activity     ActivityReader // 可为 nil；nil 时退回历史推导 / may be nil; falls back to history
	Scopes       scopecontracts.Authorizer
	Recorder     DecisionRecorder
	Executor     ReplyExecutor // 可为 nil / may be nil
	// QueueLearning prioritizes the authorized inbound source for asynchronous extraction.
	// QueueLearning 把已授权的入站原文加入异步提取的优先队列。
	QueueLearning func(context.Context, memorycontracts.LearningRequest) error
	// Silences is optional; without it personal silence is never active.
	// Silences 可选；缺失时个人静默永不生效。
	Silences     SilenceStore
	Engine       domain.EngineConfig
	IntentTokens int
	Provider     string
	Model        string
	BotName      string
	// Dynamic optionally overrides the static values above per task.
	// Dynamic 可选地按任务覆盖上面的静态取值。
	Dynamic     RuntimeConfigProvider
	CallName    func(ctx context.Context, botID int64) (name, source string)
	BotNickname func(botID int64) string
	// GroupNickname resolves the bot's nickname in one group conversation.
	// GroupNickname 解析机器人在某个群会话中的群昵称。
	GroupNickname func(ctx context.Context, botID int64, targetType string, targetID int64) string
	Logger        *slog.Logger
}

// Decider orchestrates preprocessing, semantic classification, rules and reply dispatch.
// Decider 编排预处理、语义判定、规则和回复分发。
type Decider struct {
	media         media.Transcriber
	transcripts   TranscriptRecorder
	scopes        scopecontracts.Authorizer
	topicHistory  TopicHistory
	history       HistoryReader
	activity      ActivityReader
	semantic      SemanticDecider
	recorder      DecisionRecorder
	executor      ReplyExecutor
	queueLearning func(context.Context, memorycontracts.LearningRequest) error
	silences      SilenceStore
	engine        domain.EngineConfig
	intentTokens  int
	provider      string
	model         string
	botName       string
	callName      func(context.Context, int64) (string, string)
	botNickname   func(botID int64) string
	groupNickname func(ctx context.Context, botID int64, targetType string, targetID int64) string
	dynamic       RuntimeConfigProvider
	logger        *slog.Logger
}

// NewDecider validates dependencies and builds the decider.
// NewDecider 校验依赖并构建决策器。
func NewDecider(opts Options) (*Decider, error) {
	if opts.Logger == nil || opts.Scopes == nil || opts.Recorder == nil {
		return nil, fmt.Errorf("intent: logger, scopes and recorder are required")
	}
	return &Decider{
		logger: opts.Logger, scopes: opts.Scopes, recorder: opts.Recorder,
		media: opts.Media, transcripts: opts.Transcripts, semantic: opts.Semantic,
		topicHistory: opts.TopicHistory, history: opts.History, activity: opts.Activity,
		executor: opts.Executor, queueLearning: opts.QueueLearning, silences: opts.Silences,
		engine: opts.Engine, intentTokens: opts.IntentTokens,
		provider: opts.Provider, model: opts.Model, botName: opts.BotName,
		callName: opts.CallName, botNickname: opts.BotNickname, groupNickname: opts.GroupNickname, dynamic: opts.Dynamic,
	}, nil
}

func tracer() trace.Tracer {
	return otel.GetTracerProvider().Tracer("github.com/HappyLadySauceM/Nagi/internal/intent")
}

// RuntimeConfig view resolution.
// RuntimeConfig 视图解析。
func (d *Decider) runtimeFor(ctx context.Context) RuntimeConfig {
	if cfg, ok := ctx.Value(runtimeConfigKey{}).(RuntimeConfig); ok {
		return cfg
	}
	if d.dynamic != nil {
		cfg := d.dynamic()
		if cfg.IntentTokens <= 0 {
			cfg.IntentTokens = d.intentTokens
		}
		return cfg
	}
	return RuntimeConfig{
		Enabled:      true,
		AIEnabled:    true,
		IntentTokens: d.intentTokens,
		Provider:     d.provider,
		Model:        d.model,
		Engine:       d.engine,
	}
}

// currentCallIdentity freezes the dual-name identity of one account.
// currentCallIdentity 冻结单个账号的双名身份。
func (d *Decider) currentCallIdentity(ctx context.Context, botID int64) *domain.CallIdentity {
	identity := domain.CallIdentity{BotID: botID}
	if d.callName != nil {
		identity.CallName, identity.CallNameSource = d.callName(ctx, botID)
	}
	if d.botNickname != nil {
		identity.QQNickname, identity.QQNicknameSource = d.botNickname(botID), "qq_profile"
	}
	return &identity
}

// MetadataSignals assembly.
// MetadataSignals 组装。
func (d *Decider) metadataSignals(ctx context.Context, task domain.Task, in domain.Input) domain.MetadataSignals {
	meta := ParticipationMetadata(in)
	if d.silences != nil && task.Message.SenderID > 0 {
		silenced, err := d.silences.Silenced(ctx, task.BotID, task.Kind, task.TargetID, task.Message.SenderID)
		if err != nil {
			d.logger.Warn("load personal silence failed", "error", err, "job_id", task.JobID)
		}
		meta.Silenced = silenced
		meta.SilenceUnknown = err != nil
	}
	return meta
}

// ParticipationMetadata derives the message signals that need no live policy reads.
// ParticipationMetadata 从消息派生无需实时读取策略的寻址和问题信号。
func ParticipationMetadata(in domain.Input) domain.MetadataSignals {
	meta := domain.MetadataSignals{
		Explicit:        in.MentionsBot() || in.RepliesToBot(),
		SelfMessage:     in.Task.Message.IsSelf(in.Task.BotID),
		PrivateQuestion: in.Task.Kind == "private" && questionEvidence(in.Task.Message.Text),
	}
	if in.GroupParticipation && in.Task.Kind == "group" {
		collectAddressSignals(in, &meta)
	} else {
		meta.NameCalled, meta.NameReferenceOnly = nameCalled(in)
	}
	return meta
}

// nameCalled reports whether the message text opens with a configured call
// name (call name or QQ nickname), case-insensitive. The boundary accepts
// punctuation, whitespace, end-of-text, or a non-latin rune directly after a
// latin name — "nagi在不在" is as much a summon as "nagi!在不在".
// nameCalled 报告消息文本是否以配置的呼叫名（呼叫名或 QQ 昵称）开头，
// 大小写不敏感。边界接受标点、空白、文本结尾，或拉丁名后直接跟非拉丁字符——
// "nagi在不在" 与 "nagi!在不在" 同样是召唤。
func nameCalled(in domain.Input) (summoned, referenceOnly bool) {
	if in.CallIdentity == nil || in.CallIdentity.BotID != in.Task.BotID {
		return false, false
	}
	return domain.NameCall(in.Task.Message.Text, in.CallNames())
}

// questionEvidence reports whether private message text carries question
// evidence: a question mark anywhere or a 吗/嘛/么 suffix.
// questionEvidence 报告私聊消息文本是否带疑问证据：任意问号或吗/嘛/么后缀。
func questionEvidence(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	if strings.ContainsAny(text, "？?") {
		return true
	}
	return strings.HasSuffix(text, "吗") || strings.HasSuffix(text, "嘛") || strings.HasSuffix(text, "么")
}

// ProcessTask resolves the policy fresh, classifies the message, applies
// mandatory rules, records the decision and dispatches any eligible reply.
// ProcessTask 即时解析策略，执行分类与强制规则，记录决策并分发允许的回复。
func (d *Decider) ProcessTask(ctx context.Context, task domain.Task) (runErr error) {
	ctx = memorycontracts.WithTopicRound(ctx)
	runtime := d.runtimeFor(ctx)
	policy, err := d.scopes.Resolve(ctx, task.BotID, scopedomain.ScopeType(task.Kind), task.TargetID)
	if err != nil {
		// Retryable infrastructure failure: hand the error back to the worker.
		// 可重试的基础设施故障：把错误交还给工作器。
		return fmt.Errorf("intent: resolve policy: %w", err)
	}
	recovery, _ := d.recorder.(decisionRecoveryJournal)
	if recovery != nil {
		decision, found, err := recovery.LoadDecisionRecovery(ctx, task)
		if err != nil {
			return decisionPersistenceError{cause: err}
		}
		if found {
			if decision.Snapshot == nil || decision.Snapshot.Input.DialogueVersion != domain.DialogueVersion {
				return nil
			}
			d.prioritizeLearning(ctx, task, decision)
			if err := d.applyCommittedReplyInput(ctx, task, decision); err != nil {
				return err
			}
			if !decision.Snapshot.Input.GenerationEligible || !policy.Enabled || !policy.StoreMessages ||
				policy.ReplyMode == scopedomain.ModeObserveOnly || decision.ReasonCode == auditcontracts.ModelMediaStartFailureCode {
				return nil
			}
			snapshot := decision.Snapshot.Input
			if snapshot.GroupParticipation && !task.Message.CreatedAt.IsZero() && time.Since(task.Message.CreatedAt) >= domain.GroupParticipationFreshness {
				return nil
			}
			history := replyHistory(domain.Input{Recent: snapshot.Recent, Policy: policy, Task: task}, decision)
			return d.executeDecidedReply(ctx, task, decision, runtime, recovery, history)
		}
	}
	if runtime.Enabled && (task.Kind != "private" || task.HasPrivatePeer()) && d.media != nil && policy.PermissionGranted("media.voice.transcribe") && policy.Enabled && policy.StoreMessages && policy.ReplyMode != scopedomain.ModeObserveOnly {
		text, err := d.media.Transcribe(ctx, task.BotID, task.Segments, task.Message.Text)
		latest, resolveErr := d.scopes.Resolve(ctx, task.BotID, scopedomain.ScopeType(task.Kind), task.TargetID)
		if resolveErr != nil {
			return resolveErr
		}
		if !latest.Enabled || !latest.StoreMessages || latest.ReplyMode == scopedomain.ModeObserveOnly || !latest.PermissionGranted("media.voice.transcribe") {
			return nil
		}
		policy = latest
		if err == nil && text != task.Message.Text {
			if d.transcripts != nil {
				if err = d.transcripts.SaveTranscript(ctx, task.JobID, task.ClaimToken, text); err != nil {
					return err
				}
			}
			task.Message.Text = text
			task.Segments = markTranscribedSegments(task.Segments)
		} else if err != nil {
			if errors.Is(err, media.ErrArchiveFailed) {
				return err
			}
			task.Message.Text += " [语音未能转写]"
		}
	}
	journal, _ := d.recorder.(decisionRunJournal)
	if !runtime.Enabled {
		recordClassificationSkip(ctx, "pipeline_disabled")
		d.logger.Debug("intent pipeline disabled; job skipped", "job_id", task.JobID)
		if journal == nil || auditcontracts.RunID(ctx) == "" {
			return nil
		}
	}
	runID := uuid.NewString()
	modelReturned := false
	semanticStarted := false
	persist := func(op func(context.Context) error) error {
		err := op(ctx)
		if err == nil || journal == nil || !modelReturned {
			return err
		}
		if ctx.Err() == nil {
			retryCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			defer cancel()
			if retryErr := op(retryCtx); retryErr == nil {
				return nil
			}
		}
		return decisionPersistenceError{cause: err}
	}
	if journal != nil {
		id, owned, err := journal.StartDecisionRun(ctx, task)
		if err != nil || !owned {
			return err
		}
		runID = id
		defer func() {
			if runErr == nil || errors.Is(runErr, contracts.ErrReplyInputDeferred) {
				return
			}
			state, reason := "failed", "decision_failed"
			var persistence decisionPersistenceError
			if errors.As(runErr, &persistence) {
				reason = "decision_persistence_failed"
			}
			if ctx.Err() != nil && reason != "decision_persistence_failed" {
				state, reason = "interrupted", "decision_cancelled"
			}
			if semanticStarted && !errors.Is(runErr, auditcontracts.ErrModelMediaStart) {
				state, reason = "interrupted", "semantic_result_unknown"
			}
			finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if err := journal.FailDecisionRun(finalCtx, task, runID, state, reason); err != nil {
				d.logger.Warn("close decision run failed", "error", err)
			}
		}()
	}
	step := func(sequence int, kind string, facts contracts.LiveDecisionFacts) error {
		if journal == nil {
			return nil
		}
		return persist(func(writeCtx context.Context) error {
			return journal.AppendDecisionStep(writeCtx, task, runID, sequence, kind, facts)
		})
	}

	if !runtime.Enabled {
		if err := step(2, domain.StepPreprocess, contracts.LiveDecisionFacts{ReasonCode: "pipeline_disabled"}); err != nil {
			return err
		}
		in := domain.Input{Task: task, Policy: policy, Provider: runtime.Provider, Model: runtime.Model}
		return d.finishSimple(ctx, task, in, runID, "pipeline_disabled", "pipeline_disabled", journal)
	}

	in := domain.Input{
		Task: task, Policy: policy, Now: time.Now(), Engine: runtime.Engine, Provider: runtime.Provider, Model: runtime.Model,
		UseParticipantContext: task.Kind == "group" && task.JobID > 0 && task.ClaimToken != "",
	}
	preReason := domain.ParticipationTriggerReason(in, domain.MetadataSignals{SelfMessage: task.Message.IsSelf(task.BotID)})
	if err := step(2, domain.StepPreprocess, contracts.LiveDecisionFacts{ReasonCode: preReason}); err != nil {
		return err
	}
	if preReason != "" {
		recordClassificationSkip(ctx, preReason)
		return d.finishSimple(ctx, task, in, runID, preReason, preReason, journal)
	}

	in, historyDegraded, err := d.prepareDecisionInput(ctx, in, runtime)
	if err != nil {
		return err
	}
	meta := d.metadataSignals(ctx, task, in)
	if in.GroupParticipation && !task.Message.CreatedAt.IsZero() && in.Now.Sub(task.Message.CreatedAt) >= domain.GroupParticipationFreshness {
		recordClassificationSkip(ctx, domain.ReasonParticipationTriggerStale)
		return d.finishSimple(ctx, task, in, runID, domain.ReasonNoResponseNeeded, domain.ReasonParticipationTriggerStale, journal)
	}
	if err := step(3, domain.StepContext, contracts.LiveDecisionFacts{HistorySkipped: in.HistoryWindowSkipped, HistoryDegraded: historyDegraded}); err != nil {
		return err
	}

	// Intent-based scopes use structured semantics, with a focused review when warranted.
	// 意图模式使用结构化语义判定，在有必要时进行定向复核。
	in.ClassificationSkip = d.classificationSkip(in, runtime, meta)
	asked := in.ClassificationSkip == ""
	var cls domain.Classification
	var latency int64
	pictures := d.pictures(ctx, task)
	if asked {
		semanticStarted = journal != nil
		if err := step(4, domain.StepClassify, contracts.LiveDecisionFacts{}); err != nil {
			return decisionPersistenceError{cause: err}
		}
		cls, latency = d.decideSemantic(ctx, in)
		modelReturned = true
		if startFailed := cls.FailureCode == auditcontracts.ModelMediaStartFailureCode; startFailed {
			if journal != nil {
				finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				defer cancel()
				_ = journal.FailDecisionRun(finalCtx, task, runID, "interrupted", "semantic_media_start")
			}
			return auditcontracts.ErrModelMediaStart
		}
	} else {
		cls = LocalAddressClassification(in, meta)
		if meta.LocalReason != "" {
			cls.ParticipationFreeze, err = d.localReplyInputFreeze(ctx, task)
			if err != nil {
				return err
			}
		}
		recordClassificationSkip(ctx, in.ClassificationSkip)
	}
	hard := domain.EvaluateParticipationRules(in, cls, meta)
	decision := composeParticipationDecision(in, cls, hard, latency)
	if err := d.commitDecision(ctx, task, in, runtime, &decision, cls, meta, hard, asked, pictures, latency, runID, journal, persist, step); err != nil {
		return err
	}
	d.prioritizeLearning(ctx, task, decision)
	if err := d.applyCommittedReplyInput(ctx, task, decision); err != nil {
		return err
	}
	d.logger.Info("intent decided",
		"job_id", task.JobID, "decision", string(decision.Decision),
		"reason", decision.ReasonCode, "latency_ms", latency)
	return d.executeDecidedReply(ctx, task, decision, runtime, recovery, replyHistory(in, decision))
}

func (d *Decider) prioritizeLearning(ctx context.Context, task domain.Task, decision domain.FinalDecision) {
	if d.queueLearning == nil || decision.Snapshot == nil || !decision.Snapshot.Input.IntentAsked {
		return
	}
	classification := decision.Snapshot.Classification
	participation := classification.GroupParticipation
	if !classification.Available || classification.BackgroundFailure != "" || classification.FailureCode != "" ||
		classification.Control != domain.ControlNone || participation == nil || participation.Status != "complete" ||
		participation.DialogueVersion != domain.DialogueVersion || participation.Addressee != "bot" ||
		participation.MessageState != domain.MessageStateComplete ||
		participation.MemoryAction != "remember" && participation.MemoryAction != "correct" {
		return
	}
	if err := d.queueLearning(ctx, memorycontracts.LearningRequest{BotID: task.BotID, TargetID: task.TargetID, UserID: task.Message.SenderID,
		JobID: task.JobID, Kind: task.Kind, ConversationID: task.ConversationID, ClaimToken: task.ClaimToken}); err != nil {
		d.logger.Warn("prioritize memory extraction failed", "job_id", task.JobID, "error", err)
	}
}

// finishSimple records a decision that ended before classification.
// finishSimple 记录在分类前结束的决策。
func (d *Decider) finishSimple(ctx context.Context, task domain.Task, in domain.Input,
	runID, reason, skipReason string, journal decisionRunJournal,
) error {
	decision := domain.FinalDecision{Decision: domain.DecisionSilent, ReasonCode: reason, RunID: runID, FlowVersion: domain.FlowVersion}
	decision.Steps = []domain.Step{{
		Index: 0, Phase: domain.StepPreprocess, NodeID: domain.NodePreprocess, NodeVersion: 1,
		Status: domain.NodeStatusExecuted, Branch: "blocked", ReasonCode: reason,
		Summary: domain.ReasonText(reason),
	}}
	decision.Steps = append(decision.Steps, domain.Step{
		Index: 1, Phase: domain.StepFinal, NodeID: domain.NodeDecision, NodeVersion: 2,
		Status: domain.NodeStatusExecuted, Branch: string(decision.Decision), ReasonCode: reason, Summary: domain.ReasonText(reason),
		Detail: map[string]any{"Decision": string(decision.Decision), "ReasonCode": reason},
	})
	var finishAudit func(string, string, any) error
	if worker := auditcontracts.RunID(ctx); worker != "" && journal != nil {
		event, err := auditcontracts.StartEvent(ctx, "intent.decision", map[string]any{"policy_version": domain.GroupParticipationVersion, "skip_reason": skipReason})
		if err != nil {
			return err
		}
		if event != nil {
			finishAudit = func(status, code string, output any) error {
				return auditcontracts.FinishEvent(ctx, event, status, code, output)
			}
			decision.Provider, decision.Model = in.Provider, in.Model
			decision.Snapshot = &domain.DecisionSnapshot{RunID: runID, Version: domain.SnapshotVersion, FlowVersion: domain.FlowVersion,
				Input:          domain.SnapshotInput{DialogueVersion: domain.DialogueVersion, WorkerAuditRunID: worker, GroupParticipation: in.GroupParticipation},
				Classification: domain.Classification{FailureCode: skipReason},
				MissingFields:  []string{"input", "classification"},
			}
		}
	}
	var recordErr error
	if journal != nil {
		recordErr = journal.RecordDecisionRun(ctx, task.JobID, decision, task.ClaimToken)
	} else {
		recordErr = d.recorder.Record(ctx, task.JobID, decision, task.ClaimToken)
	}
	if recordErr != nil {
		if finishAudit != nil {
			_ = finishAudit("failed", "decision_record_failed", nil)
		}
		return fmt.Errorf("intent: record decision: %w", recordErr)
	}
	if finishAudit != nil {
		committed, committedReason, err := journal.CommittedDecision(ctx, task.JobID, runID)
		if err != nil {
			_ = finishAudit("failed", "decision_read_failed", nil)
			return decisionPersistenceError{cause: err}
		}
		output := map[string]any{"decision": map[string]any{"Decision": string(committed), "ReasonCode": committedReason, "RunID": runID, "FlowVersion": domain.FlowVersion, "IntentAsked": false}}
		if err := finishAudit("succeeded", "", output); err != nil {
			return decisionPersistenceError{cause: err}
		}
	}
	d.logger.Info("intent decided",
		"job_id", task.JobID, "decision", string(decision.Decision),
		"reason", decision.ReasonCode, "latency_ms", int64(0))
	return nil
}

// applyControl executes the control side effects of mandatory rules.
// applyControl 执行强制规则的控制副作用。
func (d *Decider) applyControl(ctx context.Context, task domain.Task, hard domain.HardRule) error {
	switch hard.TaskAction {
	case domain.TaskActionMute:
		if d.silences != nil {
			if err := d.silences.Silence(ctx, task.BotID, task.Kind, task.TargetID, task.Message.SenderID, silenceTTL); err != nil {
				return fmt.Errorf("intent: apply silence: %w", err)
			}
		}
	case domain.TaskActionUnmute:
		if d.silences != nil {
			if err := d.silences.Lift(ctx, task.BotID, task.Kind, task.TargetID, task.Message.SenderID); err != nil {
				return fmt.Errorf("intent: lift silence: %w", err)
			}
		}
	}
	return nil
}

// silenceTTL is the default lifetime of a personal silence command.
// silenceTTL 是个人静默指令的默认有效期。
const silenceTTL = 4 * time.Hour

func composeParticipationDecision(in domain.Input, cls domain.Classification, hard domain.HardRule, latency int64) domain.FinalDecision {
	decision := domain.FinalDecision{
		Decision: hard.Action, ReasonCode: hard.ReasonCode, HardRule: hard.RuleID,
		ControlIntent: string(cls.Control), ControlTask: hard.TaskAction, LatencyMS: latency,
		Provider: in.Provider, Model: in.Model,
	}
	if in.GroupParticipation {
		decision.ScoreBreakdown.PolicyVersion = domain.GroupParticipationVersion
	}
	if p := cls.GroupParticipation; p != nil {
		decision.Target = p.Addressee
	}
	return decision
}

// replyHistory returns the authorized history handed to the reply executor.
// replyHistory 返回交给回复执行器的授权历史。
func replyHistory(in domain.Input, decision domain.FinalDecision) []domain.Message {
	history := replyEvidence(in, decision)
	if !in.Policy.AllowHistoryRead {
		return history
	}
	var participation *domain.GroupParticipationResult
	scopedParticipation := false
	if decision.Snapshot != nil {
		snapshot := decision.Snapshot
		participation = snapshot.Classification.GroupParticipation
		scopedParticipation = snapshot.Input.GroupParticipation || participation != nil
		history = slices.Clone(history)
		for _, evidence := range snapshot.Input.GroupParticipationEvidence {
			if !slices.ContainsFunc(history, func(message domain.Message) bool { return message.MessageID == evidence.MessageID }) {
				history = append(history, evidence)
			}
		}
	}
	if participation != nil && participation.DialogueVersion == domain.DialogueVersion {
		plan := domain.PlanReply(decision.Decision, participation)
		return plannedReplyHistory(in.Task, history, participation, plan)
	}
	refs := make(map[int64]bool)

	if participation != nil && participation.Status == "complete" {
		switch participation.Relation {
		case domain.GroupRelationContinuation:
			if participation.CandidateBound && participation.TaskScope != "new_request" {
				refs[participation.BoundReplyMessageID] = true
				if participation.BoundSourceMessageID != 0 {
					refs[participation.BoundSourceMessageID] = true
				}
			}
		case domain.GroupRelationDirected:
			if participation.ReplyPath == domain.ReplyPathHistory && (in.Task.Kind == "private" || participation.HistoricalReplyID != 0) ||
				participation.HistoricalReplyID != 0 && participation.TaskScope != "new_request" {
				for _, id := range participation.EvidenceMessageIDs {
					refs[id] = true
				}
			}
		case domain.GroupRelationOpen:
			for _, id := range participation.EvidenceMessageIDs {
				refs[id] = true
			}
		}
	}
	if in.Focus != nil && strings.HasPrefix(decision.ReasonCode, "focus_") {
		refs[in.Focus.MessageID] = true
		refs[in.Focus.SourceMessageID] = true
	}
	selectedTurn := scopedParticipation && participation != nil && participation.Relation == domain.GroupRelationContinuation && participation.CandidateBound && participation.TaskScope != "new_request"
	if !scopedParticipation {
		if in.Task.Kind != "group" {
			return history
		}
		if called, _ := nameCalled(in); !called && !in.MentionsBot() && !slices.ContainsFunc(in.Task.Segments, func(s obdomain.Segment) bool { return s.Type == obdomain.SegReply }) {
			return history
		}
	}
	history = slices.DeleteFunc(slices.Clone(history), func(m domain.Message) bool {
		return m.MessageID == 0 || (!refs[m.MessageID] && (selectedTurn || !in.Task.QuotesMessage(m.MessageID))) || m.MessageID == in.Task.Message.MessageID
	})
	slices.SortStableFunc(history, func(a, b domain.Message) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.RowID, b.RowID))
	})
	return history
}

func plannedReplyHistory(task domain.Task, history []domain.Message, participation *domain.GroupParticipationResult, plan *domain.ReplyPlan) []domain.Message {
	if plan.Participation == domain.ParticipationSilent {
		return nil
	}
	ids := make(map[int64]int, len(history))
	for _, message := range history {
		ids[message.MessageID]++
	}
	var filtered []domain.Message
	for _, m := range history {
		if m.MessageID == 0 || m.MessageID == task.Message.MessageID || ids[m.MessageID] != 1 {
			continue
		}
		if slices.ContainsFunc(plan.TaskMaterials, func(ref domain.ReplyMaterial) bool {
			return ref.RowID == m.RowID && ref.MessageID == m.MessageID && ref.SenderID == m.SenderID
		}) {
			filtered = append(filtered, m)
			continue
		}
		if task.QuotesMessage(m.MessageID) {
			if len(plan.TaskMaterials) == 0 {
				filtered = append(filtered, m)
				continue
			}
			if task.Kind == "group" && m.SenderID > 0 && m.SenderID != task.Message.SenderID && !m.IsSelf(task.BotID) &&
				m.RowID > 0 && m.RowID < task.Message.RowID && !m.CreatedAt.After(task.Message.CreatedAt) {
				m.Text, m.Segments, m.MentionSegments, m.QuoteIdentityOnly = "", nil, nil, true
				filtered = append(filtered, m)
				continue
			}
		}
		if participation == nil || !plan.NeedsInformation("history") || !slices.Contains(participation.EvidenceMessageIDs, m.MessageID) {
			continue
		}
		if task.Kind == "group" {
			if plan.SocialTurn() || plan.SubjectResolution == domain.SubjectAmbiguous || plan.NeedsInformation("personal_memory") || plan.NeedsInformation("group_memory") ||
				m.RowID <= 0 || m.RowID >= task.Message.RowID || m.CreatedAt.After(task.Message.CreatedAt) {
				continue
			}
			m.TopicBackground = true
		} else if m.SenderID != task.Message.SenderID {
			continue
		}
		filtered = append(filtered, m)
	}
	slices.SortStableFunc(filtered, func(a, b domain.Message) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.RowID, b.RowID))
	})
	if task.Kind == "group" {
		filtered = boundGroupBackground(filtered)
	}
	return filtered
}

// Keep the latest optional evidence within budget. Bound turns and quotes are mandatory.
// 只限制最新的可选背景，已绑定回合及明确引用不占这份预算。
func boundGroupBackground(messages []domain.Message) []domain.Message {
	remaining, budget := 6, 1500
	meter := contextbudget.For("")
	for i := len(messages) - 1; i >= 0; i-- {
		m := &messages[i]
		if !m.TopicBackground {
			continue
		}
		cost := meter.Count(m.Text) + 16
		if remaining == 0 || cost > budget {
			*m = domain.Message{}
			continue
		}
		remaining--
		budget -= cost
	}
	return slices.DeleteFunc(messages, func(m domain.Message) bool { return m.MessageID == 0 })
}

func replyEvidenceRole(task domain.Task, msg domain.Message) string {
	if msg.TopicBackground {
		return "topic_background"
	}
	if task.QuotesMessage(msg.MessageID) {
		return "quoted_message"
	}
	return "history"
}

func replyEvidence(in domain.Input, decision domain.FinalDecision) []domain.Message {
	if !in.Policy.AllowHistoryRead {
		return nil
	}
	focus := in.Focus
	if focus == nil || decision.Decision != domain.DecisionReply || !strings.HasPrefix(decision.ReasonCode, "focus_") || focus.MessageID == 0 {
		return in.Recent
	}
	insert := func(message domain.Message) {
		for _, m := range in.Recent {
			if m.IsSelf(in.Task.BotID) == message.IsSelf(in.Task.BotID) && m.MessageID == message.MessageID {
				return
			}
		}
		idx := 0
		for idx < len(in.Recent) && !in.Recent[idx].CreatedAt.After(message.CreatedAt) {
			idx++
		}
		in.Recent = slices.Insert(slices.Clone(in.Recent), idx, message)
	}
	if in.SemanticV3 && !in.FixedBackground && !focus.InvitationSourceAt.IsZero() && focus.InteractionKind == "invitation" &&
		focus.OwnerSenderID == in.Task.Message.SenderID && focus.SourceMessageID != 0 && focus.OutboundID != "" && in.ActiveFocus() {
		text := []rune(groupEvidence(domain.Message{Text: focus.SourceText}, in.Now, "confirmed_invitation").Text)
		insert(domain.Message{MessageID: focus.SourceMessageID, SenderID: focus.OwnerSenderID, Text: string(text[:min(len(text), 192)]), CreatedAt: focus.InvitationSourceAt})
	}
	insert(domain.Message{MessageID: focus.MessageID, SenderID: in.Task.BotID, IsBot: true, Text: focus.Text, CreatedAt: focus.SentAt})
	return in.Recent
}

func (d *Decider) classificationSkip(in domain.Input, runtime RuntimeConfig, meta domain.MetadataSignals) string {
	switch {
	case !runtime.AIEnabled:
		return "intent_disabled"
	case meta.LocalReason != "":
		return meta.LocalReason
	case d.semantic == nil:
		return "classifier_unconfigured"
	case in.Policy.ReplyMode == scopedomain.ModeMentionOnly:
		return "mention_only"
	default:
		return ""
	}
}

const classifyMetadata = "langfuse.observation.metadata."

func recordClassificationSkip(ctx context.Context, reason string) {
	_, span := tracer().Start(ctx, "nagi.intent.classify")
	span.SetAttributes(attribute.String(classifyMetadata+"model_status", "skipped"), attribute.String(classifyMetadata+"skip_reason", reason))
	span.End()
}

// decideSemantic runs the classification call with prompt snapshot and usage.
// decideSemantic 执行分类调用，附带 Prompt 快照与用量。
func (d *Decider) decideSemantic(ctx context.Context, in domain.Input) (domain.Classification, int64) {
	ctx, span := tracer().Start(ctx, "nagi.intent.classify")
	defer span.End()
	start := time.Now()
	answer, err := d.semantic.Decide(ctx, in)
	latency := time.Since(start).Milliseconds()
	if errors.Is(err, auditcontracts.ErrModelMediaStart) {
		answer.FailureCode = auditcontracts.ModelMediaStartFailureCode
	} else if err != nil {
		if answer.FailureCode == "" {
			answer.FailureCode = "classification_call_failed"
		}
		d.logger.Warn("intent classification failed")
	}
	status := "failed"
	if answer.ModelEvidence.Partial {
		status = "partial"
	} else if answer.Available && err == nil {
		status = "complete"
	}
	if v3 := answer.SemanticV3; v3 != nil {
		span.SetAttributes(attribute.String(classifyMetadata+"schema_version", domain.SemanticV3Schema))
		if wire := v3.SystemOneWire; wire != nil {
			span.SetAttributes(attribute.String(classifyMetadata+"systemone_question_hash", wire.QuestionHash), attribute.Bool(classifyMetadata+"systemone_call_name_present", wire.CallNamePresent))
		}
		if v3.Status == "skipped" {
			status = "skipped"
			if len(v3.Issues) == 1 {
				switch v3.Issues[0] {
				case "invalid_input", "invalid_image", "unsupported_image", "image_unavailable", "cancelled", auditcontracts.ModelMediaStartFailureCode:
					span.SetAttributes(attribute.String(classifyMetadata+"skip_reason", v3.Issues[0]))
				}
			}
		}
	}
	switch reason := answer.BackgroundFailure; reason {
	case "background_destination_unavailable", "background_destination_changed", "background_scope_denied", "background_history_denied", "background_disclosure_denied", "background_role_unavailable", "background_memory_unavailable", "background_impression_changed", "background_participant_changed", "background_evidence_missing", "participation_source_unavailable", "semantic_replay_budget_exhausted":
		if answer.ExternalRequests == 0 && answer.UnknownRequests == 0 {
			status = "skipped"
			span.SetAttributes(attribute.String(classifyMetadata+"skip_reason", reason))
		} else {
			span.SetAttributes(attribute.String(classifyMetadata+"background_failure", reason))
		}
	case "semantic_dispatch_unknown", "semantic_response_unusable":
		span.SetAttributes(attribute.String(classifyMetadata+"background_failure", reason))
	}
	span.SetAttributes(
		attribute.Int64("nagi.intent.latency_ms", latency),
		attribute.Bool("nagi.intent.available", answer.Available),
		attribute.String(classifyMetadata+"model_status", status),
		attribute.Bool(classifyMetadata+"focus_relation_required", in.ActiveFocus()),
	)
	output := map[string]any{"available": answer.Available, "model_status": status}
	if scene, ok := domain.SceneByID(answer.PrimaryScene); answer.Available && ok {
		span.SetAttributes(attribute.String("nagi.intent.scene", scene.ID))
		output["scene"] = scene.ID
	}
	if target := answer.ModelEvidence.Target; target.Valid() {
		span.SetAttributes(attribute.String(classifyMetadata+"target", string(target)))
		output["target"] = string(target)
	}
	if relation := answer.ModelEvidence.FocusRelation; relation.Valid() && in.ActiveFocus() {
		span.SetAttributes(attribute.String(classifyMetadata+"focus_relation", string(relation)))
		output["focus_relation"] = string(relation)
	}

	failureCode := answer.FailureCode
	if answer.ModelEvidence.CallFailed {
		failureCode = "classification_call_failed"
	}
	switch failureCode {
	case "classification_call_failed", "classification_invalid", auditcontracts.ModelMediaStartFailureCode:
		span.SetAttributes(attribute.String(classifyMetadata+"failure_code", failureCode))
		output["failure"] = failureCode
	}
	observability.RecordObservation(span, "langfuse.observation.output", output)
	return answer, latency
}

func (d *Decider) pictures(ctx context.Context, task domain.Task) *media.PictureSummary {
	if reader, ok := d.recorder.(interface {
		DecisionPictures(context.Context, int64, int64) (media.PictureSummary, error)
	}); ok {
		measured, err := reader.DecisionPictures(ctx, task.BotID, task.JobID)
		if err == nil {
			return &measured
		}
	}
	return nil
}

// executeDecidedReply dispatches the reply for a durable decision.
// executeDecidedReply 为已持久化的决策分发回复。
func (d *Decider) executeDecidedReply(ctx context.Context, task domain.Task, decision domain.FinalDecision,
	runtime RuntimeConfig, recovery decisionRecoveryJournal, history []domain.Message,
) error {
	if decision.Decision == domain.DecisionReply && d.executor != nil && runtime.AIEnabled {
		if task.Kind == "private" && !task.HasPrivatePeer() {
			return nil
		}
		if decision.ReasonCode == domain.ReasonOpenGroupReply && !runtime.Engine.AllowProactive {
			return nil
		}
		if decision.Snapshot != nil {
			frozen := decision.Snapshot.Input.Policy
			current, err := scopecontracts.ResolveConversation(ctx, d.scopes, task.BotID, task.Kind, task.TargetID)
			if err != nil {
				return err
			}
			usedHistory := len(history) > 0 || decision.Snapshot.Input.GroupParticipation && decision.Snapshot.Input.IntentAsked && frozen.AllowHistoryRead
			if !current.Enabled || !current.StoreMessages || current.ReplyMode == scopedomain.ModeObserveOnly ||
				frozen.ReplyMode != "" && current.ReplyMode != frozen.ReplyMode ||
				usedHistory && (!current.AllowHistoryRead || current.Version != frozen.Version || current.TemplateVersion != frozen.TemplateVersion) {
				return nil
			}
			if decision.ReasonCode == domain.ReasonOpenGroupReply && (!current.AllowProactive || current.ProactiveVersion != frozen.ProactiveVersion || current.Version != frozen.Version) {
				return nil
			}
			_, explicit := current.ToolPermissions["qq.reply.current"]
			if (current.EffectiveToolPermissions != nil || explicit) && !current.PermissionGranted("qq.reply.current") {
				return nil
			}
			if d.silences != nil {
				silenced, err := d.silences.Silenced(ctx, task.BotID, task.Kind, task.TargetID, task.Message.SenderID)
				if err != nil || silenced {
					return err
				}
			}
		}
		if recovery != nil {
			started, err := recovery.BeginDecisionReply(ctx, task, decision.RunID)
			if err != nil {
				return decisionPersistenceError{cause: err}
			}
			if !started {
				return nil
			}
		}
		if decision.Snapshot != nil {
			input := decision.Snapshot.Input
			task.ReplyMode = input.Policy.ReplyMode
			task.ReplyParticipation = input.GroupParticipation
			task.IndependentQuestion = input.IndependentQuestion
			if p := decision.Snapshot.Classification.GroupParticipation; p != nil && p.Status == "complete" {
				if p.DialogueVersion == domain.DialogueVersion {
					task.ReplyPlan = domain.PlanReply(decision.Decision, p)
					task.ReplyPlan.ProactiveVersion = input.Policy.ProactiveVersion
					task.ReplyPlan.PolicyVersion, task.ReplyPlan.TemplateVersion = input.Policy.Version, input.Policy.TemplateVersion
					// Group replies already carry selected evidence. Older details require an authorized search.
					// 群聊已有选定的证据，更早的细节按需授权检索。
					if task.Kind == "private" && input.Policy.AllowHistoryRead && d.topicHistory != nil && !task.ReplyPlan.SocialTurn() && task.ReplyPlan.SubjectResolution != domain.SubjectAmbiguous && !task.ReplyPlan.NeedsInformation("personal_memory") && !task.ReplyPlan.NeedsInformation("group_memory") {
						extra, err := d.topicHistory(ctx, task, p.EvidenceMessageIDs)
						if err != nil {
							d.logger.Warn("topic history unavailable", "job_id", task.JobID)
						} else {
							history = mergePrivateHistory(task, history, extra)
						}
					}
					for _, message := range history {
						if slices.ContainsFunc(task.ReplyPlan.TaskMaterials, func(material domain.ReplyMaterial) bool {
							return material.RowID == message.RowID && material.MessageID == message.MessageID && material.SenderID == message.SenderID
						}) {
							continue
						}
						if message.TopicBackground && task.Kind == "group" {
							task.ReplyPlan.TopicEvidence = append(task.ReplyPlan.TopicEvidence, message.MessageID)
						}
						task.ReplyPlan.HistoryMaterials = append(task.ReplyPlan.HistoryMaterials, domain.ReplyMaterial{RowID: message.RowID, MessageID: message.MessageID, SenderID: message.SenderID, Role: replyEvidenceRole(task, message)})
					}
					task.ReplyPath = task.ReplyPlan.Path()
				} else {
					task.ReplyPath = p.ReplyPath
				}
				task.MergeBeforeSend = task.Kind == "group" && !task.ReplyPlan.SocialTurn() && (p.Relation == domain.GroupRelationDirected ||
					p.Relation == domain.GroupRelationContinuation && p.CandidateBound)
			} else if task.Kind == "group" && !decision.Snapshot.Classification.Available && (decision.ReasonCode == domain.ReasonExplicitMention || decision.ReasonCode == domain.ReasonDirectNameCall) {
				task.ReplyPlan = domain.PlanReply(decision.Decision, nil)
				task.ReplyPlan.ReadOnlyFallback = true
				task.ReplyPlan.PolicyVersion, task.ReplyPlan.TemplateVersion = input.Policy.Version, input.Policy.TemplateVersion
				task.ReplyPlan.InformationNeeds = []string{"history"}
				task.ReplyPath = task.ReplyPlan.Path()
			}
		}
		if plan := task.ReplyPlan; plan != nil && (plan.Participation == domain.ParticipationOptional || plan.DigestID != "" || plan.Binding != nil || len(plan.TaskMaterials)+len(plan.HistoryMaterials)+len(plan.MemorySubjects) > 0) {
			if fence, ok := d.recorder.(interface {
				WithReplyPlanDisclosure(context.Context, domain.Task, func() error) error
			}); ok {
				check := func(ctx context.Context, use func() error) error {
					return fence.WithReplyPlanDisclosure(ctx, task, use)
				}
				if err := check(ctx, func() error { return nil }); err != nil {
					if plan.Participation == domain.ParticipationOptional && errors.Is(err, contracts.ErrReplyInputPolicyChanged) {
						d.logger.Info("proactive reply yielded before generation", "job_id", task.JobID)
						return nil
					}
					if errors.Is(err, contracts.ErrReplyInputPolicyChanged) {
						return errors.Join(contracts.ErrReplyDraftInvalid, err)
					}
					return err
				}
				ctx = contracts.WithReplyInputDisclosure(ctx, check)
				review := func(ctx context.Context) error { return check(ctx, func() error { return nil }) }
				ctx = contracts.WithReplyPlanReview(ctx, review)
				ctx = outboundcontracts.WithFirstSendReview(ctx, review)
				ctx = outboundcontracts.WithBeforeOtherWrite(ctx, review)
			} else {
				return errors.Join(contracts.ErrReplyDraftInvalid, contracts.ErrReplyInputPolicyChanged)
			}
		}
		return d.executor.ExecuteReply(ctx, task, history)
	}
	return nil
}

// prepareDecisionInput assembles context within authorization boundaries.
// prepareDecisionInput 在授权边界内装配上下文。
func (d *Decider) prepareDecisionInput(ctx context.Context, in domain.Input, runtime RuntimeConfig) (domain.Input, bool, error) {
	in.GroupParticipation = (in.Task.Kind == "group" || in.Task.Kind == "private") && in.Policy.ReplyMode == scopedomain.ModeIntentBased
	in.CallIdentity = d.currentCallIdentity(ctx, in.Task.BotID)
	if d.groupNickname != nil && in.Task.Kind == "group" {
		in.CallIdentity.GroupNickname = strings.TrimSpace(d.groupNickname(ctx, in.Task.BotID, in.Task.Kind, in.Task.TargetID))
	}
	in.Provider, in.Model = runtime.Provider, runtime.Model
	var degraded bool
	if in.Task.ConversationID != "" {
		var err error
		readQuote := slices.ContainsFunc(in.Task.Segments, func(s obdomain.Segment) bool { return s.Type == obdomain.SegReply })
		in.Recent, in.Activity, degraded, err = d.loadContext(ctx, in.Task, in.Policy, readQuote)
		if err != nil {
			return in, degraded, err
		}
	} else {
		in.Recent = nil
		in.Activity = domain.BotActivity{Known: true}
	}
	if len(in.Recent) > 0 {
		in.Recent, _ = in.HistoryBeforeCurrent()
		in.Recent = slices.DeleteFunc(in.Recent, func(m domain.Message) bool {
			return !in.Task.QuotesMessage(m.MessageID)
		})
	}
	return in, degraded, nil
}

// loadContext reads the authorized history and the rate-rule metadata inside
// one span; the span exists even when history reads are unauthorized.
// loadContext 在单个 span 内读取授权历史与频率规则元数据；
// 即使未授权读取历史，该 span 仍然存在。
func (d *Decider) loadContext(ctx context.Context, task domain.Task, policy scopedomain.Policy, readHistory bool) ([]domain.Message, domain.BotActivity, bool, error) {
	ctx, span := tracer().Start(ctx, "nagi.intent.load_context")
	defer span.End()
	span.SetAttributes(attribute.Bool("nagi.history_allowed", policy.AllowHistoryRead))
	// History bodies stay out of the payload: they can be dozens of messages,
	// and the count is enough to explain the decision.
	// 历史正文不进入载荷：它可能包含几十条消息，条数已足以解释决策。
	intentTokens := d.runtimeFor(ctx).IntentTokens
	observability.RecordObservation(span, "langfuse.observation.input", map[string]any{
		"conversation_id": task.ConversationID,
		"intent_tokens":   intentTokens,
		"history_allowed": policy.AllowHistoryRead,
	})

	var history []domain.Message
	degraded := false
	if policy.Enabled && policy.StoreMessages && policy.AllowHistoryRead && readHistory && d.history != nil {
		var err error
		if task.Kind == "group" && (task.Message.RowID > 0 || task.JobID == 0 && !task.Message.CreatedAt.IsZero()) {
			if reader, ok := d.history.(interface {
				RecentGroupIntentMessages(context.Context, domain.Task, time.Duration, int) ([]domain.Message, error)
			}); ok {
				history, err = reader.RecentGroupIntentMessages(ctx, task, domain.GroupWindow, groupScanLimit)
			} else {
				err = fmt.Errorf("intent: anchored history unavailable")
			}
		} else {
			history, err = d.history.RecentIntentMessages(ctx, task.ConversationID, groupScanLimit)
		}
		if err != nil {
			// Degrade to current-message-only instead of failing the job.
			// 降级为仅使用当前消息，而不是让任务失败。
			span.RecordError(err)
			span.SetAttributes(attribute.Bool("nagi.history_degraded", true))
			d.logger.Warn("load conversation history failed", "error", err)
			history = nil
			degraded = true
		}
	}
	// Rate-rule metadata is fetched regardless of history authorization; a
	// storage failure fails the job (retryable) rather than bypassing the gate.
	// 频率规则元数据与历史授权无关；存储故障使任务失败（可重试）而不是绕过闸门。
	var activity domain.BotActivity
	if d.activity != nil && task.Kind == "group" && policy.ReplyMode == scopedomain.ModeIntentBased {
		lastReplyAt, repliesLastHour, err := d.activity.BotReplyMeta(ctx, task.ConversationID)
		if err != nil {
			span.RecordError(err)
			return nil, domain.BotActivity{}, degraded, fmt.Errorf("intent: load bot activity: %w", err)
		}
		activity = domain.BotActivity{Known: true, LastReplyAt: lastReplyAt, RepliesLastHour: repliesLastHour}
	}
	span.SetAttributes(
		attribute.Int("nagi.context_count", len(history)),
		attribute.Bool("nagi.activity_known", activity.Known),
	)
	observability.RecordObservation(span, "langfuse.observation.output", map[string]any{
		"context_count":  len(history),
		"activity_known": activity.Known,
		"history_read":   policy.AllowHistoryRead && readHistory,
	})
	return history, activity, degraded, nil
}

// commitDecision mirrors the explainable facts, records the decision with its
// snapshot and keeps the audit projection aligned.
// commitDecision 镜像可解释事实，记录决策与快照，并保持审计投影一致。
func (d *Decider) commitDecision(ctx context.Context, task domain.Task, in domain.Input, runtime RuntimeConfig,
	decision *domain.FinalDecision, cls domain.Classification, meta domain.MetadataSignals, hard domain.HardRule,
	asked bool, pictures *media.PictureSummary, latency int64, runID string,
	journal decisionRunJournal, persist func(func(context.Context) error) error,
	step func(int, string, contracts.LiveDecisionFacts) error,
) error {
	startFailed := cls.FailureCode == auditcontracts.ModelMediaStartFailureCode
	errOrStartFailure := func(err error) error {
		if startFailed {
			return auditcontracts.ErrModelMediaStart
		}
		return err
	}
	var finishAudit func(context.Context, string, string, map[string]any) error
	commit := func() error {
		decision.RunID = runID
		decision.FlowVersion = domain.FlowVersion
		if hard.Action != domain.DecisionReply {
			if p := cls.GroupParticipation; p != nil {
				projected := *p
				projected.SubjectResolution, projected.MemorySubjects = domain.SubjectNone, nil
				cls.GroupParticipation = &projected
			}
			if freeze := cls.ParticipationFreeze; freeze != nil && freeze.Dialogue != nil && freeze.Dialogue.Final != nil {
				projected, audit, final := *freeze, *freeze.Dialogue, *freeze.Dialogue.Final
				final.SubjectResolution, final.MemorySubjects = domain.SubjectNone, nil
				audit.Final, projected.Dialogue = &final, &audit
				cls.ParticipationFreeze = &projected
			}
		}
		decision.Steps = dialogueSteps(in, cls, meta, hard, *decision, asked)
		if err := step(5, domain.StepRules, contracts.LiveDecisionFacts{RuleID: hard.RuleID, Branch: string(hard.Action), ReasonCode: hard.ReasonCode}); err != nil {
			return errOrStartFailure(err)
		}
		if err := step(6, "decision_ready", contracts.LiveDecisionFacts{Decision: string(decision.Decision), ReasonCode: decision.ReasonCode}); err != nil {
			return errOrStartFailure(err)
		}
		if err := d.applyControl(ctx, task, hard); err != nil {
			return err
		}
		if cls.ParticipationFreeze != nil {
			cls.ParticipationFreeze.Metadata = &meta
		}
		decision.Snapshot = &domain.DecisionSnapshot{
			Version: domain.SnapshotVersion, FlowVersion: domain.FlowVersion, RunID: runID,
			Input: domain.SnapshotInput{
				DialogueVersion:  domain.DialogueVersion,
				DialogueMetadata: &meta,
				IntentImage:      cls.IntentImage,
				Pictures:         pictures, WorkerAuditRunID: auditcontracts.RunID(ctx),
				MediaEvidenceVersion: media.ModelMediaVersion, IntentAsked: asked,
				GenerationEligible: decision.Decision == domain.DecisionReply && d.executor != nil && runtime.AIEnabled,
				Task:               snapshotTask(in), BotName: in.BotName, CallIdentity: in.CallIdentity,
				Recent: snapshotRecent(in), GroupParticipation: in.GroupParticipation,
				GroupParticipationEvidence: snapshotGroupParticipationEvidence(in, cls),
				GroupParticipationFreeze:   cls.ParticipationFreeze,
				IndependentQuestion:        independentQuestion(in, cls),
				HistoryWindowSkipped:       in.HistoryWindowSkipped, Activity: in.Activity,
				Policy: in.Policy, Engine: in.Engine, Now: in.Now,
			},
			Classification: cls, Prompt: in.Prompt, HardRule: hard,
		}
		event, err := auditcontracts.StartEvent(ctx, "intent.decision", map[string]any{
			"job_id":          task.JobID,
			"conversation_id": task.ConversationID,
			"config": map[string]any{
				"provider":      runtime.Provider,
				"model":         runtime.Model,
				"intent_tokens": runtime.IntentTokens,
			},
			"scene": decision.SceneID,
		})
		if err != nil {
			if startFailed {
				return auditcontracts.ErrModelMediaStart
			}
			if asked && journal != nil {
				return decisionPersistenceError{cause: err}
			}
			return err
		}
		finishAudit = func(ctx context.Context, status, reason string, output map[string]any) error {
			return auditcontracts.FinishEvent(ctx, event, status, reason, output)
		}
		if recovery, _ := d.recorder.(decisionRecoveryJournal); recovery != nil && !startFailed {
			if err := persist(func(writeCtx context.Context) error {
				return recovery.SaveDecisionRecovery(writeCtx, task, *decision)
			}); err != nil {
				return err
			}
		}
		var recordErr error
		if journal != nil {
			recordErr = persist(func(writeCtx context.Context) error {
				if err := journal.RecordDecisionRun(writeCtx, task.JobID, *decision, task.ClaimToken); err != nil {
					return err
				}
				return nil
			})
		} else {
			recordErr = d.recorder.Record(ctx, task.JobID, *decision, task.ClaimToken)
		}
		if recordErr != nil {
			_ = finishAudit(ctx, "failed", "decision_record_failed", nil)
			return errOrStartFailure(fmt.Errorf("intent: record decision: %w", recordErr))
		}
		return nil
	}
	if guard, ok := d.semantic.(semanticResultGuard); ok && cls.Available && cls.BackgroundEvidence != nil {
		reason, err := guard.WithSemanticResult(ctx, in, cls, commit)
		if err != nil {
			return decisionPersistenceError{cause: err}
		}
		if reason != "" {
			cls = domain.Unavailable(reason, cls.ExternalRequests, cls.UnknownRequests)
			cls.BackgroundFailure = reason
			hard = domain.EvaluateParticipationRules(in, cls, meta)
			*decision = composeParticipationDecision(in, cls, hard, latency)
			if err := commit(); err != nil {
				return err
			}
		}
	} else if err := commit(); err != nil {
		return err
	}
	auditDecision := map[string]any{
		"Decision":             string(decision.Decision),
		"ReasonCode":           decision.ReasonCode,
		"Provider":             runtime.Provider,
		"Model":                runtime.Model,
		"Scores":               decision.Scores,
		"Scene":                decision.SceneID,
		"HardRule":             decision.HardRule,
		"LatencyMS":            decision.LatencyMS,
		"RunID":                decision.RunID,
		"FlowVersion":          decision.FlowVersion,
		"Pictures":             pictures,
		"MediaEvidenceVersion": media.ModelMediaVersion,
		"IntentAsked":          asked,
	}
	if asked && cls.SemanticV3 != nil && cls.SemanticV3.SystemOneWire != nil {
		auditDecision["SystemOneWire"] = cls.SemanticV3.SystemOneWire
	}
	if image := cls.IntentImage; image != nil {
		auditDecision["IntentImage"] = map[string]any{"Status": image.Status, "Requests": image.Requests, "UnknownRequests": image.UnknownRequests, "Usage": image.Usage}
	}
	if evidence := cls.BackgroundEvidence; evidence != nil {
		count := len(evidence.Memories)
		if evidence.Participant != nil {
			count += len(evidence.Participant.Profile) + len(evidence.Participant.Core)
			if evidence.Participant.ImpressionVersion != "" {
				count++
			}
		}
		auditDecision["SemanticBackground"] = map[string]any{
			"Version": evidence.Version, "RoleLayers": evidence.RoleLayers, "RoleKnown": evidence.RoleHash != "",
			"MemoryCount": count, "MemoryOutcome": evidence.MemoryOutcome,
		}
	}
	if cls.BackgroundFailure != "" {
		auditDecision["SemanticBackgroundFailure"] = cls.BackgroundFailure
	}
	if startFailed {
		if finishAudit != nil {
			if err := finishAudit(ctx, "failed", auditcontracts.ModelMediaStartFailureCode, map[string]any{"decision": auditDecision}); err != nil {
				d.logger.Warn("record model audit start failure failed", "job_id", task.JobID)
			}
		}
		return auditcontracts.ErrModelMediaStart
	}
	if finishAudit != nil {
		output := map[string]any{"decision": auditDecision}
		if err := finishAudit(ctx, "succeeded", "", output); err != nil {
			return err
		}
	}
	return nil
}

func mentionProjection(m domain.Message) []obdomain.Segment {
	if m.MentionSegments != nil {
		return m.MentionSegments
	}
	if !slices.ContainsFunc(m.Segments, func(seg obdomain.Segment) bool { return seg.Type == obdomain.SegAt }) {
		return nil
	}
	var projection []obdomain.Segment
	remaining := m.Text
	for _, seg := range m.Segments {
		switch seg.Type {
		case obdomain.SegText:
			part := seg.Data["text"]
			after, ok := strings.CutPrefix(remaining, part)
			if !ok {
				if remaining != "" && strings.HasPrefix(part, remaining) {
					projection = append(projection, obdomain.Text(remaining))
				}
				return projection
			}
			remaining = after
			projection = append(projection, obdomain.Text(part))
		case obdomain.SegAt:
			projection = append(projection, obdomain.Segment{Type: obdomain.SegAt, Data: map[string]string{"qq": seg.Data["qq"]}})
		}
	}
	return projection
}

// snapshotRecent retains only the text and mention projection of authorized history.
// snapshotRecent 只保留获准历史的正文和提及投影。
func snapshotTask(in domain.Input) domain.Task {
	task := in.Task
	stripImagePayload := func(segments []obdomain.Segment) []obdomain.Segment {
		segments = slices.Clone(segments)
		for i := range segments {
			if segments[i].Type == obdomain.SegImage {
				segments[i].Data = nil
			}
		}
		return segments
	}
	task.Segments = stripImagePayload(task.Segments)
	task.Message.Segments = stripImagePayload(task.Message.Segments)
	return task
}

func snapshotRecent(in domain.Input) []domain.Message {
	recent := make([]domain.Message, 0, len(in.Recent))
	for _, m := range in.Recent {
		m.MentionSegments = mentionProjection(m)
		m.Segments = nil
		recent = append(recent, m)
	}
	return recent
}

// independentQuestion requires an independently answerable trigger even when classification saw nearby turns.
// independentQuestion 要求触发消息可独立作答，即使分类时曾看到相邻回合。
func independentQuestion(in domain.Input, cls domain.Classification) bool {
	p := cls.GroupParticipation
	return in.Task.Message.MessageID != 0 &&
		cls.Available && p != nil && p.Status == "complete" && p.Relation == domain.GroupRelationDirected &&
		p.MessageState == domain.MessageStateComplete && !p.CandidateBound &&
		!slices.Contains(p.InformationNeeds, "history") &&
		len(p.EvidenceMessageIDs) == 1 && p.EvidenceMessageIDs[0] == in.Task.Message.MessageID
}

func snapshotGroupParticipationEvidence(in domain.Input, cls domain.Classification) []domain.Message {
	if !in.Policy.StoreMessages || !in.Policy.AllowHistoryRead || cls.GroupParticipation == nil {
		return nil
	}
	known := map[int64]bool{in.Task.Message.MessageID: true}
	for _, message := range in.Recent {
		known[message.MessageID] = true
	}
	var evidence []domain.Message
	for _, message := range cls.GroupParticipationHistory {
		if message.MessageID != 0 && !known[message.MessageID] &&
			(in.Task.QuotesMessage(message.MessageID) || slices.Contains(cls.GroupParticipation.EvidenceMessageIDs, message.MessageID)) {
			known[message.MessageID] = true
			message.MentionSegments = mentionProjection(message)
			message.Segments = nil
			evidence = append(evidence, message)
		}
	}
	return evidence
}

func contextBranch(in domain.Input) string {
	if !in.Policy.AllowHistoryRead {
		return "history_denied"
	}
	if in.HistoryWindowSkipped {
		return "history_skipped"
	}
	return "authorized"
}

// markTranscribedSegments annotates voice segments as transcribed.
// markTranscribedSegments 把语音段标注为已转写。
func markTranscribedSegments(segments []obdomain.Segment) []obdomain.Segment {
	out := make([]obdomain.Segment, 0, len(segments))
	for _, segment := range segments {
		if segment.Type == obdomain.SegRecord {
			clone := segment
			if clone.Data == nil {
				clone.Data = map[string]string{}
			}
			clone.Data[media.TranscriptMarker] = "true"
			out = append(out, clone)
			continue
		}
		out = append(out, segment)
	}
	return out
}

// EvaluateSimulation runs the engine against a supplied input without recording
// or sending, shared by the simulate endpoint and replay evaluation.
// EvaluateSimulation 对给定输入运行引擎，不记录也不发送；供模拟接口与回放评估共用。
func (d *Decider) EvaluateSimulation(ctx context.Context, in domain.Input, full bool) (domain.FinalDecision, []domain.Step) {
	runtime := d.runtimeFor(ctx)
	in.GroupParticipation = in.Policy.ReplyMode == scopedomain.ModeIntentBased && (in.Task.Kind == "group" || in.Task.Kind == "private")
	meta := d.metadataSignals(ctx, in.Task, in)
	in.ClassificationSkip = domain.ParticipationTriggerReason(in, meta)
	if in.ClassificationSkip == "" {
		in.ClassificationSkip = d.classificationSkip(in, runtime, meta)
	}
	if !full && in.ClassificationSkip == "" {
		in.ClassificationSkip = "simulation_rules_only"
	}
	var cls domain.Classification
	var latency int64
	asked := in.ClassificationSkip == ""
	if asked {
		cls, latency = d.decideSemantic(ctx, in)
	} else {
		cls = LocalAddressClassification(in, meta)
		recordClassificationSkip(ctx, in.ClassificationSkip)
	}
	hard := domain.EvaluateParticipationRules(in, cls, meta)
	decision := composeParticipationDecision(in, cls, hard, latency)
	decision.FlowVersion = domain.FlowVersion
	return decision, dialogueSteps(in, cls, meta, hard, decision, asked)
}

// PrepareSimulation resolves a fresh policy for a simulated input.
// PrepareSimulation 为模拟输入解析新鲜策略。
func (d *Decider) PrepareSimulation(ctx context.Context, in domain.Input) (domain.Input, error) {
	policy, err := d.scopes.Resolve(ctx, in.Task.BotID, scopedomain.ScopeType(in.Task.Kind), in.Task.TargetID)
	if err != nil {
		return in, err
	}
	runtime := d.runtimeFor(ctx)
	in.Policy = policy
	in.Engine = runtime.Engine
	in.Now = time.Now()
	prepared, _, err := d.prepareDecisionInput(ctx, in, runtime)
	return prepared, err
}

func mergePrivateHistory(task domain.Task, history, extra []domain.Message) []domain.Message {
	seen := map[int64]bool{task.Message.MessageID: true}
	for _, m := range history {
		seen[m.MessageID] = true
	}
	history = slices.Clone(history)
	for _, m := range extra {
		if seen[m.MessageID] || m.MessageID == 0 || m.RowID <= 0 || m.RowID >= task.Message.RowID || m.CreatedAt.After(task.Message.CreatedAt) {
			continue
		}
		if m.SenderID != task.BotID && m.SenderID != task.Message.SenderID {
			continue
		}
		m.TopicBackground = true
		history = append(history, m)
		seen[m.MessageID] = true
	}
	slices.SortStableFunc(history, func(a, b domain.Message) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.RowID, b.RowID))
	})
	return history
}
