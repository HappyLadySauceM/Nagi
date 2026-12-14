// Replay evaluation: re-run recorded decisions against the current engine
// without writing decisions or delivering messages.
// 回放评估：在当前引擎上重放已记录的决策，不写决策、不投递消息。
package application

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	auditcontracts "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

const replayConfirmationTTL = 10 * time.Minute

var (
	// ErrReplayConfirmationRequired rejects a model replay without a fresh
	// server-issued confirmation token.
	// ErrReplayConfirmationRequired 拒绝没有新鲜服务端确认令牌的模型回放。
	ErrReplayConfirmationRequired = errors.New("intent: replay confirmation required")
	// ErrReplayConfirmationExpired rejects a token past its bounded lifetime.
	// ErrReplayConfirmationExpired 拒绝超出有效期的令牌。
	ErrReplayConfirmationExpired = errors.New("intent: replay confirmation expired")
	// ErrReplayConfirmationStale rejects a token whose parameters no longer
	// match the current model, prompt or estimated input.
	// ErrReplayConfirmationStale 拒绝参数与当前模型、Prompt 或估算输入不再一致的令牌。
	ErrReplayConfirmationStale   = errors.New("intent: replay confirmation stale")
	ErrReplayEvaluationNotFound  = errors.New("intent: replay evaluation not found")
	ErrReplayEvaluationStoreDown = errors.New("intent: replay evaluation store unavailable")
	// ErrSnapshotMissing reports decisions that cannot be replayed faithfully.
	// ErrSnapshotMissing 表示无法忠实回放的决策。
	ErrSnapshotMissing = errors.New("intent: replay snapshot missing")
)

// SnapshotReader loads the stored snapshot of one decision.
// SnapshotReader 读取单条决策的已存快照。
type SnapshotReader interface {
	Snapshot(ctx context.Context, decisionID int64) (domain.DecisionSnapshot, error)
}

// ReplayEvaluationRepository persists independent replay evaluation records.
// ReplayEvaluationRepository 持久化独立的回放评估记录。
type ReplayEvaluationRepository interface {
	Create(ctx context.Context, evaluation contracts.ReplayEvaluation) (contracts.ReplayEvaluation, error)
	Get(ctx context.Context, id int64) (contracts.ReplayEvaluation, error)
	List(ctx context.Context, query contracts.ReplayEvaluationQuery) ([]contracts.ReplayEvaluationSummary, error)
}

type replayConfirmation struct {
	decisionID  int64
	fingerprint string
	budget      contracts.ReplayBudgetPlan
	destination string
	expiresAt   time.Time
}

// ReplayService re-evaluates decisions without writing or delivering.
// ReplayService 在不写入决策、不投递消息的情况下重算决策。
type ReplayService struct {
	decider       *Decider
	records       contracts.DecisionReader
	snapshots     SnapshotReader
	evaluations   ReplayEvaluationRepository
	mu            sync.Mutex
	confirmations map[string]replayConfirmation
	budgetPlanner func(context.Context, contracts.ReplayParameters) contracts.ReplayBudgetPlan
}

func NewReplayService(decider *Decider, records contracts.DecisionReader, snapshots SnapshotReader, evaluations ...ReplayEvaluationRepository) *ReplayService {
	svc := &ReplayService{decider: decider, records: records, snapshots: snapshots, confirmations: make(map[string]replayConfirmation)}
	if len(evaluations) > 0 {
		svc.evaluations = evaluations[0]
	}
	return svc
}

func (s *ReplayService) WithReplayBudgetPlanner(planner func(context.Context, contracts.ReplayParameters) contracts.ReplayBudgetPlan) *ReplayService {
	s.budgetPlanner = planner
	return s
}

// snapshotMissingField reports whether the snapshot is explicitly missing a field.
// snapshotMissingField 报告快照是否明确缺失某个字段。
func snapshotMissingField(missing []string, field string) bool {
	for _, item := range missing {
		if item == field {
			return true
		}
	}
	return false
}

// frozenInput rebuilds the exact decision input from a v2 snapshot and reports
// why a snapshot cannot be replayed when it cannot.
// frozenInput 从 v2 快照重建精确决策输入；无法回放时给出原因。
func frozenInput(snapshot domain.DecisionSnapshot) (domain.Input, string) {
	if snapshotMissingField(snapshot.MissingFields, domain.RetiredIntentPolicy) {
		return domain.Input{}, domain.RetiredIntentPolicy
	}
	if snapshot.Version != domain.SnapshotVersion {
		return domain.Input{}, "snapshot_legacy"
	}
	in := domain.Input{
		Task: snapshot.Input.Task, BotName: snapshot.Input.BotName,
		CallIdentity: snapshot.Input.CallIdentity, Recent: snapshot.Input.Recent,
		GroupContext: snapshot.Input.GroupContext, Focus: snapshot.Input.Focus,
		Activity: snapshot.Input.Activity, Policy: snapshot.Input.Policy,
		Engine: snapshot.Input.Engine, Now: snapshot.Input.Now, Prompt: snapshot.Prompt,
	}
	in.GroupParticipation = snapshot.Input.GroupParticipation
	in.FrozenParticipation = snapshot.Input.GroupParticipationFreeze
	in.IntentImage = snapshot.Input.IntentImage
	if in.GroupParticipation {
		in.Recent = append(slices.Clone(in.Recent), snapshot.Input.GroupParticipationEvidence...)
	}
	in.SemanticV3 = snapshot.Input.SemanticV3 || snapshot.Classification.SemanticV3 != nil
	in.FocusCandidates = snapshot.Input.FocusCandidates
	if in.SemanticV3 && len(in.FocusCandidates) == 0 && in.Focus != nil {
		in.FocusCandidates = []domain.FocusTurn{*in.Focus}
	}
	in.BindV3Focus(snapshot.Classification)
	if snapshotMissingField(snapshot.MissingFields, "classification") {
		return in, "snapshot_partial"
	}
	// Frozen background evidence keeps the replay independent of current stores.
	// 冻结的背景证据让回放不依赖当前存储。
	in.FixedBackground = snapshot.Input.IntentAsked
	in.FrozenBackground = snapshot.Classification.BackgroundEvidence
	return in, ""
}

// ShadowGroupDecision evaluates one complete frozen snapshot without live dependencies.
// ShadowGroupDecision 对指定群的一份完整冻结快照求值，所有输入均来自调用方。
func ShadowGroupDecision(botID, groupID int64, snapshot domain.DecisionSnapshot, meta domain.MetadataSignals) (domain.Decision, string, error) {
	task := snapshot.Input.Task
	if botID <= 0 || groupID <= 0 || task.Kind != "group" || task.BotID != botID || task.TargetID != groupID {
		return "", "", errors.New("intent: snapshot outside selected group")
	}
	in, reason := frozenInput(snapshot)
	if reason != "" || len(snapshot.MissingFields) > 0 || snapshot.Input.Now.IsZero() ||
		snapshot.Input.DialogueVersion != domain.DialogueVersion {
		return "", "", ErrSnapshotMissing
	}
	if snapshot.Input.DialogueMetadata != nil {
		meta = *snapshot.Input.DialogueMetadata
	}
	hard := domain.EvaluateParticipationRules(in, snapshot.Classification, meta)
	return hard.Action, hard.ReasonCode, nil
}

// engineFromContext uses the decider's current engine config for recalcs.
// engineFromContext 让重算使用决策器当前的引擎配置。
func (s *ReplayService) currentEngine(ctx context.Context) domain.EngineConfig {
	return s.decider.runtimeFor(ctx).Engine
}

func (s *ReplayService) groupReplayReason(_ context.Context, snapshot domain.DecisionSnapshot, model bool) string {
	if freeze := snapshot.Input.GroupParticipationFreeze; freeze != nil && freeze.Version != domain.GroupParticipationFreezeVersion {
		return domain.RetiredIntentPolicy
	}
	if snapshot.Input.DialogueVersion != domain.DialogueVersion {
		return domain.RetiredIntentPolicy
	}
	if model {
		if !snapshot.Input.GroupParticipation || !snapshot.Input.IntentAsked {
			return "group_participation_model_input_missing"
		}
		return groupParticipationModelReplayReason(snapshot)
	}
	return ""
}

func groupParticipationModelReplayReason(snapshot domain.DecisionSnapshot) string {
	freeze := snapshot.Input.GroupParticipationFreeze
	if _, ok := RestoreParticipationWindow(freeze); !ok {
		return "group_participation_model_input_missing"
	}
	if !validParticipationCall(freeze.First) || freeze.Metadata == nil || freeze.Dialogue == nil {
		return "group_participation_first_request_missing"
	}
	if freeze.Review != nil && (!validParticipationRequest(*freeze.Review) || freeze.First.ModelFingerprint != freeze.Review.ModelFingerprint) {
		return "participation_replay_call_changed"
	}
	return ""
}

func validParticipationCall(call domain.ParticipationCall) bool {
	return validParticipationRequest(call) && json.Valid([]byte(call.Response)) &&
		call.ResponseHash == fmt.Sprintf("%x", sha256.Sum256([]byte(call.Response)))
}

func validParticipationRequest(call domain.ParticipationCall) bool {
	return call.ModelFingerprint != "" && call.Protocol != "" && call.Model != "" && call.RenderedPrompt != "" && json.Valid([]byte(call.Request)) &&
		call.PromptHash == fmt.Sprintf("%x", sha256.Sum256([]byte(call.RenderedPrompt)))
}

// Recalculate re-runs mandatory rules and scoring from the stored classification
// with the current engine configuration. It never calls the model.
// Recalculate 用已保存的分类与当前引擎配置重跑强制规则与评分；绝不调用模型。
func (s *ReplayService) Recalculate(ctx context.Context, decisionID int64) (contracts.Run, contracts.Run, bool, error) {
	if s == nil || s.decider == nil || s.records == nil || s.snapshots == nil {
		return contracts.Run{}, contracts.Run{}, false, fmt.Errorf("intent: replay unavailable")
	}
	record, err := s.records.Get(ctx, decisionID)
	if err != nil {
		return contracts.Run{}, contracts.Run{}, false, err
	}
	snapshot, err := s.snapshots.Snapshot(ctx, decisionID)
	if err != nil {
		return contracts.Run{}, contracts.Run{}, false, err
	}
	in, reason := frozenInput(snapshot)
	if reason == "" {
		reason = s.groupReplayReason(ctx, snapshot, false)
	}
	if reason != "" {
		before := BuildRunFromRecord(record, contracts.Delivery{})
		after := notComparableRun(reason, snapshot)
		return before, after, false, nil
	}
	// Configuration drift is exactly what this replay exposes: the frozen
	// engine config is replaced by the current one.
	// 配置漂移正是该回放要暴露的内容：冻结的引擎配置被当前配置替换。
	in.Engine = s.currentEngine(ctx)
	meta := snapshot.Input.DialogueMetadata
	if meta == nil && snapshot.Input.GroupParticipationFreeze != nil {
		meta = snapshot.Input.GroupParticipationFreeze.Metadata
	}
	if meta == nil {
		before := BuildRunFromRecord(record, contracts.Delivery{})
		return before, notComparableRun("snapshot_partial", snapshot), false, nil
	}
	hard := domain.EvaluateParticipationRules(in, snapshot.Classification, *meta)
	decision := composeParticipationDecision(in, snapshot.Classification, hard, 0)
	decision.FlowVersion = domain.FlowVersion
	decision.Steps = dialogueSteps(in, snapshot.Classification, *meta, hard, decision, false)
	before := BuildRunFromRecord(record, contracts.Delivery{})
	after := BuildRunFromDecision(decision, contracts.Delivery{})
	changed := changed(before, after)
	return before, after, changed, nil
}

type replaySemanticResult struct {
	input  domain.Input
	answer domain.Classification
}

// ReplayModel re-runs the semantic call for one stored decision and returns the
// resulting run without persisting it.
// ReplayModel 对一条已存决策重跑语义调用并返回结果运行，不持久化。
func (s *ReplayService) ReplayModel(ctx context.Context, decisionID int64) (contracts.Run, error) {
	run, _, err := s.replayModel(ctx, decisionID)
	return run, err
}

// replayModel executes the frozen-input model replay.
// replayModel 执行冻结输入的模型回放。
func (s *ReplayService) replayModel(ctx context.Context, decisionID int64) (contracts.Run, domain.Classification, error) {
	if s == nil || s.decider == nil || s.snapshots == nil || s.decider.semantic == nil {
		return contracts.Run{}, domain.Classification{}, fmt.Errorf("intent: replay unavailable")
	}
	snapshot, err := s.snapshots.Snapshot(ctx, decisionID)
	if err != nil {
		return contracts.Run{}, domain.Classification{}, err
	}
	in, reason := frozenInput(snapshot)
	if reason == "" {
		reason = s.groupReplayReason(ctx, snapshot, true)
	}
	if reason != "" {
		return notComparableRun(reason, snapshot), domain.Classification{}, nil
	}
	if !s.decider.runtimeFor(ctx).AIEnabled {
		return notComparableRun("intent_disabled", snapshot), domain.Classification{}, nil
	}
	if in.SemanticV3 {
		in.Focus = nil
	}
	answer, err := s.decider.semantic.Decide(ctx, in)
	if in.GroupParticipation && (!answer.Available || err != nil) {
		reason := answer.BackgroundFailure
		if reason == "" {
			reason = answer.FailureCode
		}
		if reason == "" {
			reason = "participation_replay_unusable"
		}
		run := notComparableRun(reason, snapshot)
		run.Replay = modelReplayInfo(answer, "not_comparable", reason)
		return run, answer, nil
	}
	if err != nil && !errors.Is(err, auditcontracts.ErrModelMediaStart) {
		return notComparableRun("semantic_call_failed", snapshot), answer, err
	}
	if errors.Is(err, auditcontracts.ErrModelMediaStart) {
		return notComparableRun("semantic_media_start", snapshot), answer, nil
	}
	// A stopped semantic run (disclosure revoked, destination changed) is not
	// comparable with the original decision.
	// 被中止的语义运行（披露撤销、目的地变更）与原始决策不可比。
	if !answer.Available && answer.BackgroundFailure != "" {
		return notComparableRun(answer.BackgroundFailure, snapshot), answer, nil
	}
	// Re-running mandatory rules and scoring with the fresh answer mirrors the
	// live pipeline after the classification node.
	// 用新回答重跑强制规则与评分，镜像在线流水线分类节点之后的路径。
	if !in.GroupParticipation {
		in.Engine = s.currentEngine(ctx)
	}
	var meta domain.MetadataSignals
	if in.FrozenParticipation != nil && in.FrozenParticipation.Metadata != nil {
		meta = *in.FrozenParticipation.Metadata
	} else {
		meta = s.decider.metadataSignals(ctx, in.Task, in)
	}
	in.BindV3Focus(answer)
	hard := domain.EvaluateParticipationRules(in, answer, meta)
	decision := composeParticipationDecision(in, answer, hard, 0)
	decision.HardRule = hard.RuleID
	decision.SceneID = answer.PrimaryScene
	if decision.ReasonCode == "" {
		decision.ReasonCode = domain.ReasonNoResponseNeeded
	}
	decision.FlowVersion = domain.FlowVersion
	decision.Steps = dialogueSteps(in, answer, meta, hard, decision, true)
	run := BuildRunFromDecision(decision, contracts.Delivery{})
	run.Replay = modelReplayInfo(answer, "completed", "")
	return run, answer, nil
}

func modelReplayInfo(answer domain.Classification, status, reason string) *contracts.ReplayInfo {
	info := &contracts.ReplayInfo{Status: status, ReasonCode: reason, ExternalRequests: answer.ExternalRequests, UnresolvedReservations: answer.UnknownRequests}
	if freeze := answer.ParticipationFreeze; freeze != nil {
		info.Dialogue = freeze.Dialogue
	}
	for _, attempt := range answer.Attempts {
		row := contracts.ReplayAttempt{Outcome: attempt.Outcome, Memory: attempt.Memory}
		if attempt.InputTokens != nil {
			row.InputTokens = attempt.InputTokens
		}
		if attempt.OutputTokens != nil {
			row.OutputTokens = attempt.OutputTokens
		}
		if attempt.Budget != nil {
			budget := contracts.ReplayAttemptBudget{
				RequestReserved: attempt.Budget.RequestReserved, RequestHeld: attempt.Budget.RequestHeld,
				RemainingRequests: attempt.Budget.RemainingRequests,
			}
			if attempt.Budget.ReservedAmountMicros != nil {
				budget.ReservedAmountMicros = attempt.Budget.ReservedAmountMicros
			}
			if attempt.Budget.HeldAmountMicros != nil {
				budget.HeldAmountMicros = attempt.Budget.HeldAmountMicros
			}
			if attempt.Budget.RemainingAmountMicros != nil {
				budget.RemainingAmountMicros = attempt.Budget.RemainingAmountMicros
			}
			budget.ReservationCurrency = attempt.Budget.ReservationCurrency
			budget.PriceVersion = attempt.Budget.PriceVersion
			row.Budget = &budget
		}
		info.Attempts = append(info.Attempts, row)
	}
	if info.ExternalRequests > 0 && len(info.Attempts) == 0 {
		// 保证每次实际请求都有预算行，供 held 统计与审计。
		info.Attempts = append(info.Attempts, contracts.ReplayAttempt{Outcome: "sent"})
	}
	return info
}

// EstimateModelReplay returns the server-side cost and token estimate before a
// confirmed model replay.
// EstimateModelReplay 在确认模型回放前返回服务端费用与 token 估算。
func (s *ReplayService) EstimateModelReplay(ctx context.Context, decisionID int64) (contracts.ReplayCostEstimate, error) {
	params, err := s.modelReplayParameters(ctx, decisionID)
	if err != nil {
		return contracts.ReplayCostEstimate{}, err
	}
	if params.BackgroundReason != "" {
		return contracts.ReplayCostEstimate{DecisionID: decisionID, Provider: params.Provider, Model: params.Model, SampleCount: params.SampleCount, Status: "not_comparable", ReasonCode: params.BackgroundReason, Cost: replayCostForModel(0)}, nil
	}
	fingerprint := replayFingerprint(decisionID, params)
	token := newReplayToken()
	expires := time.Now().Add(replayConfirmationTTL)
	s.mu.Lock()
	if s.confirmations == nil {
		s.confirmations = make(map[string]replayConfirmation)
	}
	now := time.Now()
	for key, record := range s.confirmations {
		if now.After(record.expiresAt) {
			delete(s.confirmations, key)
		}
	}
	s.confirmations[token] = replayConfirmation{decisionID: decisionID, fingerprint: fingerprint, budget: params.Budget, destination: params.DestinationFingerprint, expiresAt: expires}
	s.mu.Unlock()
	return contracts.ReplayCostEstimate{
		DecisionID: decisionID, Provider: params.Provider, Model: params.Model,
		SampleCount: params.SampleCount, EstimatedExternalRequests: params.EstimatedExternalRequests,
		Budget: &params.Budget, TokenEstimate: params.TokenEstimate,
		Cost:              replayCostForModel(params.EstimatedExternalRequests),
		ConfirmationToken: token, ExpiresAt: expires, ParametersFingerprint: fingerprint,
	}, nil
}

// ReplayModelConfirmed executes a model replay only after validating a fresh
// confirmation token bound to the current parameters.
// ReplayModelConfirmed 仅在验证绑定当前参数的新鲜确认令牌后执行模型回放。
func (s *ReplayService) ReplayModelConfirmed(ctx context.Context, decisionID int64, token, name, note string) (contracts.ReplayEvaluation, error) {
	if token == "" {
		return contracts.ReplayEvaluation{}, ErrReplayConfirmationRequired
	}
	if s.records == nil || s.evaluations == nil {
		return contracts.ReplayEvaluation{}, ErrReplayEvaluationStoreDown
	}
	params, err := s.consumeConfirmation(ctx, decisionID, token)
	if err != nil {
		return contracts.ReplayEvaluation{}, err
	}
	record, err := s.records.Get(ctx, decisionID)
	if err != nil {
		return contracts.ReplayEvaluation{}, err
	}
	snapshot, err := s.snapshots.Snapshot(ctx, decisionID)
	if err != nil {
		return contracts.ReplayEvaluation{}, err
	}
	budget := &replayBudget{plan: params.Budget, destination: params.DestinationFingerprint}
	run := notComparableRun(params.BackgroundReason, snapshot)
	var answer domain.Classification
	if params.BackgroundReason == "" {
		run, answer, err = s.replayModel(context.WithValue(ctx, replayBudgetKey{}, budget), decisionID)
		if err != nil {
			return contracts.ReplayEvaluation{}, err
		}
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	save := func(run contracts.Run) (contracts.ReplayEvaluation, error) {
		if run.Replay != nil {
			balance := budget.summary()
			run.Replay.Budget = &balance
		}
		before := BuildRunFromRecord(record, contracts.Delivery{})
		before.Prompt = promptInfoFromDomain(snapshot.Prompt)
		run.JobID = before.JobID
		evaluation := contracts.ReplayEvaluation{
			DecisionID: decisionID, BotID: record.BotID, Mode: contracts.ReplayModeModel, Name: name, Note: note,
			Changed: (run.Replay == nil || run.Replay.Status != "not_comparable") && changed(before, run), Before: before, After: run,
			Parameters: params, Cost: replayCostForModel(params.EstimatedExternalRequests),
			Reproduction: reproductionFrom(run, snapshot), CreatedAt: time.Now(),
		}
		if run.Replay != nil {
			evaluation.Cost = replayCostForModel(run.Replay.ExternalRequests + run.Replay.UnresolvedReservations)
		}
		return s.evaluations.Create(persistCtx, evaluation)
	}
	if guard, ok := s.decider.semantic.(semanticResultGuard); ok && answer.Available {
		var evaluation contracts.ReplayEvaluation
		reason, err := guard.WithSemanticResult(persistCtx, inputForReplay(snapshot), answer, func() error {
			var saveErr error
			evaluation, saveErr = save(run)
			return saveErr
		})
		if err != nil {
			return contracts.ReplayEvaluation{}, err
		}
		if reason == "" {
			return evaluation, nil
		}
		run = notComparableRun(reason, snapshot)
		run.Replay = modelReplayInfo(answer, "not_comparable", reason)
	}
	return save(run)
}

func inputForReplay(snapshot domain.DecisionSnapshot) domain.Input {
	return domain.Input{Task: snapshot.Input.Task, Policy: snapshot.Input.Policy, Now: snapshot.Input.Now,
		GroupParticipation: snapshot.Input.GroupParticipation, FixedBackground: snapshot.Input.GroupParticipation && snapshot.Input.IntentAsked,
		FrozenParticipation: snapshot.Input.GroupParticipationFreeze, FrozenBackground: snapshot.Classification.BackgroundEvidence,
		IntentImage: snapshot.Input.IntentImage}
}

// SaveRecalculateEvaluation runs the free local recalculation and persists an
// independent evaluation record. It never calls a model or sends a message.
// SaveRecalculateEvaluation 执行免费的本地重算并保存独立评估记录；
// 绝不调用模型或发送消息。
func (s *ReplayService) SaveRecalculateEvaluation(ctx context.Context, decisionID int64, name, note string) (contracts.ReplayEvaluation, error) {
	if s.evaluations == nil || s.records == nil {
		return contracts.ReplayEvaluation{}, ErrReplayEvaluationStoreDown
	}
	before, after, changedResult, err := s.Recalculate(ctx, decisionID)
	if err != nil {
		return contracts.ReplayEvaluation{}, err
	}
	record, err := s.records.Get(ctx, decisionID)
	if err != nil {
		return contracts.ReplayEvaluation{}, err
	}
	snapshot, err := s.snapshots.Snapshot(ctx, decisionID)
	if err != nil {
		return contracts.ReplayEvaluation{}, err
	}
	runtime := s.decider.runtimeFor(ctx)
	params := contracts.ReplayParameters{
		Provider: runtime.Provider, Model: runtime.Model,
		PromptID: snapshot.Prompt.ID, PromptVersion: snapshot.Prompt.Version, PromptHash: snapshot.Prompt.Hash,
		RulesetVersion: domain.GroupParticipationVersion, SampleCount: 1,
	}
	evaluation := contracts.ReplayEvaluation{
		DecisionID: decisionID, BotID: record.BotID, Mode: contracts.ReplayModeRecalculate, Name: name, Note: note,
		Changed: changedResult, Before: before, After: after,
		Parameters: params, Cost: localReplayCost(),
		Reproduction: reproductionFrom(after, snapshot), CreatedAt: time.Now(),
	}
	return s.evaluations.Create(ctx, evaluation)
}

// ListEvaluations returns independently saved replay results.
// ListEvaluations 返回独立保存的回放结果。
func (s *ReplayService) ListEvaluations(ctx context.Context, query contracts.ReplayEvaluationQuery) ([]contracts.ReplayEvaluationSummary, error) {
	if s == nil || s.evaluations == nil {
		return nil, ErrReplayEvaluationStoreDown
	}
	return s.evaluations.List(ctx, query)
}

// GetEvaluation loads one saved evaluation.
// GetEvaluation 读取一条已保存的评估。
func (s *ReplayService) GetEvaluation(ctx context.Context, id int64) (contracts.ReplayEvaluation, error) {
	if s == nil || s.evaluations == nil {
		return contracts.ReplayEvaluation{}, ErrReplayEvaluationStoreDown
	}
	return s.evaluations.Get(ctx, id)
}

// CompareEvaluation compares a saved evaluation with the original run or with
// another saved evaluation.
// CompareEvaluation 将一条已保存评估与原始运行或另一条已保存评估对比。
func (s *ReplayService) CompareEvaluation(ctx context.Context, evaluationID, againstEvaluationID int64) (contracts.ReplayComparison, error) {
	if s == nil || s.evaluations == nil {
		return contracts.ReplayComparison{}, ErrReplayEvaluationStoreDown
	}
	evaluation, err := s.evaluations.Get(ctx, evaluationID)
	if err != nil {
		return contracts.ReplayComparison{}, err
	}
	out := contracts.ReplayComparison{EvaluationID: evaluationID, DecisionID: evaluation.DecisionID}
	if evaluation.Parameters.RulesetVersion != domain.GroupParticipationVersion {
		evaluation.After = markRetiredEvaluation(evaluation.After)
	}
	if againstEvaluationID > 0 {
		against, err := s.evaluations.Get(ctx, againstEvaluationID)
		if err != nil {
			return contracts.ReplayComparison{}, err
		}
		out.Against = fmt.Sprintf("evaluation:%d", againstEvaluationID)
		if against.Parameters.RulesetVersion != domain.GroupParticipationVersion {
			against.After = markRetiredEvaluation(against.After)
		}
		out.Original, out.Replay = against.After, evaluation.After
		if !notComparable(against.After) && !notComparable(evaluation.After) {
			out.Differences = runDifferences(against.After, evaluation.After)
			out.Changed = changed(against.After, evaluation.After)
		}
		return out, nil
	}
	out.Against = "original"
	record, err := s.records.Get(ctx, evaluation.DecisionID)
	if err != nil {
		return contracts.ReplayComparison{}, err
	}
	original := BuildRunFromRecord(record, contracts.Delivery{})
	out.Original, out.Replay = original, evaluation.After
	if !notComparable(evaluation.After) {
		out.Differences = runDifferences(original, evaluation.After)
		out.Changed = changed(original, evaluation.After)
	}
	return out, nil
}

func markRetiredEvaluation(run contracts.Run) contracts.Run {
	if notComparable(run) {
		return run
	}
	replay := contracts.ReplayInfo{}
	if run.Replay != nil {
		replay = *run.Replay
	}
	replay.Status, replay.ReasonCode = "not_comparable", domain.RetiredIntentPolicy
	run.Replay = &replay
	return run
}

// modelReplayParameters estimates the request count and budget of one model replay.
// modelReplayParameters 估算一次模型回放的请求数与预算。
func (s *ReplayService) modelReplayParameters(ctx context.Context, decisionID int64) (contracts.ReplayParameters, error) {
	if s == nil || s.decider == nil || s.snapshots == nil {
		return contracts.ReplayParameters{}, fmt.Errorf("intent: replay unavailable")
	}
	snapshot, err := s.snapshots.Snapshot(ctx, decisionID)
	if err != nil {
		if errors.Is(err, domain.ErrSnapshotNotFound) {
			return contracts.ReplayParameters{}, ErrSnapshotMissing
		}
		return contracts.ReplayParameters{}, err
	}
	if snapshotMissingField(snapshot.MissingFields, domain.RetiredIntentPolicy) {
		return contracts.ReplayParameters{BackgroundReason: domain.RetiredIntentPolicy, SampleCount: 1}, nil
	}
	if snapshot.Version != domain.SnapshotVersion || snapshotMissingField(snapshot.MissingFields, "classification") {
		return contracts.ReplayParameters{}, ErrSnapshotMissing
	}
	if reason := s.groupReplayReason(ctx, snapshot, true); reason != "" {
		return contracts.ReplayParameters{BackgroundReason: reason, SampleCount: 1}, nil
	}
	runtime := s.decider.runtimeFor(ctx)
	requests := 0
	if snapshot.Input.IntentAsked && s.decider.semantic != nil && snapshot.Input.Policy.ReplyMode != scopedomain.ModeMentionOnly {
		requests = 1
	}
	params := contracts.ReplayParameters{
		Provider: runtime.Provider, Model: runtime.Model,
		PromptID: snapshot.Prompt.ID, PromptVersion: snapshot.Prompt.Version, PromptHash: snapshot.Prompt.Hash,
		RulesetVersion: domain.GroupParticipationVersion, SampleCount: 1, EstimatedExternalRequests: requests,
		TokenEstimate: estimateReplayTokens(snapshot, requests),
	}
	if requests > 0 {
		if route, ok := s.decider.semantic.(interface{ ReplayDestination(context.Context) string }); ok {
			params.DestinationFingerprint = route.ReplayDestination(ctx)
			if params.DestinationFingerprint == "" {
				params.BackgroundReason = "background_destination_unavailable"
			}
		}
		if guard, ok := s.decider.semantic.(interface {
			CheckIntentImageReplay(context.Context, domain.Input) string
		}); ok && !snapshot.Input.GroupParticipation && params.BackgroundReason == "" {
			params.BackgroundReason = guard.CheckIntentImageReplay(ctx, inputForReplay(snapshot))
		}
	}
	if snapshot.Input.GroupParticipation && snapshot.Input.IntentAsked {
		freeze := snapshot.Input.GroupParticipationFreeze
		guard, ok := s.decider.semantic.(interface {
			CheckGroupParticipationReplay(context.Context, domain.Input) string
		})
		switch {
		case !runtime.AIEnabled:
			params.BackgroundReason = "intent_disabled"
		case !ok:
			params.BackgroundReason = "participation_replay_source_unavailable"
		default:
			params.BackgroundReason = guard.CheckGroupParticipationReplay(ctx, inputForReplay(snapshot))
		}
		requests = 1
		if freeze.Review != nil {
			requests++
		}
		params.Provider, params.Model = freeze.First.Protocol, freeze.First.Model
		params.PromptHash = freeze.First.PromptHash
		params.DestinationFingerprint = freeze.First.ModelFingerprint
		params.EstimatedExternalRequests = requests
		params.TokenEstimate = estimateReplayTokens(snapshot, requests)
		raw, _ := json.Marshal(freeze)
		params.BackgroundFingerprint = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	if image := snapshot.Input.IntentImage; image != nil {
		encoded, _ := json.Marshal(image)
		params.BackgroundFingerprint = fmt.Sprintf("%x", sha256.Sum256(append([]byte(params.BackgroundFingerprint), encoded...)))
	}
	params.Budget = contracts.ReplayBudgetPlan{RequestLimit: requests, Destination: params.DestinationFingerprint}
	if s.budgetPlanner != nil {
		params.Budget = s.budgetPlanner(ctx, params)
	}
	if params.Budget.RequestLimit > requests {
		params.Budget.RequestLimit = requests
	}
	if params.BackgroundReason == "" && requests > 0 {
		if params.Budget.RequestLimit == 0 {
			params.BackgroundReason = "semantic_replay_budget_exhausted"
		}
		if snapshot.Input.GroupParticipationFreeze != nil && params.Budget.RequestLimit < requests {
			params.BackgroundReason = "semantic_replay_budget_exhausted"
		}
		if plan := (&replayBudget{plan: params.Budget, destination: params.DestinationFingerprint}); params.BackgroundReason == "" {
			params.BackgroundReason = plan.validationReason()
		}
		if params.BackgroundReason == "" && snapshot.Input.GroupParticipation && params.Budget.AmountLimitMicros != nil &&
			*params.Budget.AmountLimitMicros / *params.Budget.RequestUpperBoundMicros < int64(requests) {
			params.BackgroundReason = "semantic_replay_budget_exhausted"
		}
	}
	return params, nil
}

func (s *ReplayService) consumeConfirmation(ctx context.Context, decisionID int64, token string) (contracts.ReplayParameters, error) {
	if token == "" {
		return contracts.ReplayParameters{}, ErrReplayConfirmationRequired
	}
	s.mu.Lock()
	record, ok := s.confirmations[token]
	if ok {
		delete(s.confirmations, token)
	}
	s.mu.Unlock()
	if !ok || record.decisionID != decisionID {
		return contracts.ReplayParameters{}, ErrReplayConfirmationRequired
	}
	if time.Now().After(record.expiresAt) {
		return contracts.ReplayParameters{}, ErrReplayConfirmationExpired
	}
	params, err := s.modelReplayParameters(ctx, decisionID)
	if err != nil {
		return contracts.ReplayParameters{}, err
	}
	if params.BackgroundReason != "" {
		params.Budget = record.budget
		params.DestinationFingerprint = record.destination
		return params, nil
	}
	if replayFingerprint(decisionID, params) != record.fingerprint {
		return contracts.ReplayParameters{}, ErrReplayConfirmationStale
	}
	return params, nil
}

// notComparableRun renders a replay that cannot be compared.
// notComparableRun 渲染一次无法对比的回放。
func notComparableRun(reason string, snapshot domain.DecisionSnapshot) contracts.Run {
	run := contracts.Run{
		RunID: snapshot.RunID, FlowVersion: snapshot.FlowVersion,
		SnapshotStatus: domain.SnapshotStatusPartial, MissingFields: snapshot.MissingFields,
		Summary: contracts.RunSummary{Decision: "not_comparable", ReasonCode: reason, ReasonText: domain.ReasonText(reason)},
	}
	run.Replay = &contracts.ReplayInfo{Status: "not_comparable", ReasonCode: reason}
	return run
}

func notComparable(run contracts.Run) bool {
	return run.Replay != nil && run.Replay.Status == "not_comparable"
}

// changed compares the decision-level outcome of two runs.
// changed 对比两次运行的决策级结论。
func changed(before, after contracts.Run) bool {
	return before.Summary.Decision != after.Summary.Decision || before.Summary.ReasonCode != after.Summary.ReasonCode
}

// runDifferences lists the comparable field differences between two runs.
// runDifferences 列出两次运行之间可对比的字段差异。
func runDifferences(before, after contracts.Run) []contracts.ReplayDifference {
	out := []contracts.ReplayDifference{}
	if before.Summary.Decision != after.Summary.Decision {
		out = append(out, contracts.ReplayDifference{Field: "decision", Before: before.Summary.Decision, After: after.Summary.Decision})
	}
	if before.Summary.ReasonCode != after.Summary.ReasonCode {
		out = append(out, contracts.ReplayDifference{Field: "reason_code", Before: before.Summary.ReasonCode, After: after.Summary.ReasonCode})
	}
	if fmt.Sprint(before.Scores) != fmt.Sprint(after.Scores) {
		out = append(out, contracts.ReplayDifference{Field: "scores", Before: fmt.Sprint(before.Scores), After: fmt.Sprint(after.Scores)})
	}
	return out
}

// reproductionFrom marks whether a replay fully reproduced the original run.
// reproductionFrom 标记回放是否完全复现原始运行。
func reproductionFrom(run contracts.Run, snapshot domain.DecisionSnapshot) contracts.ReplayReproduction {
	reasons := []string{}
	if run.Replay == nil || run.Replay.Status != "completed" {
		reasons = append(reasons, "replay_not_completed")
	}
	if snapshot.Version != domain.SnapshotVersion || len(snapshot.MissingFields) > 0 {
		reasons = append(reasons, "snapshot_partial")
	}
	return contracts.ReplayReproduction{FullyReproduced: len(reasons) == 0, Reasons: reasons}
}

// estimateReplayTokens gives a deliberately rough token estimate.
// estimateReplayTokens 给出刻意粗略的 token 估算。
func estimateReplayTokens(snapshot domain.DecisionSnapshot, requests int) contracts.ReplayTokenEstimate {
	estimate := contracts.ReplayTokenEstimate{Method: "snapshot-length-heuristic"}
	if requests == 0 {
		return estimate
	}
	raw, _ := json.Marshal(snapshot.Input.Recent)
	input := len(raw)/3 + len(snapshot.Prompt.Hash)
	if freeze := snapshot.Input.GroupParticipationFreeze; freeze != nil {
		input = len(freeze.First.Request) / 3
		if freeze.Review != nil {
			input += len(freeze.Review.Request) / 3
		}
	} else if image := snapshot.Input.IntentImage; image != nil {
		input += len(image.Description) / 3
	}
	output := 128 * requests
	estimate.InputTokens, estimate.OutputTokens, estimate.TotalTokens = input, output, input+output
	return estimate
}

func localReplayCost() contracts.ReplayCost {
	return contracts.ReplayCost{MayIncur: false, Known: true, Text: "本地重算不产生模型费用"}
}

func replayCostForModel(requests int) contracts.ReplayCost {
	if requests == 0 {
		return contracts.ReplayCost{MayIncur: false, Known: true, Text: "本次回放不调用模型"}
	}
	return contracts.ReplayCost{MayIncur: true, Known: false, Text: "费用未知：回放调用按提供方计费"}
}

func replayFingerprint(decisionID int64, params contracts.ReplayParameters) string {
	budget, _ := json.Marshal(params.Budget)
	return fmt.Sprintf("%d|%s|%s|%s|%d|%d|%s|%x", decisionID, params.Provider, params.Model, params.PromptHash, params.PromptVersion,
		params.EstimatedExternalRequests, strings.Join([]string{params.RulesetVersion, params.DestinationFingerprint, params.BackgroundReason, params.BackgroundFingerprint}, ","), sha256.Sum256(budget))
}

// newReplayToken mints a fresh confirmation token.
// newReplayToken 生成新的确认令牌。
func newReplayToken() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return strings.ReplaceAll(time.Now().UTC().Format("20060102150405.000000000"), ".", "")
	}
	return hex.EncodeToString(buf)
}

// promptInfoFromDomain projects the snapshot prompt into the run contract.
// promptInfoFromDomain 把快照 Prompt 投影为运行契约。
func promptInfoFromDomain(prompt domain.Prompt) contracts.PromptInfo {
	finalHash := prompt.FinalHash
	if finalHash == "" {
		finalHash = prompt.Hash
	}
	return contracts.PromptInfo{
		ID: prompt.ID, Kind: prompt.Kind, Name: prompt.Name, Version: prompt.Version,
		Source: prompt.Source, SourceRef: prompt.SourceRef, Hash: prompt.Hash,
		FinalHash: finalHash, RenderedHash: prompt.RenderedHash, Content: domain.PromptContentJSON(prompt),
		TargetType: prompt.TargetType, TargetID: prompt.TargetID, ConversationID: prompt.ConversationID, Layers: prompt.Layers,
	}
}
