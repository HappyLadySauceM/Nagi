// Package application implements the scene-engine decision pipeline.
// intent/application 实现场景引擎决策流水线。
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

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	auditcontracts "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
	conversationdomain "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	"github.com/HappyLadySauceM/Nagi/internal/observability"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scopecontracts "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

// SemanticDecider answers the fixed scene-classification contract;
// implementations must be fail-closed on malformed or out-of-range responses.
// SemanticDecider 回答固定场景分类契约；实现必须对畸形或越界响应关闭式失败。
type SemanticDecider interface {
	Decide(ctx context.Context, in domain.Input) (domain.Classification, error)
}

// PromptProvider resolves the immutable prompt snapshot used by one semantic
// call. Implementations must fall back locally and never block on the remote.
// PromptProvider 解析一次语义调用使用的不可变 Prompt 快照。
// 实现必须在本地兜底，绝不等待远端。
type PromptProvider interface {
	Resolve(ctx context.Context, provider string) domain.Prompt
}

// HistoryReader supplies authorized recent messages for decision context.
// HistoryReader 提供用于决策上下文的已授权近期消息。
type HistoryReader interface {
	RecentIntentMessages(ctx context.Context, conversationID string, limit int) ([]domain.Message, error)
}

// FocusReader returns the confirmed outbound turn attributable to this sender and topic.
// FocusReader 返回可归属于当前发送者和话题的已确认出站轮次。
type FocusReader interface {
	ConfirmedFocus(context.Context, domain.Task) (*domain.FocusTurn, error)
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

// RequestCoordinator persists and coordinates wait requests.
// RequestCoordinator 持久化并协调等待请求。
type RequestCoordinator interface {
	OpenRequest(ctx context.Context, botID int64, kind string, scopeID int64, threadKey string, senderID int64) (domain.RequestRecord, bool, error)
	OriginRequest(ctx context.Context, jobID int64) (domain.RequestRecord, bool, error)
	LookupThreadKey(ctx context.Context, task domain.Task) (string, error)
	WaitMessages(ctx context.Context, request domain.RequestRecord, afterRow int64, asOf time.Time, limit int) ([]domain.Message, error)
	QuietObservation(ctx context.Context, request domain.RequestRecord, asOf time.Time) (domain.Classification, error)
	CreateRequest(ctx context.Context, record domain.RequestRecord, waitExpiresAt time.Time, claim ...string) (domain.RequestRecord, bool, error)
	MergeMessage(ctx context.Context, requestID string, messageID int64, waitExpiresAt time.Time) error
	RescheduleRequest(ctx context.Context, requestID string, reevaluations int, waitExpiresAt time.Time, cursor int64, reason domain.WaitReason) error
	CancelStaleForScope(ctx context.Context, botID int64, kind string, scopeID int64) (bool, error)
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

// waitResumeError allows the worker to resume a durable terminal wait plan after a failed commit.
// waitResumeError 允许工作器在提交失败后继续已持久化的等待终态计划。
type waitResumeError struct{ error }

func (waitResumeError) ResumeWaitDecision() bool { return true }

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
	SemanticV3         bool
	Enabled            bool
	AIEnabled          bool
	HistoryLimit       int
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

// Options configure the decider.
// Options 配置决策器。
type Options struct {
	Media       media.Transcriber
	Transcripts TranscriptRecorder
	Semantic    SemanticDecider
	Prompts     PromptProvider
	History     HistoryReader
	Focus       FocusReader
	Activity    ActivityReader // 可为 nil；nil 时退回历史推导 / may be nil; falls back to history
	Scopes      scopecontracts.Authorizer
	Recorder    DecisionRecorder
	Executor    ReplyExecutor // 可为 nil / may be nil
	// Requests is optional; without it WAIT decisions degrade to silence.
	// Requests 可选；缺失时 WAIT 决策退化为沉默。
	Requests RequestCoordinator
	// Silences is optional; without it personal silence is never active.
	// Silences 可选；缺失时个人静默永不生效。
	Silences     SilenceStore
	Engine       domain.EngineConfig
	HistoryLimit int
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

// Decider orchestrates preprocessing, classification, mandatory rules, scoring,
// scheduling and reply dispatch.
// Decider 编排预处理、场景分类、强制规则、评分、调度与回复分发。
type Decider struct {
	media         media.Transcriber
	transcripts   TranscriptRecorder
	scopes        scopecontracts.Authorizer
	history       HistoryReader
	focus         FocusReader
	activity      ActivityReader
	semantic      SemanticDecider
	prompts       PromptProvider
	recorder      DecisionRecorder
	executor      ReplyExecutor
	requests      RequestCoordinator
	silences      SilenceStore
	engine        domain.EngineConfig
	historyLimit  int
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
		prompts: opts.Prompts, history: opts.History, focus: opts.Focus, activity: opts.Activity,
		executor: opts.Executor, requests: opts.Requests, silences: opts.Silences,
		engine: opts.Engine, historyLimit: opts.HistoryLimit,
		provider: opts.Provider, model: opts.Model, botName: opts.BotName,
		callName: opts.CallName, botNickname: opts.BotNickname, groupNickname: opts.GroupNickname, dynamic: opts.Dynamic,
	}, nil
}

func tracer() trace.Tracer {
	return otel.GetTracerProvider().Tracer("github.com/HappyLadySauceM/Nagi/internal/intent")
}

// RuntimeConfig view resolution.
// RuntimeConfig 视图解析。
type engineKey struct{}

func (d *Decider) runtimeFor(ctx context.Context) RuntimeConfig {
	if cfg, ok := ctx.Value(runtimeConfigKey{}).(RuntimeConfig); ok {
		return cfg
	}
	if d.dynamic != nil {
		cfg := d.dynamic()
		if cfg.HistoryLimit <= 0 {
			cfg.HistoryLimit = d.historyLimit
		}
		return cfg
	}
	return RuntimeConfig{
		Enabled:      true,
		AIEnabled:    true,
		HistoryLimit: d.historyLimit,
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
	meta := domain.MetadataSignals{Explicit: in.MentionsBot() || in.RepliesToBot()}
	if task.Message.IsSelf(task.BotID) {
		meta.SelfMessage = true
	}
	if d.silences != nil && task.Message.SenderID > 0 {
		silenced, err := d.silences.Silenced(ctx, task.BotID, task.Kind, task.TargetID, task.Message.SenderID)
		if err != nil {
			d.logger.Warn("load personal silence failed", "error", err, "job_id", task.JobID)
		}
		meta.Silenced = silenced
		meta.SilenceUnknown = err != nil
	}
	meta.NameCalled, meta.NameReferenceOnly = nameCalled(in)
	meta.PrivateQuestion = task.Kind == "private" && questionEvidence(task.Message.Text)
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
// evidence: a question mark anywhere or a 吗/么 suffix.
// questionEvidence 报告私聊消息文本是否带疑问证据：任意问号或吗/么后缀。
func questionEvidence(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	if strings.ContainsAny(text, "？?") {
		return true
	}
	return strings.HasSuffix(text, "吗") || strings.HasSuffix(text, "么")
}

// ProcessTask resolves the policy fresh, classifies the scene, applies
// mandatory rules and scoring, records the decision and dispatches replies or
// bounded waits.
// ProcessTask 即时解析策略，执行场景分类、强制规则与评分，记录最终决策，
// 并分发回复或有界等待。
func (d *Decider) ProcessTask(ctx context.Context, task domain.Task) (runErr error) {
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
			if found && decision.WaitFinish != nil {
				return waitResumeError{err}
			}
			return decisionPersistenceError{cause: err}
		}
		if found {
			if err := d.applyCommittedReplyInput(ctx, task, decision); err != nil {
				return err
			}
			if decision.Snapshot == nil || !decision.Snapshot.Input.GenerationEligible || !policy.Enabled || !policy.StoreMessages ||
				policy.ReplyMode == scopedomain.ModeObserveOnly || decision.ReasonCode == auditcontracts.ModelMediaStartFailureCode {
				return nil
			}
			snapshot := decision.Snapshot.Input
			if decision.ReasonCode == domain.ReasonWaitUnanswered && (!runtime.Enabled || !runtime.Engine.AllowProactive ||
				snapshot.GroupParticipation && !runtime.GroupParticipation || !snapshot.GroupParticipation && !runtime.SemanticV3 ||
				!policy.AllowHistoryRead || !policy.PermissionGranted("qq.reply.current") || policy.ReplyMode != scopedomain.ModeIntentBased) {
				return nil
			}
			if snapshot.GroupParticipation && (time.Since(task.Message.CreatedAt) >= domain.GroupParticipationFreshness ||
				snapshot.Policy.AllowHistoryRead && (!policy.AllowHistoryRead || policy.Version != snapshot.Policy.Version ||
					policy.TemplateVersion != snapshot.Policy.TemplateVersion)) {
				return nil
			}
			history := replyHistory(domain.Input{Recent: snapshot.Recent, Request: snapshot.Request, Focus: snapshot.Focus, CallIdentity: snapshot.CallIdentity, SemanticV3: snapshot.SemanticV3, Now: snapshot.Now, Policy: policy, Task: task}, decision)
			return d.executeDecidedReply(ctx, task, decision, runtime, recovery, history)
		}
	}
	if d.media != nil && policy.PermissionGranted("media.voice.transcribe") && policy.Enabled && policy.StoreMessages && policy.ReplyMode != scopedomain.ModeObserveOnly {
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
		if !runtime.SemanticV3 || task.Kind != "group" || journal == nil || auditcontracts.RunID(ctx) == "" {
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
			var resume waitResumeError
			if runErr == nil || errors.As(runErr, &resume) || errors.Is(runErr, contracts.ErrReplyInputDeferred) {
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
		in := domain.Input{SemanticV3: true, Provider: runtime.Provider, Model: runtime.Model}
		return d.finishSimple(ctx, task, in, runID, "pipeline_disabled", "pipeline_disabled", journal, nil)
	}

	in, historyDegraded, err := d.prepareDecisionInput(ctx, domain.Input{
		Task: task, Policy: policy, Now: time.Now(), Engine: runtime.Engine, UseParticipantContext: task.JobID > 0 && task.ClaimToken != "",
	}, runtime)
	if err != nil {
		return err
	}
	meta := d.metadataSignals(ctx, task, in)
	preReason := ""
	if !in.Policy.Enabled {
		preReason = domain.ReasonPolicyDisabled
	} else if in.Policy.ReplyMode == scopedomain.ModeObserveOnly {
		preReason = domain.ReasonObserveOnly
	} else if meta.Duplicate {
		preReason = domain.ReasonInvalidEvent
	} else if meta.SelfMessage {
		preReason = domain.ReasonBotSender
	}
	if err := step(2, domain.StepPreprocess, contracts.LiveDecisionFacts{ReasonCode: preReason}); err != nil {
		return err
	}
	// Mandatory gates that need no classification end the pass early.
	// 无需分类的强制闸门直接结束本次处理。
	if preReason != "" {
		recordClassificationSkip(ctx, preReason)
		var finish *domain.WaitFinish
		if d.requests != nil && task.Kind == "group" {
			open, found, err := d.requests.OriginRequest(ctx, task.JobID)
			if err != nil {
				return err
			}
			if found && open.Open() && open.ReasonCode == string(domain.WaitObserveHumanAnswer) {
				finish = open.Finish(domain.RequestStateCancelled, preReason)
			}
		}
		return d.finishSimple(ctx, task, in, runID, preReason, preReason, journal, finish)
	}

	if !in.GroupParticipation && d.focus != nil && task.Kind == "group" && policy.StoreMessages && policy.AllowHistoryRead && policy.ReplyMode != scopedomain.ModeMentionOnly {
		var focus *domain.FocusTurn
		if reader, ok := d.focus.(interface {
			ConfirmedFocusCandidates(context.Context, domain.Task) ([]domain.FocusTurn, error)
		}); in.SemanticV3 && ok {
			var candidates []domain.FocusTurn
			candidates, err = reader.ConfirmedFocusCandidates(ctx, task)
			if err == nil && len(candidates) <= 3 {
				in.FocusCandidates = candidates
			}
		} else {
			focus, err = d.focus.ConfirmedFocus(ctx, task)
			if in.SemanticV3 && err == nil && focus != nil {
				in.FocusCandidates = []domain.FocusTurn{*focus}
				focus = nil
			}
		}
		if err != nil {
			d.logger.Warn("load confirmed conversation focus failed", "error", err, "job_id", task.JobID)
			historyDegraded = true
		} else {
			in.Focus = focus
		}
	}

	// Wait-request coordination: merge, supersede or re-evaluate.
	// 等待请求协调：合并、取代或重评估。
	open, found, err := d.openRequest(ctx, task)
	if err != nil {
		return err
	}
	if found && ((!open.Open() && open.OriginJobID != task.JobID) || open.ID == "" || open.BotID != task.BotID || open.Kind != task.Kind || open.ScopeID != task.TargetID || open.ConversationID != task.ConversationID) {
		return fmt.Errorf("intent: wait request scope mismatch")
	}
	if task.Kind == "group" && in.GroupParticipation && !task.Message.CreatedAt.IsZero() && in.Now.Sub(task.Message.CreatedAt) >= domain.GroupParticipationFreshness {
		var finish *domain.WaitFinish
		if found && open.Open() && open.OriginJobID == task.JobID {
			finish = open.Finish(domain.RequestStateCancelled, domain.RequestReasonTimeout)
		}
		recordClassificationSkip(ctx, domain.ReasonParticipationTriggerStale)
		return d.finishSimple(ctx, task, in, runID, domain.ReasonNoResponseNeeded, domain.ReasonParticipationTriggerStale, journal, finish)
	}
	var quietAnswer domain.Classification
	var participationObservation bool
	if found {
		in.Request = &domain.RequestContext{WaitReason: domain.WaitReason(open.ReasonCode), ID: open.ID, OriginJobID: open.OriginJobID, OriginSenderID: open.OriginSenderID, Reevaluations: open.Reevaluations,
			WaitStartedAt: open.WaitStartedAt, MergedMessageIDs: open.MergedMessageIDs}
		if in.GroupParticipation && open.OriginJobID == task.JobID && open.OriginSenderID == task.Message.SenderID && in.Request.WaitReason == domain.WaitCollectFragments {
			switch open.Scores["participation_wait_recipient"] {
			case 1:
				in.Request.ParticipationRelation = domain.GroupRelationDirected
			case 2:
				in.Request.ParticipationRelation = domain.GroupRelationOpen
			}
			in.Request.ParticipationReplyID = int64(open.Scores["participation_wait_reply_id"])
			in.Request.ParticipationNewRequest = open.Scores["participation_wait_new_request"] == 1
			in.Request.ParticipationForeignMentionsAreReferents = open.Scores["participation_wait_foreign_mentions_are_referents"] == 1
		}
		meta.Reevaluation = open.OriginJobID == task.JobID
		meta.MergeCandidate = !meta.Reevaluation && open.OriginSenderID == task.Message.SenderID
		if meta.Reevaluation {
			if !open.Open() {
				recordClassificationSkip(ctx, "wait_request_closed")
				return d.finishSimple(ctx, task, in, runID, open.ReasonCode, "wait_request_closed", journal, nil)
			}
			if (runtime.GroupParticipation || open.Scores["participation_wait_observe"] == 1) && task.Kind == "group" && in.Request.WaitReason == domain.WaitObserveHumanAnswer {
				if !in.GroupParticipation || !in.Policy.StoreMessages || !in.Policy.AllowHistoryRead ||
					!in.Policy.PermissionGranted("qq.reply.current") || !in.Engine.AllowProactive || !runtime.Enabled ||
					meta.Silenced || meta.SilenceUnknown || !in.Activity.Known || historyDegraded {
					const reason = "wait_reply_not_granted"
					recordClassificationSkip(ctx, reason)
					return d.finishSimple(ctx, task, in, runID, reason, reason, journal, open.Finish(domain.RequestStateCancelled, reason))
				}
				if in.Now.Before(open.WaitExpiresAt) {
					return &conversationdomain.WaitRescheduleError{Until: open.WaitExpiresAt}
				}
				if open.Scores["participation_wait_observe"] != 1 {
					const reason = "wait_policy_changed"
					recordClassificationSkip(ctx, reason)
					return d.finishSimple(ctx, task, in, runID, reason, reason, journal, open.Finish(domain.RequestStateCancelled, reason))
				}
				participationObservation = true
				if in.Now.Sub(open.WaitStartedAt) > time.Duration(min(in.Engine.Wait.MaxWaitMS, domain.ParticipationObservationMaxMS))*time.Millisecond {
					reason := domain.RequestReasonTimeout
					recordClassificationSkip(ctx, reason)
					return d.finishSimple(ctx, task, in, runID, reason, reason, journal, open.Finish(domain.RequestStateCancelled, reason))
				}
			}
			if in.SemanticV3 && in.Request.WaitReason == domain.WaitObserveHumanAnswer {
				if !in.Policy.PermissionGranted("qq.reply.current") {
					const reason = "wait_reply_not_granted"
					recordClassificationSkip(ctx, reason)
					return d.finishSimple(ctx, task, in, runID, reason, reason, journal, open.Finish(domain.RequestStateCancelled, reason))
				}
				if in.Now.Before(open.WaitExpiresAt) {
					return &conversationdomain.WaitRescheduleError{Until: open.WaitExpiresAt}
				}
			}
			if in.Policy.AllowHistoryRead && in.Policy.StoreMessages {
				window, err := d.requests.WaitMessages(ctx, open, task.Message.RowID, in.Now, domain.GroupRecentLimit+1)
				if err != nil {
					return fmt.Errorf("intent: load wait evidence: %w", err)
				}
				if len(window) > domain.GroupRecentLimit {
					in.Request.EvidenceTruncated = true
					if !in.GroupParticipation || in.Request.WaitReason != domain.WaitCollectFragments {
						window = window[len(window)-domain.GroupRecentLimit:]
					}
				}
				for _, m := range window {
					text := []rune(groupEvidence(m, in.Now, "wait_delta").Text)
					m.Text = string(text[:min(len(text), 192)])
					m.MentionSegments = mentionProjection(m)
					if in.GroupParticipation {
						m.Segments = slices.DeleteFunc(m.Segments, func(s obdomain.Segment) bool {
							return s.Type != obdomain.SegAt && s.Type != obdomain.SegReply
						})
					} else {
						m.Segments = nil
					}
					if m.RowID <= open.EvidenceCursor {
						in.Request.Accumulated = append(in.Request.Accumulated, m)
					} else {
						in.Request.Delta = append(in.Request.Delta, m)
					}
				}
			}
			if len(in.Request.Delta) == 0 && open.ReasonCode == string(domain.WaitObserveHumanAnswer) && (open.Reevaluations == 0 || participationObservation) &&
				(in.SemanticV3 || participationObservation) && in.Engine.AllowProactive && runtime.Enabled && d.classificationSkip(in, runtime) == "" && !historyDegraded &&
				d.silences != nil && !meta.Silenced && !meta.SilenceUnknown && in.Policy.AllowHistoryRead && in.Policy.StoreMessages &&
				in.Policy.ReplyMode == scopedomain.ModeIntentBased && in.Policy.PermissionGranted("qq.reply.current") &&
				(participationObservation || !slices.ContainsFunc(task.Segments, func(s obdomain.Segment) bool { return s.Type != obdomain.SegText })) {
				if in.Now.Sub(open.WaitStartedAt) <= time.Duration(in.Engine.Wait.MaxWaitMS)*time.Millisecond {
					quietAnswer, err = d.requests.QuietObservation(ctx, open, in.Now)
					if err != nil {
						return fmt.Errorf("intent: load quiet observation: %w", err)
					}
				}
			}
			if len(in.Request.Delta) == 0 && !(participationObservation && quietAnswer.Available) && !domain.MayIntervene(in, quietAnswer) {
				reason := domain.RequestReasonNoNewEvidence
				recordClassificationSkip(ctx, domain.RequestReasonNoNewEvidence)
				return d.finishSimple(ctx, task, in, runID, reason, reason, journal, open.Finish(domain.RequestStateCancelled, reason))
			}
		}
	}
	if err := step(3, domain.StepContext, contracts.LiveDecisionFacts{HistorySkipped: in.HistoryWindowSkipped, HistoryDegraded: historyDegraded}); err != nil {
		return err
	}

	// Scene classification: one structured semantic call unless the scope runs
	// rules-only.
	// 场景分类：除非作用域只运行规则，否则执行一次结构化语义调用。
	in.ClassificationSkip = d.classificationSkip(in, runtime)
	if quietAnswer.Available {
		in.ClassificationSkip = "wait_observation_elapsed"
	}
	asked := in.ClassificationSkip == ""
	cls := quietAnswer
	if quietAnswer.Available {
		cls.ExternalRequests, cls.UnknownRequests, cls.Usage, cls.Attempts = 0, 0, domain.SemanticUsage{}, nil
		cls.SemanticV3Window = nil
	}
	var latency int64
	pictures := d.pictures(ctx, task)
	in.Prompt = d.classificationPrompt(ctx, in, runtime)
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
		if quietAnswer.Available {
			if err := step(4, domain.StepClassify, contracts.LiveDecisionFacts{Branch: "skipped", ReasonCode: in.ClassificationSkip}); err != nil {
				return err
			}
		}
		recordClassificationSkip(ctx, in.ClassificationSkip)
	}
	in.BindV3Focus(cls)
	hard := domain.EvaluateHardRules(in, cls, meta)
	if err := step(5, domain.StepRules, contracts.LiveDecisionFacts{RuleID: hard.RuleID, Branch: string(hard.Action), ReasonCode: hard.ReasonCode}); err != nil {
		return err
	}
	// Control side effects run regardless of the speech outcome.
	// 控制副作用与发言结论无关地执行。
	if err := d.applyControl(ctx, task, hard); err != nil {
		return err
	}

	decision := composeDecision(in, cls, meta, hard, latency)
	if participationObservation {
		decision.RequestID = open.ID
		if in.Request.EvidenceTruncated || decision.Decision != domain.DecisionSilent && decision.ReasonCode != domain.ReasonWaitUnanswered {
			decision.Decision, decision.ReasonCode = domain.DecisionSilent, domain.ReasonNoResponseNeeded
		}
	}
	observing := !participationObservation && in.SemanticV3 && meta.Reevaluation && in.Request.WaitReason == domain.WaitObserveHumanAnswer
	if observing && hard.ReasonCode == "" && (decision.ReasonCode == domain.ReasonWaitScore || decision.ReasonCode == domain.ReasonScoreReply) {
		eligible := quietAnswer.Available || len(in.Request.Delta) > 0 && !in.Request.EvidenceTruncated && !historyDegraded &&
			in.Policy.ReplyMode == scopedomain.ModeIntentBased && !in.Now.Before(open.WaitExpiresAt) &&
			in.Now.Sub(open.WaitStartedAt) <= time.Duration(in.Engine.Wait.MaxWaitMS)*time.Millisecond &&
			domain.MayIntervene(in, cls) && cls.SemanticV3.WaitEvidenceBound
		if eligible {
			decision.Decision, decision.ReasonCode, decision.RequestID = domain.DecisionReply, "wait_unanswered", open.ID
		} else {
			decision.Decision, decision.ReasonCode = domain.DecisionSilent, domain.ReasonNoResponseNeeded
		}
	} else if quietAnswer.Available && decision.Decision == domain.DecisionDefer {
		decision.Decision, decision.ReasonCode = domain.DecisionSilent, domain.RequestReasonNoNewEvidence
	}
	if hard.TaskAction != "" {
		decision.ControlTask = hard.TaskAction
		if hard.TaskAction == domain.TaskActionCancelRequest && found {
			decision.WaitFinish = open.Finish(domain.RequestStateCancelled, domain.RequestReasonStopped)
		}
	}

	decision.Decision = finalizeDecision(in, decision, meta)
	// A same-sender message during an open wait: control intents ran already.
	// Replies supersede the wait; incomplete fragments and context chatter
	// fold into the request without parking a second job.
	// 未决等待期间的同发送者消息：控制意图已处理。回复取代等待；
	// 未完整片段与上下文闲聊并入请求，不停第二个任务。
	if found && d.requests != nil && canMergeWaitCandidate(in, cls, meta, hard, decision) {
		switch {
		case decision.Decision == domain.DecisionReply:
			decision.WaitFinish = open.Finish(domain.RequestStateCancelled, domain.RequestReasonSupersede)
		default:
			deadline := open.WaitStartedAt.Add(time.Duration(runtime.Engine.Wait.MaxWaitMS) * time.Millisecond)
			if domain.WaitReason(open.ReasonCode) == domain.WaitCollectFragments && runtime.Engine.Wait.MergeMaxMS > 0 {
				mergeEnd := open.WaitStartedAt.Add(time.Duration(runtime.Engine.Wait.MergeMaxMS) * time.Millisecond)
				if mergeEnd.Before(deadline) {
					deadline = mergeEnd
				}
			}
			waitUntil := in.Now.Add(time.Duration(runtime.Engine.Wait.MergeIdleMS) * time.Millisecond)
			if waitUntil.After(deadline) {
				waitUntil = deadline
			}
			if err := d.requests.MergeMessage(ctx, open.ID, task.Message.RowID, waitUntil); err != nil {
				return fmt.Errorf("intent: merge message: %w", err)
			}
			decision.Decision = domain.DecisionSilent
			decision.ReasonCode = domain.RequestReasonMerged
			decision.RequestID = open.ID
		}
	}

	// WAIT decisions hand the job back to the queue for a bounded re-evaluation.
	// WAIT 决策把任务交还队列做有界重评估。
	record := func(final *domain.FinalDecision) error {
		return d.commitDecision(ctx, task, in, runtime, final, cls, meta, hard, asked, pictures, latency, runID, journal, persist, step)
	}
	if decision.Decision == domain.DecisionDefer {
		return d.handOffToWait(ctx, task, in, cls, decision, open, found, record)
	}

	// Close the wait request on any terminal outcome of its origin job.
	// 来源任务的任何终态都关闭等待请求。
	if decision.WaitFinish == nil && found && open.OriginJobID == task.JobID && d.requests != nil && decision.ReasonCode != domain.RequestReasonMerged {
		state, reason := domain.RequestStateCancelled, domain.RequestReasonObserved
		if decision.ReasonCode == domain.RequestReasonResolved {
			reason = domain.RequestReasonResolved
		} else if decision.Decision == domain.DecisionReply {
			state, reason = domain.RequestStateDone, domain.RequestReasonReply
		}
		decision.WaitFinish = open.Finish(state, reason)
	}

	if err := record(&decision); err != nil {
		return err
	}
	if err := d.applyCommittedReplyInput(ctx, task, decision); err != nil {
		return err
	}
	d.logger.Info("intent decided",
		"job_id", task.JobID, "decision", string(decision.Decision),
		"reason", decision.ReasonCode, "latency_ms", latency)
	return d.executeDecidedReply(ctx, task, decision, runtime, recovery, replyHistory(in, decision))
}

// finishSimple records a decision that ended before classification.
// finishSimple 记录在分类前结束的决策。
func (d *Decider) finishSimple(ctx context.Context, task domain.Task, in domain.Input,
	runID, reason, skipReason string, journal decisionRunJournal, finish *domain.WaitFinish,
) error {
	decision := domain.FinalDecision{WaitFinish: finish, Decision: domain.DecisionSilent, ReasonCode: reason, RunID: runID, FlowVersion: domain.FlowVersion}
	if in.Request != nil {
		decision.RequestID = in.Request.ID
	} else if finish != nil {
		decision.RequestID = finish.RequestID
	}
	decision.Steps = []domain.Step{{
		Index: 0, Phase: domain.StepPreprocess, NodeID: domain.NodePreprocess, NodeVersion: 1,
		Status: domain.NodeStatusExecuted, Branch: "blocked", ReasonCode: reason,
		Summary: domain.ReasonText(reason),
	}}
	var finishAudit func(string, string, any) error
	if worker := auditcontracts.RunID(ctx); worker != "" && in.SemanticV3 && journal != nil {
		event, err := auditcontracts.StartEvent(ctx, "intent.decision", map[string]any{"schema_version": domain.SemanticV3Schema, "skip_reason": skipReason})
		if err != nil {
			return err
		}
		if event != nil {
			finishAudit = func(status, code string, output any) error {
				return auditcontracts.FinishEvent(ctx, event, status, code, output)
			}
			decision.Provider, decision.Model = in.Provider, in.Model
			decision.Snapshot = &domain.DecisionSnapshot{RunID: runID, Version: domain.SnapshotVersion, FlowVersion: domain.FlowVersion,
				Input:          domain.SnapshotInput{WorkerAuditRunID: worker, SemanticV3: true},
				Classification: domain.Classification{SemanticV3: &domain.SemanticV3Result{Status: "skipped", Issues: []string{skipReason}}},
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

// openRequest loads the scope's open wait request when the coordinator exists.
// openRequest 在协调器存在时读取作用域的未决等待请求。
func (d *Decider) openRequest(ctx context.Context, task domain.Task) (domain.RequestRecord, bool, error) {
	if d.requests == nil {
		return domain.RequestRecord{}, false, nil
	}
	record, found, err := d.requests.OriginRequest(ctx, task.JobID)
	if err != nil || found {
		return record, found, err
	}
	thread, err := d.requests.LookupThreadKey(ctx, task)
	if err != nil {
		return record, false, err
	}
	record, found, err = d.requests.OpenRequest(ctx, task.BotID, task.Kind, task.TargetID, thread, task.Message.SenderID)
	if err != nil {
		return domain.RequestRecord{}, false, fmt.Errorf("intent: open wait request: %w", err)
	}
	if !found {
		record.ThreadKey = thread
		if _, err := d.requests.CancelStaleForScope(ctx, task.BotID, task.Kind, task.TargetID); err != nil {
			return record, false, err
		}
	}
	return record, found, nil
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

// composeDecision runs mandatory rules and scoring into the final decision.
// composeDecision 把强制规则与评分合成为最终决策。
func composeDecision(in domain.Input, cls domain.Classification, meta domain.MetadataSignals,
	hard domain.HardRule, latency int64,
) domain.FinalDecision {
	decision := domain.FinalDecision{
		Decision: hard.Action, ReasonCode: hard.ReasonCode, HardRule: hard.RuleID,
		SceneID: cls.PrimaryScene, ControlIntent: string(cls.Control), LatencyMS: latency,
		Provider: in.Provider, Model: in.Model,
	}
	if in.Task.Kind == "group" && in.GroupParticipation {
		decision.ScoreBreakdown.PolicyVersion = domain.GroupParticipationVersion
	}
	if scene, ok := domain.SceneByID(cls.PrimaryScene); ok {
		decision.SceneClass = string(scene.Class)
	}
	decision.Target = string(cls.Target)
	switch hard.Action {
	case domain.DecisionReply, domain.DecisionDefer:
		return decision
	case domain.DecisionSilent:
		if hard.ReasonCode != "" {
			return decision
		}
	}
	// Scoring needs a classification; degrade deterministically instead of
	// scoring an unknown scene.
	// 评分需要分类结果；在未知场景上评分之前先确定性降级。
	if !cls.Available {
		switch {
		case in.Task.Kind == "private":
			decision.Decision = domain.DecisionReply
			decision.ReasonCode = domain.ReasonPrivateNoAnswer
		case meta.NameCalled:
			decision.Decision = domain.DecisionReply
			decision.ReasonCode = domain.ReasonDirectNameCall
		case meta.Explicit:
			decision.Decision = domain.DecisionReply
			decision.ReasonCode = domain.ReasonExplicitMention
		default:
			decision.Decision = domain.DecisionSilent
			decision.ReasonCode = domain.ReasonClassifierDown
		}
		return decision
	}
	breakdown, mapped, reason := domain.ScoreDecision(in, cls, meta)
	decision.Decision = mapped
	decision.ReasonCode = reason
	decision.ScoreBreakdown = breakdown
	decision.Scores = scoreMap(breakdown)
	return decision
}

// scoreMap flattens the breakdown for the decision record's score column.
// scoreMap 把评分细目扁平化，写入决策记录的分数列。
func scoreMap(b domain.ScoreBreakdown) map[string]float64 {
	return map[string]float64{
		"addressing": float64(b.Addressing), "intent": float64(b.Intent),
		"context": float64(b.Context), "value": float64(b.Value),
		"penalty": float64(b.Penalty), "total": float64(b.Total),
	}
}

func canMergeWaitCandidate(in domain.Input, cls domain.Classification, meta domain.MetadataSignals, hard domain.HardRule, decision domain.FinalDecision) bool {
	return meta.MergeCandidate && in.Request != nil && decision.ReasonCode != domain.ReasonTurnClosed &&
		!(in.GroupParticipation && in.Request.WaitReason == domain.WaitObserveHumanAnswer) &&
		cls.FailureCode != domain.ReasonParticipationTriggerStale && hard.TaskAction == "" &&
		hard.RuleID != "R03" && hard.RuleID != "R04" && hard.ReasonCode != domain.ReasonFocusOther && hard.ReasonCode != domain.ReasonTargetOther
}

// finalizeDecision gives silent fall-throughs without a reason an ignore code.
// finalizeDecision 给无原因的沉默兜底一个忽略码。
func finalizeDecision(in domain.Input, decision domain.FinalDecision, meta domain.MetadataSignals) domain.Decision {
	if decision.Decision == domain.DecisionSilent && decision.ReasonCode == "" {
		decision.ReasonCode = domain.ReasonNoResponseNeeded
	}
	return decision.Decision
}

// replyHistory returns the authorized history handed to the reply executor.
// replyHistory 返回交给回复执行器的授权历史。
func replyHistory(in domain.Input, decision domain.FinalDecision) []domain.Message {
	history := replyEvidence(in, decision)
	if in.Task.Kind != "group" || !in.Policy.AllowHistoryRead {
		return history
	}
	var participation *domain.GroupParticipationResult
	scopedGroup := false
	if decision.Snapshot != nil {
		snapshot := decision.Snapshot
		participation = snapshot.Classification.GroupParticipation
		scopedGroup = snapshot.Input.GroupParticipation || participation != nil
		history = slices.Clone(history)
		for _, evidence := range snapshot.Input.GroupParticipationEvidence {
			if !slices.ContainsFunc(history, func(message domain.Message) bool { return message.MessageID == evidence.MessageID }) {
				history = append(history, evidence)
			}
		}
	}
	refs := make(map[int64]bool)

	if participation != nil && participation.Status == "complete" {
		switch participation.Relation {
		case domain.GroupRelationContinuation:
			if participation.CandidateBound {
				refs[participation.BoundReplyMessageID] = true
				if participation.BoundSourceMessageID != 0 {
					refs[participation.BoundSourceMessageID] = true
				}
			}
		case domain.GroupRelationDirected:
			if participation.HistoricalReplyID != 0 && (participation.TaskScope != "new_request" || participation.ReplyPath == domain.ReplyPathHistory) {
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
	waitMaterial := make(map[int64]bool)
	if req := in.Request; req != nil && req.OriginJobID == in.Task.JobID {
		material := slices.Concat(req.Accumulated, req.Delta)
		if scopedGroup {
			material, _ = participationWaitEvidence(in)
		}
		for _, m := range material {
			if m.RowID > 0 && m.SenderID == in.Task.Message.SenderID &&
				(!scopedGroup || req.WaitReason != domain.WaitObserveHumanAnswer || slices.Contains(req.MergedMessageIDs, m.RowID)) {
				waitMaterial[m.RowID] = true
			}
		}
	}
	selectedTurn := scopedGroup && participation != nil && participation.Relation == domain.GroupRelationContinuation && participation.CandidateBound
	if !scopedGroup {
		if called, _ := nameCalled(in); !called && !in.MentionsBot() && !slices.ContainsFunc(in.Task.Segments, func(s obdomain.Segment) bool { return s.Type == obdomain.SegReply }) {
			return history
		}
	}
	history = slices.DeleteFunc(slices.Clone(history), func(m domain.Message) bool {
		return (m.MessageID == 0 || (!refs[m.MessageID] && (selectedTurn || !in.Task.QuotesMessage(m.MessageID))) || m.MessageID == in.Task.Message.MessageID) && !waitMaterial[m.RowID]
	})
	slices.SortStableFunc(history, func(a, b domain.Message) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.RowID, b.RowID))
	})
	return history
}

func replyEvidence(in domain.Input, decision domain.FinalDecision) []domain.Message {
	if !in.Policy.AllowHistoryRead {
		return nil
	}
	if req := in.Request; req != nil && len(req.Accumulated)+len(req.Delta) > 0 {
		// A private history window can already contain wait evidence. Keep its position and use the bounded evidence text.
		// 私聊历史窗口可能已包含等待证据，保留其位置并使用限长后的证据正文。
		positions := make(map[int64]int, len(in.Recent))
		history := slices.Clone(in.Recent)
		for i, m := range history {
			if m.RowID > 0 {
				positions[m.RowID] = i
			}
		}
		for _, batch := range [][]domain.Message{req.Accumulated, req.Delta} {
			for _, m := range batch {
				if m.RowID > 0 {
					if i, seen := positions[m.RowID]; seen {
						history[i] = m
						continue
					}
					positions[m.RowID] = len(history)
				}
				history = append(history, m)
			}
		}
		in.Recent = history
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

// handOffToWait creates or advances the wait request and parks the job.
// handOffToWait 创建或推进等待请求并把任务停回队列。
func (d *Decider) handOffToWait(ctx context.Context, task domain.Task, in domain.Input, cls domain.Classification,
	decision domain.FinalDecision, open domain.RequestRecord, found bool, record func(*domain.FinalDecision) error,
) error {
	if d.requests == nil {
		// Without coordination a WAIT is a terminal silence: nothing would
		// ever re-evaluate it.
		// 没有协调机制时 WAIT 就是终态沉默：没有任何机制会重评估它。
		decision.Decision = domain.DecisionSilent
		decision.ReasonCode = domain.ReasonNoResponseNeeded
		if err := record(&decision); err != nil {
			return err
		}
		return nil
	}
	reevaluations := 0
	var startedAt time.Time
	if found && open.OriginJobID == task.JobID {
		reevaluations = open.Reevaluations
		startedAt = open.WaitStartedAt
	} else {
		startedAt = in.Now
	}
	delay, outcome := domain.WaitDelayFor(in, cls, domain.WaitState{StartedAt: startedAt, Reevaluations: reevaluations}, in.Now)
	if outcome == domain.WaitExhausted {
		if found && open.OriginJobID == task.JobID {
			decision.WaitFinish = open.Finish(domain.RequestStateCancelled, domain.RequestReasonTimeout)
		}
		decision.Decision = domain.DecisionSilent
		decision.ReasonCode = domain.RequestReasonTimeout
		if err := record(&decision); err != nil {
			return err
		}
		d.logger.Info("intent decided", "job_id", task.JobID, "decision", "silent", "reason", decision.ReasonCode)
		return nil
	}
	waitUntil := in.Now.Add(delay)
	if found && open.OriginJobID == task.JobID {
		cursor := in.Request.Delta[len(in.Request.Delta)-1].RowID
		if err := d.requests.RescheduleRequest(ctx, open.ID, reevaluations+1, waitUntil, cursor, domain.WaitReasonFor(cls)); err != nil {
			return fmt.Errorf("intent: reschedule wait request: %w", err)
		}
	} else {
		scores := flatInt(decision.Scores)
		if in.GroupParticipation && cls.GroupParticipation != nil && decision.ReasonCode == domain.ReasonWaitMerge {
			switch cls.GroupParticipation.Relation {
			case domain.GroupRelationDirected, domain.GroupRelationContinuation:
				scores["participation_wait_recipient"] = 1
				scores["participation_wait_reply_id"] = int(cls.GroupParticipation.BoundReplyMessageID)
				if cls.GroupParticipation.TaskScope == "new_request" {
					scores["participation_wait_new_request"] = 1
				}
				if cls.GroupParticipation.ForeignMentionsAreReferents {
					scores["participation_wait_foreign_mentions_are_referents"] = 1
				}
			case domain.GroupRelationOpen:
				scores["participation_wait_recipient"] = 2
				scores["participation_wait_observe"] = 1
			}
		}
		if decision.ReasonCode == domain.ReasonWaitHumanAnswer {
			scores["participation_wait_observe"] = 1
		}
		created, exists, err := d.requests.CreateRequest(ctx, domain.RequestRecord{
			BotID: task.BotID, ConversationID: task.ConversationID, OriginJobID: task.JobID,
			OriginSenderID: task.Message.SenderID, ThreadKey: open.ThreadKey, EvidenceCursor: task.Message.RowID,
			Kind: task.Kind, ScopeID: task.TargetID, SceneID: decision.SceneID, ReasonCode: string(domain.WaitReasonFor(cls)),
			TotalScore: int(decision.Scores["total"]), Scores: scores,
			MergedMessageIDs: []int64{task.Message.RowID}, LastMessageID: task.Message.RowID,
		}, waitUntil, task.ClaimToken)
		if err != nil {
			return fmt.Errorf("intent: create wait request: %w", err)
		}
		if exists && created.OriginJobID != task.JobID {
			// Another origin won the race: fold this message into the winning
			// request and end without a second wait job.
			// 另一个来源赢得了竞态：把本条消息并入获胜请求并结束，不再停第二个任务。
			if created.ReasonCode != string(domain.WaitObserveHumanAnswer) || !in.GroupParticipation {
				if err := d.requests.MergeMessage(ctx, created.ID, task.Message.RowID, waitUntil); err != nil {
					return fmt.Errorf("intent: merge message: %w", err)
				}
			}
			decision.Decision = domain.DecisionSilent
			decision.ReasonCode = domain.RequestReasonMerged
			decision.RequestID = created.ID
			decision.Steps = []domain.Step{{
				Index: 0, Phase: domain.StepPreprocess, NodeID: domain.NodePreprocess, NodeVersion: 1,
				Status: domain.NodeStatusExecuted, Branch: "merged", ReasonCode: domain.RequestReasonMerged,
				Summary: "并入未决等待请求",
			}}
			decision.WaitTimeMS = 0
			if err := record(&decision); err != nil {
				return err
			}
			d.logger.Info("intent decided", "job_id", task.JobID, "decision", "silent", "reason", domain.RequestReasonMerged)
			return nil
		}
		decision.RequestID = created.ID
	}
	decision.WaitTimeMS = delay.Milliseconds()
	if decision.RequestID == "" {
		decision.RequestID = open.ID
	}
	if err := record(&decision); err != nil {
		return err
	}
	d.logger.Info("intent decided",
		"job_id", task.JobID, "decision", "defer", "reason", decision.ReasonCode,
		"wait_ms", decision.WaitTimeMS, "request_id", decision.RequestID)
	// The decision is durable; parking the job back into the queue must not
	// count as a failure and keeps the memory-authorization claim alive.
	// 决策已持久化；把任务停回队列不计失败，并保持记忆授权认领有效。
	return &conversationdomain.WaitRescheduleError{Until: waitUntil}
}

func flatInt(scores map[string]float64) map[string]int {
	out := make(map[string]int, len(scores))
	for key, value := range scores {
		out[key] = int(value)
	}
	return out
}

func (d *Decider) classificationSkip(in domain.Input, runtime RuntimeConfig) string {
	switch {
	case !runtime.AIEnabled:
		return "intent_disabled"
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
		d.logger.Warn("scene classification failed")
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
	case "background_destination_unavailable", "background_destination_changed", "background_scope_denied", "background_history_denied", "background_disclosure_denied", "background_role_unavailable", "background_memory_unavailable", "background_participant_changed", "background_evidence_missing", "participation_source_unavailable", "semantic_replay_budget_exhausted":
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

// classificationPrompt resolves the immutable snapshot for one call.
// classificationPrompt 解析单次调用的不可变快照。
func (d *Decider) classificationPrompt(ctx context.Context, in domain.Input, runtime RuntimeConfig) domain.Prompt {
	if d.prompts == nil {
		prompt := domain.BuiltinPrompt(runtime.Provider)
		prompt.ConversationID = in.Task.ConversationID
		prompt.BotID = in.Task.BotID
		prompt.ScopeType = in.Task.Kind
		prompt.ScopeID = in.Task.TargetID
		prompt.TargetID = in.Task.TargetID
		return prompt
	}
	prompt := d.prompts.Resolve(ctx, runtime.Provider)
	prompt.ConversationID = in.Task.ConversationID
	prompt.BotID = in.Task.BotID
	prompt.ScopeType = in.Task.Kind
	prompt.ScopeID = in.Task.TargetID
	if prompt.TargetID == 0 {
		prompt.TargetID = in.Task.TargetID
	}
	return prompt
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
		if decision.Snapshot != nil && decision.Snapshot.Input.GroupParticipation && len(history) > 0 {
			frozen := decision.Snapshot.Input.Policy
			current, err := scopecontracts.ResolveConversation(ctx, d.scopes, task.BotID, task.Kind, task.TargetID)
			if err != nil {
				return err
			}
			if !current.Enabled || !current.StoreMessages || !current.AllowHistoryRead || current.ReplyMode != scopedomain.ModeIntentBased ||
				current.Version != frozen.Version || current.TemplateVersion != frozen.TemplateVersion {
				return nil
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
		task.ReplySemanticV3 = decision.Snapshot != nil && decision.Snapshot.Input.SemanticV3
		if decision.Snapshot != nil {
			task.IndependentQuestion = decision.Snapshot.Input.IndependentQuestion
			participation := decision.Snapshot.Classification.GroupParticipation
			if participation != nil && participation.Status == "complete" {
				task.ReplyPath = participation.ReplyPath
				task.ObservedGroupQuestion = decision.ReasonCode == domain.ReasonWaitUnanswered
				task.SupplementGroupAnswer = task.ObservedGroupQuestion && participation.Resolution == "partial"
				task.MergeBeforeSend = !task.ObservedGroupQuestion &&
					(participation.Relation == domain.GroupRelationDirected || participation.Relation == domain.GroupRelationOpen ||
						participation.Relation == domain.GroupRelationContinuation && participation.CandidateBound)
				input := decision.Snapshot.Input
				in := domain.Input{Task: task, CallIdentity: input.CallIdentity, BotName: input.BotName, Request: input.Request, Focus: input.Focus}
				var meta domain.MetadataSignals
				if input.GroupParticipationFreeze != nil && input.GroupParticipationFreeze.Metadata != nil {
					meta = *input.GroupParticipationFreeze.Metadata
				} else {
					meta = d.metadataSignals(ctx, task, in)
				}
				task.ProvisionalReplyRecipient = verifyReplyRecipientBeforeSend(in, decision.Snapshot.Classification, meta, decision)
			}
		}
		return d.executor.ExecuteReply(ctx, task, history)
	}
	return nil
}

// prepareDecisionInput assembles context within authorization boundaries.
// prepareDecisionInput 在授权边界内装配上下文。
func (d *Decider) prepareDecisionInput(ctx context.Context, in domain.Input, runtime RuntimeConfig) (domain.Input, bool, error) {
	in.SemanticV3 = runtime.SemanticV3 && in.Task.Kind == "group"
	in.GroupParticipation = runtime.GroupParticipation && in.Task.Kind == "group" && in.Policy.ReplyMode == scopedomain.ModeIntentBased
	in.CallIdentity = d.currentCallIdentity(ctx, in.Task.BotID)
	if d.groupNickname != nil && in.Task.Kind == "group" {
		in.CallIdentity.GroupNickname = strings.TrimSpace(d.groupNickname(ctx, in.Task.BotID, in.Task.Kind, in.Task.TargetID))
	}
	in.Provider, in.Model = runtime.Provider, runtime.Model
	var degraded bool
	if in.Task.ConversationID != "" {
		var err error
		in.Recent, in.Activity, degraded, err = d.loadContext(ctx, in.Task, in.Policy, true)
		if err != nil {
			return in, degraded, err
		}
	} else {
		in.Recent = nil
		in.Activity = domain.BotActivity{Known: true}
	}
	if in.Task.Kind == "group" && (in.Task.Message.RowID > 0 || in.Task.JobID == 0 && !in.Task.Message.CreatedAt.IsZero()) {
		in.Recent, _ = recentGroupMessages(in, true)
		in.GroupContext = buildGroupContext(in)
	}
	// Skips the history window when the message carries explicit media context
	// so the classifier sees only the immediate question.
	// 消息携带明确媒体上下文时跳过历史窗口，让分类器只看到当前问题。
	in.HistoryWindowSkipped = false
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
	historyLimit := d.runtimeFor(ctx).HistoryLimit
	observability.RecordObservation(span, "langfuse.observation.input", map[string]any{
		"conversation_id": task.ConversationID,
		"history_limit":   historyLimit,
		"history_allowed": policy.AllowHistoryRead,
	})

	var history []domain.Message
	degraded := false
	if policy.AllowHistoryRead && readHistory && d.history != nil {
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
			history, err = d.history.RecentIntentMessages(ctx, task.ConversationID, historyLimit)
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
	if d.activity != nil {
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

func verifyReplyRecipientBeforeSend(in domain.Input, cls domain.Classification, meta domain.MetadataSignals, decision domain.FinalDecision) bool {
	p := cls.GroupParticipation
	if in.Task.Kind != "group" || decision.Decision != domain.DecisionReply ||
		decision.ReasonCode != domain.ReasonSceneDirected || meta.Explicit || meta.NameCalled ||
		in.Request != nil || in.Focus != nil || p == nil || p.Status != "complete" ||
		p.Relation != domain.GroupRelationDirected || p.Addressee != "bot" || p.CandidateBound || p.CandidateID != "" ||
		p.BoundSourceMessageID != 0 || p.BoundReplyMessageID != 0 || p.HistoricalReplyID != 0 || p.ForeignMentionsAreReferents {
		return false
	}
	text := strings.ToLower(in.Task.Message.Text)
	for _, name := range in.CallNames() {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" && strings.Contains(text, name) {
			return false
		}
	}
	return true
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
		decision.Steps = engineSteps(in, cls, meta, hard, *decision, latency, asked)
		if err := step(6, domain.StepScore, contracts.LiveDecisionFacts{ReasonCode: decision.ReasonCode, Decision: string(decision.Decision)}); err != nil {
			return errOrStartFailure(err)
		}
		if cls.ParticipationFreeze != nil {
			cls.ParticipationFreeze.Metadata = &meta
		}
		decision.Snapshot = &domain.DecisionSnapshot{
			Version: domain.SnapshotVersion, FlowVersion: domain.FlowVersion, RunID: runID,
			Input: domain.SnapshotInput{
				IntentImage: cls.IntentImage,
				Pictures:    pictures, WorkerAuditRunID: auditcontracts.RunID(ctx),
				MediaEvidenceVersion: media.ModelMediaVersion, IntentAsked: asked,
				GenerationEligible: decision.Decision == domain.DecisionReply && d.executor != nil && runtime.AIEnabled,
				Task:               snapshotTask(in), BotName: in.BotName, CallIdentity: in.CallIdentity,
				Recent: snapshotRecent(in), Request: in.Request, GroupContext: in.GroupContext, Focus: in.Focus, FocusCandidates: in.FocusCandidates, SemanticV3: in.SemanticV3, GroupParticipation: in.GroupParticipation,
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
				"history_limit": runtime.HistoryLimit,
				"engine_mode":   string(runtime.Engine.Mode),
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
				if decision.ReasonCode == "wait_unanswered" {
					final, reason, err := journal.CommittedDecision(writeCtx, task.JobID, runID)
					if err != nil {
						return err
					}
					decision.Decision, decision.ReasonCode = final, reason
				}
				return nil
			})
		} else {
			recordErr = d.recorder.Record(ctx, task.JobID, *decision, task.ClaimToken)
		}
		if recordErr != nil {
			_ = finishAudit(ctx, "failed", "decision_record_failed", nil)
			if _, ok := d.recorder.(decisionRecoveryJournal); ok && decision.WaitFinish != nil && !startFailed {
				return waitResumeError{recordErr}
			}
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
			if cls.BackgroundEvidence.Participant != nil {
				return decisionPersistenceError{cause: fmt.Errorf("intent: participant evidence no longer authorized: %s", reason)}
			}
			if in.SemanticV3 && len(in.FocusCandidates) > 0 {
				return fmt.Errorf("intent: focus evidence no longer authorized: %s", reason)
			}
			if decision.ReasonCode == "wait_unanswered" {
				return fmt.Errorf("intent: expired observation no longer authorized: %s", reason)
			}
			unavailable := domain.Unavailable(reason, cls.ExternalRequests, cls.UnknownRequests)
			unavailable.SemanticV3Window = cls.SemanticV3Window
			cls = unavailable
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
	return in.Task.Kind == "group" && in.Task.Message.MessageID != 0 &&
		(in.Request == nil || in.Request.OriginJobID != in.Task.JobID) &&
		cls.Available && p != nil && p.Status == "complete" && p.Relation == domain.GroupRelationDirected &&
		p.MessageState == domain.MessageStateComplete && !p.CandidateBound &&
		(p.ReplyPath == domain.ReplyPathOrdinary || p.ReplyPath == domain.ReplyPathToolMedia) &&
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
	batches := [][]domain.Message{cls.GroupParticipationHistory}
	if in.Request != nil {
		batches = append(batches, in.Request.Accumulated, in.Request.Delta)
	}
	for _, batch := range batches {
		for _, message := range batch {
			if message.MessageID != 0 && !known[message.MessageID] &&
				(in.Task.QuotesMessage(message.MessageID) || slices.Contains(cls.GroupParticipation.EvidenceMessageIDs, message.MessageID)) {
				known[message.MessageID] = true
				message.MentionSegments = mentionProjection(message)
				message.Segments = nil
				evidence = append(evidence, message)
			}
		}
	}
	return evidence
}

// engineSteps renders the fixed v2 flow nodes for one decision.
// engineSteps 为单次决策渲染固定的 v2 流程节点。
func engineSteps(in domain.Input, cls domain.Classification, meta domain.MetadataSignals,
	hard domain.HardRule, decision domain.FinalDecision, latency int64, asked bool,
) []domain.Step {
	policy := in.Policy
	steps := []domain.Step{{
		Index: 0, Phase: domain.StepPreprocess, NodeID: domain.NodePreprocess, NodeVersion: 1,
		Status: domain.NodeStatusExecuted, Branch: "accepted",
		Summary: "事件有效", Detail: map[string]any{
			"Explicit": meta.Explicit, "SelfMessage": meta.SelfMessage,
			"Silenced":  meta.Silenced,
			"Duplicate": meta.Duplicate,
		},
	}, {
		Index: 1, Phase: domain.StepContext, NodeID: domain.NodeContext, NodeVersion: 1,
		Status: domain.NodeStatusExecuted, Branch: contextBranch(in),
		Summary: "上下文已装配", Detail: map[string]any{
			"HistoryCount": len(in.Recent), "HistoryAllowed": policy.AllowHistoryRead,
			"ActivityKnown": in.Activity.Known, "GroupContext": in.GroupContext != nil,
			"RequestOpen": in.Request != nil,
		},
		Evidence: []domain.Evidence{{Kind: "policy", Text: "reply_mode=" + string(policy.ReplyMode)}},
	}}
	if asked {
		branch := "executed"
		status := domain.NodeStatusExecuted
		if !cls.Available {
			branch, status = "degraded", domain.NodeStatusDegraded
		}
		steps = append(steps, domain.Step{
			Index: 2, Phase: domain.StepClassify, NodeID: domain.NodeClassify, NodeVersion: 1,
			Status: status, Branch: branch, ReasonCode: cls.FailureCode,
			Summary: cls.SceneSummary(), Detail: map[string]any{
				"Scene": cls.PrimaryScene, "Target": string(cls.Target),
				"MessageState": cls.MessageState, "Control": string(cls.Control),
				"AlreadyResolved": cls.AlreadyResolved, "Confidence": cls.Confidence,
				"Available": cls.Available, "ExternalRequests": cls.ExternalRequests, "UnknownRequests": cls.UnknownRequests,
				"Provider": in.Provider, "Model": in.Model, "PromptHash": in.Prompt.Hash,
			},
			DurationMS: latency,
		})
	} else {
		steps = append(steps, domain.Step{
			Index: 2, Phase: domain.StepClassify, NodeID: domain.NodeClassify, NodeVersion: 1,
			Status: domain.NodeStatusSkipped, Branch: "skipped", ReasonCode: in.ClassificationSkip,
			Summary: "确定性路径，跳过分类",
		})
	}
	steps = append(steps, domain.Step{
		Index: 3, Phase: domain.StepRules, NodeID: domain.NodeRules, NodeVersion: 1,
		Status: domain.NodeStatusExecuted, Branch: string(hard.Action), ReasonCode: hard.ReasonCode,
		Summary: hardRuleSummary(hard, decision), Detail: map[string]any{"RuleID": hard.RuleID, "TaskAction": hard.TaskAction},
	})
	if decision.ScoreBreakdown.Total != 0 || decision.ReasonCode == domain.ReasonScoreReply ||
		decision.ReasonCode == domain.ReasonWaitScore || decision.ReasonCode == domain.ReasonLowScore ||
		decision.ReasonCode == domain.ReasonNoResponseNeeded || decision.ReasonCode == domain.ReasonRateLimited {
		steps = append(steps, domain.Step{
			Index: 4, Phase: domain.StepScore, NodeID: domain.NodeScore, NodeVersion: 1,
			Status: domain.NodeStatusExecuted, Branch: string(decision.Decision), ReasonCode: decision.ReasonCode,
			Summary: decision.ScoreBreakdown.String(), Detail: map[string]any{
				"Addressing": decision.ScoreBreakdown.Addressing, "Intent": decision.ScoreBreakdown.Intent,
				"Context": decision.ScoreBreakdown.Context, "Value": decision.ScoreBreakdown.Value,
				"Penalty": decision.ScoreBreakdown.Penalty, "Total": decision.ScoreBreakdown.Total,
				"Reasons": decision.ScoreBreakdown.Reasons,
			},
		})
	}
	steps = append(steps, domain.Step{
		Index: len(steps), Phase: domain.StepFinal, NodeID: domain.NodeDecision, NodeVersion: 1,
		Status: domain.NodeStatusExecuted, Branch: string(decision.Decision), ReasonCode: decision.ReasonCode,
		Summary: domain.ReasonText(decision.ReasonCode), Detail: map[string]any{
			"WaitTimeMS": decision.WaitTimeMS, "RequestID": decision.RequestID, "ControlTask": decision.ControlTask,
		},
	})
	return steps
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

func hardRuleSummary(hard domain.HardRule, decision domain.FinalDecision) string {
	if hard.RuleID == "" || hard.RuleID == "R13" && hard.ReasonCode == "" {
		return "无强制规则命中，进入评分"
	}
	return domain.ReasonText(decision.ReasonCode)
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
	meta := d.metadataSignals(ctx, in.Task, in)
	in.ClassificationSkip = d.classificationSkip(in, runtime)
	if in.ClassificationSkip != "" {
		recordClassificationSkip(ctx, in.ClassificationSkip)
		hard := domain.EvaluateHardRules(in, domain.Classification{}, meta)
		decision := composeDecision(in, domain.Classification{}, meta, hard, 0)
		return decision, engineSteps(in, domain.Classification{}, meta, hard, decision, 0, false)
	}
	var cls domain.Classification
	var latency int64
	if !full {
		in.ClassificationSkip = "simulation_rules_only"
	}
	if full {
		cls, latency = d.decideSemantic(ctx, in)
	} else {
		recordClassificationSkip(ctx, in.ClassificationSkip)
	}
	in.BindV3Focus(cls)
	hard := domain.EvaluateHardRules(in, cls, meta)
	decision := composeDecision(in, cls, meta, hard, latency)
	decision.SceneID = cls.PrimaryScene
	decision.HardRule = hard.RuleID
	decision.LatencyMS = latency
	if decision.ReasonCode == "" {
		decision.ReasonCode = domain.ReasonNoResponseNeeded
	}
	return decision, engineSteps(in, cls, meta, hard, decision, latency, full)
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
