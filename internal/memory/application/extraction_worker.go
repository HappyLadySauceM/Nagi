package application

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopecontracts "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	scopedomain "github.com/HappyLadySauceM/Nagi/internal/scope/domain"
)

// ErrExtractionLeaseLost reports that another worker owns or recovered the
// claimed batch, so the late worker must not write candidates.
// ErrExtractionLeaseLost 表示批次已被其他工作器持有或恢复，晚到的工作器不得写入候选。
var ErrExtractionLeaseLost = errors.New("memory: extraction lease lost")

// ExtractionRepository persists extraction jobs and atomically finalizes
// candidates. Implementations must enforce the authorization lock order.
// ExtractionRepository 持久化提取任务并原子落定候选；实现必须遵守授权锁顺序。
type ExtractionRepository interface {
	ListAuthorizedScopes(ctx context.Context, limit int) ([]domain.ExtractionScope, error)
	ListUnregisteredMessages(ctx context.Context, botID int64, conversationID string, authorizationEventID int64, limit int) ([]domain.ExtractionSourceMessage, error)
	CreateExtractionJobs(ctx context.Context, scope domain.ExtractionScope, messages []domain.ExtractionSourceMessage, maxWait time.Duration, schedule ...domain.ExtractionSchedule) (int, error)
	ClaimReadyExtractionBatch(ctx context.Context, options domain.ExtractionClaimOptions) (domain.ExtractionBatch, bool, error)
	ValidateExtractionBatch(ctx context.Context, batch domain.ExtractionBatch) error
	FinalizeExtractionBatch(ctx context.Context, batch domain.ExtractionBatch, candidates []domain.Memory) (domain.FinalizeResult, error)
	FailExtractionBatch(ctx context.Context, batch domain.ExtractionBatch, code string, retryDelays []time.Duration, maxAttempts int) error
	CancelExtractionBatch(ctx context.Context, batch domain.ExtractionBatch, code string) error
	RecoverStaleExtractionJobs(ctx context.Context, maxAttempts int, retryDelays []time.Duration, revision ...int64) error
}

// Extractor turns one bounded batch into candidate proposals.
// Extractor 把一个有界批次转换为候选提议。
type Extractor interface {
	Extract(ctx context.Context, request domain.ExtractionRequest) ([]domain.ExtractionCandidate, error)
}

type learningComparisonRepository interface {
	BatchLearningComparisons(ctx context.Context, scope domain.ExtractionScope, candidates []domain.Memory) ([]*domain.LearningReview, error)
	LearningComparisonFacts(ctx context.Context, scope domain.ExtractionScope, candidate domain.Memory, resume *domain.LearningComparisonCursor, limit int) ([]domain.LearningFact, *domain.LearningComparisonCursor, bool, error)
}

type learningComparer interface {
	CompareLearningBatch(ctx context.Context, scope domain.ExtractionScope, inputs []domain.LearningComparisonInput) ([]*domain.LearningMatch, error)
}

// ExtractionPromptResolver resolves the immutable extraction prompt and its
// snapshot before a model call.
// ExtractionPromptResolver 在模型调用前解析不可变抽取 Prompt 及其快照。
type ExtractionPromptResolver interface {
	Resolve(ctx context.Context, request domain.ExtractionRequest) (domain.ExtractionPrompt, error)
}

// ExtractionPromptSnapshotRepository persists a prompt snapshot on every job
// in one claimed batch before the model call.
// ExtractionPromptSnapshotRepository 在模型调用前把 Prompt 快照写入批次内每个任务。
type ExtractionPromptSnapshotRepository interface {
	PersistExtractionPromptSnapshot(ctx context.Context, batch domain.ExtractionBatch, snapshot domain.PromptSnapshot) error
}

// ExtractionWorkerOptions bounds scanning, coalescing and retry behavior.
// ExtractionWorkerOptions 限定扫描、合批与重试行为。
type ExtractionWorkerOptions struct {
	IndexRecall func(context.Context, func() bool) error
	// Runtime supplies an immutable scheduling snapshot for each claim.
	// Runtime 为每次领取提供一份不可变的调度配置。
	Runtime          func() ExtractionWorkerOptions
	SettingsRevision int64

	// Enabled is checked before scanning, before the model call and before
	// finalization; nil means the worker's construction-time gate is enough.
	// Enabled 在扫描前、模型调用前和终态提交前复核；nil 表示仅依赖构造时的门控。
	Enabled     func() bool
	Concurrency int
	TokenBudget int

	MaxWait      time.Duration
	PollInterval time.Duration
	MaxAttempts  int
	RetryBackoff time.Duration
	RetryDelays  []time.Duration
	Lease        time.Duration
	BotName      func() string
	// PromptResolver freezes the prompt snapshot before the model call. When it
	// is nil the worker fails the claimed batch with prompt_snapshot_unavailable
	// instead of silently falling back to the currently published prompt.
	// PromptResolver 在模型调用前固定 Prompt 快照；为 nil 时批次以
	// prompt_snapshot_unavailable 明确失败，不静默改用当前发布 Prompt。
	PromptResolver ExtractionPromptResolver
	Portrait       PortraitGenerator
}

// ExtractionWorker incrementally scans authorized sessions and processes
// bounded per-conversation extraction batches.
// ExtractionWorker 增量扫描授权会话，并按会话处理有界提取批次。
type ExtractionWorker struct {
	repo       ExtractionRepository
	extractor  Extractor
	authorizer scopecontracts.MemoryAuthorizer
	opts       ExtractionWorkerOptions
	logger     *slog.Logger
}

// NewExtractionWorker validates dependencies and builds the worker.
// NewExtractionWorker 校验依赖并构建工作器。
func NewExtractionWorker(repo ExtractionRepository, extractor Extractor, authorizer scopecontracts.MemoryAuthorizer, opts ExtractionWorkerOptions, logger *slog.Logger) (*ExtractionWorker, error) {
	if repo == nil || extractor == nil || authorizer == nil || logger == nil {
		return nil, fmt.Errorf("memory: extraction worker dependencies required")
	}
	if opts.Enabled == nil {
		opts.Enabled = func() bool { return false }
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = 1
	}
	if opts.MaxWait < 0 {
		opts.MaxWait = 0
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = time.Second
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = 3
	}
	if len(opts.RetryDelays) == 0 {
		if opts.RetryBackoff > 0 {
			opts.RetryDelays = []time.Duration{opts.RetryBackoff}
		} else {
			opts.RetryDelays = []time.Duration{30 * time.Second, 2 * time.Minute}
		}
	}
	if opts.Lease <= 0 {
		opts.Lease = 2 * time.Minute
	}
	if opts.PromptResolver == nil {
		if resolver, ok := extractor.(ExtractionPromptResolver); ok {
			opts.PromptResolver = resolver
		}
	}
	return &ExtractionWorker{repo: repo, extractor: extractor, authorizer: authorizer, opts: opts, logger: logger}, nil
}

// Run scans and processes until the context is cancelled, then waits for
// in-flight batches to settle their terminal state.
// Run 持续扫描与处理直到上下文取消，然后等待在途批次完成终态写入。
func (w *ExtractionWorker) Run(ctx context.Context) error {
	if w.opts.Runtime == nil && !w.enabled() {
		return nil
	}
	var active atomic.Int32
	var wg sync.WaitGroup
	defer wg.Wait()
	if w.opts.IndexRecall != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			enabled := func() bool { return w.runtimeOptions().Enabled() }
			for ctx.Err() == nil {
				if enabled() {
					if err := w.opts.IndexRecall(ctx, enabled); err != nil && ctx.Err() == nil {
						w.logger.Warn("recall index refresh failed", "error_type", fmt.Sprintf("%T", err))
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Minute):
				}
			}
		}()
	}
	var lastPoll time.Duration
	var nextSweep time.Time
	var nextPreferenceReview time.Time
	for ctx.Err() == nil {
		opts := w.runtimeOptions()
		if !opts.Enabled() {
			nextSweep = time.Time{}
		} else if time.Now().After(nextSweep) || opts.PollInterval != lastPoll {
			lastPoll = opts.PollInterval
			nextSweep = time.Now().Add(lastPoll)
			if err := w.repo.RecoverStaleExtractionJobs(ctx, opts.MaxAttempts, opts.RetryDelays, opts.SettingsRevision); err != nil {
				w.logger.Warn("recover stale memory extraction jobs failed", "error", err)
			}
			if err := w.Sweep(ctx); err != nil {
				w.logger.Warn("memory extraction sweep failed", "error", err)
			}
			for claimed := 0; ctx.Err() == nil; claimed++ {
				claimOpts := w.runtimeOptions()
				if !claimOpts.Enabled() || claimed >= claimOpts.Concurrency || int(active.Load()) >= claimOpts.Concurrency {
					break
				}
				opts := domain.ExtractionClaimOptions{
					BotName:     w.botName(),
					TokenBudget: claimOpts.TokenBudget, Lease: claimOpts.Lease,
					SettingsRevision: claimOpts.SettingsRevision, MaxAttempts: claimOpts.MaxAttempts,
				}
				if claimOpts.PromptResolver != nil {
					opts.ResolvePrompt = claimOpts.PromptResolver.Resolve
				}
				batch, found, err := w.repo.ClaimReadyExtractionBatch(ctx, opts)
				if err != nil {
					w.logger.Warn("claim memory extraction batch failed", "error", err)
					break
				}
				if !found {
					if active.Load() == 0 && time.Now().After(nextPreferenceReview) {
						nextPreferenceReview = time.Now().Add(time.Minute)
						active.Add(1)
						wg.Add(1)
						go func(revision int64) {
							defer wg.Done()
							defer active.Add(-1)
							if err := w.reviewSharedPreference(ctx, revision); err != nil && ctx.Err() == nil && !errors.Is(err, ErrExtractionLeaseLost) {
								w.logger.Warn("review shared preference failed")
							}
						}(claimOpts.SettingsRevision)
					}
					break
				}
				active.Add(1)
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer active.Add(-1)
					defer func() {
						if recovered := recover(); recovered != nil {
							w.logger.Error("memory extraction worker panic", "panic", recovered)
						}
					}()
					worker := *w
					worker.opts = claimOpts
					worker.processBatch(ctx, batch)
				}()
			}
		}
		delay := opts.PollInterval
		if opts.Enabled() {
			delay = max(time.Until(nextSweep), time.Millisecond)
		}
		if w.opts.Runtime != nil {
			delay = min(delay, 250*time.Millisecond)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return nil
}

func (w *ExtractionWorker) runtimeOptions() ExtractionWorkerOptions {
	if w.opts.Runtime == nil {
		return w.opts
	}
	current := w.opts.Runtime()
	current.PromptResolver = w.opts.PromptResolver
	current.Portrait = w.opts.Portrait
	return current
}

// Sweep creates jobs for currently authorized, not-yet-registered messages.
// Sweep 为当前已授权且尚未登记任务的入站消息创建提取任务。
func (w *ExtractionWorker) Sweep(ctx context.Context) error {
	if !w.runtimeOptions().Enabled() {
		return nil
	}
	scopes, err := w.repo.ListAuthorizedScopes(ctx, 100)
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		opts := w.runtimeOptions()
		if !opts.Enabled() {
			break
		}
		messages, err := w.repo.ListUnregisteredMessages(ctx, scope.BotID, scope.ConversationID, scope.AuthorizationEventID, 1000)
		if err != nil {
			return err
		}
		if len(messages) == 0 || !w.runtimeOptions().Enabled() {
			continue
		}
		schedule := domain.ExtractionSchedule{Revision: opts.SettingsRevision}
		if opts.PromptResolver != nil {
			schedule.Prompt, err = opts.PromptResolver.Resolve(ctx, domain.ExtractionRequest{Scope: scope, BotName: w.botName()})
			if err != nil {
				return err
			}
		}
		created, err := w.repo.CreateExtractionJobs(ctx, scope, messages, opts.MaxWait, schedule)
		if err != nil {
			return err
		}
		if created > 0 {
			w.logger.Info("memory extraction jobs created", "bot_id", scope.BotID, "conversation_id", scope.ConversationID, "count", created)
		}
	}
	return nil
}

func (w *ExtractionWorker) processBatch(ctx context.Context, batch domain.ExtractionBatch) {
	if !w.enabled() {
		_ = w.repo.CancelExtractionBatch(ctx, batch, "disabled")
		return
	}
	if len(batch.Jobs) == 0 || len(batch.Messages) == 0 {
		_ = w.repo.CancelExtractionBatch(ctx, batch, "empty_batch")
		return
	}
	current, err := w.authorizer.ResolveMemoryAuthorization(ctx, batch.Scope.BotID, scopedomain.ScopeType(batch.Scope.ScopeType), batch.Scope.ScopeID)
	if err != nil {
		w.failBatch(ctx, batch, "authorization_lookup_failed", err)
		return
	}
	if !current.Authorized || current.EventID != batch.Scope.AuthorizationEventID {
		_ = w.repo.CancelExtractionBatch(ctx, batch, "authorization_changed")
		return
	}
	if !w.enabled() {
		_ = w.repo.CancelExtractionBatch(ctx, batch, "disabled")
		return
	}
	if w.opts.PromptResolver == nil {
		w.failBatch(ctx, batch, "prompt_snapshot_unavailable", fmt.Errorf("memory extraction: prompt resolver unavailable"))
		return
	}
	batch.Analysis = &domain.TopicAnalysis{}
	request := domain.ExtractionRequest{OutputTokens: batch.OutputTokens, TokenBudget: batch.TokenBudget, SocialOnly: batch.Jobs[0].SocialOnly, Analysis: batch.Analysis, Scope: batch.Scope, Messages: batch.Messages, BotName: w.botName(), PromptSnapshot: batch.PromptSnapshot}
	var resolved domain.ExtractionPrompt
	if batch.Prompt != nil {
		resolved = *batch.Prompt
	} else {
		resolved, err = w.opts.PromptResolver.Resolve(ctx, request)
	}
	if err != nil {
		w.failBatch(ctx, batch, "prompt_snapshot_failed", err)
		return
	}
	if batch.PromptSnapshot == nil {
		repo, ok := w.repo.(ExtractionPromptSnapshotRepository)
		if !ok {
			w.failBatch(ctx, batch, "prompt_snapshot_unavailable", fmt.Errorf("memory extraction: prompt snapshot repository unavailable"))
			return
		}
		if err := repo.PersistExtractionPromptSnapshot(ctx, batch, resolved.Snapshot); err != nil {
			w.failBatch(ctx, batch, "prompt_snapshot_failed", err)
			return
		}
	}
	request.Prompt = &resolved
	request.RefreshSources = func(callCtx context.Context) error { return w.repo.ValidateExtractionBatch(callCtx, batch) }
	if err := request.RefreshSources(ctx); err != nil {
		switch {
		case errors.Is(err, ErrExtractionAuthorizationChanged):
			_ = w.repo.CancelExtractionBatch(ctx, batch, "authorization_changed")
		case errors.Is(err, ErrExtractionSourceMissing):
			_ = w.repo.CancelExtractionBatch(ctx, batch, "source_missing")
		case errors.Is(err, ErrExtractionLeaseLost):
			w.logger.Warn("memory extraction lost lease before model call", "conversation_id", batch.Scope.ConversationID)
		default:
			w.failBatch(ctx, batch, "source_validation_failed", err)
		}
		return
	}
	extractContext := ctx
	if !batch.LeaseExpiresAt.IsZero() {
		var cancel context.CancelFunc
		extractContext, cancel = context.WithDeadline(ctx, batch.LeaseExpiresAt.Add(-min(10*time.Second, time.Until(batch.LeaseExpiresAt)/10)))
		defer cancel()
	}
	candidates, err := w.extractor.Extract(extractContext, request)
	if err != nil {
		switch {
		case errors.Is(err, ErrExtractionAuthorizationChanged):
			_ = w.repo.CancelExtractionBatch(ctx, batch, "authorization_changed")
			return
		case errors.Is(err, ErrExtractionSourceMissing):
			_ = w.repo.CancelExtractionBatch(ctx, batch, "source_missing")
			return
		case errors.Is(err, ErrExtractionLeaseLost):
			w.logger.Warn("memory extraction lost lease before attribution call", "conversation_id", batch.Scope.ConversationID)
			return
		}
		code := "extractor_failed"
		var responseFailure domain.ExtractionFailure
		if errors.As(err, &responseFailure) {
			code = string(responseFailure)
		}
		w.failBatch(ctx, batch, code, err)
		return
	}
	if !w.enabled() {
		_ = w.repo.CancelExtractionBatch(ctx, batch, "disabled")
		return
	}
	if len(batch.Jobs) > 0 && batch.Jobs[0].SocialOnly {
		candidates = nil
		batch.Analysis.Signals = slices.DeleteFunc(batch.Analysis.Signals, func(s domain.Signal) bool { return s.Action != "observe" && s.Action != "episode" })
	}
	memories, err := w.materializeCandidates(batch, candidates)
	if err != nil {
		w.failBatch(ctx, batch, "invalid_candidate", err)
		return
	}
	snapshot := resolved.Snapshot
	if err := w.compareLearningBatched(extractContext, batch, memories, &snapshot); err != nil {
		code := "learning_comparison_failed"
		if errors.Is(err, ErrExtractionAuthorizationChanged) {
			_ = w.repo.CancelExtractionBatch(ctx, batch, "authorization_changed")
			return
		}
		if errors.Is(err, domain.ErrLearningComparisonIncomplete) {
			code = "learning_comparison_incomplete"
			batch.PromptSnapshot = &snapshot
		}
		w.failBatch(ctx, batch, code, err)
		return
	}
	result, err := w.repo.FinalizeExtractionBatch(ctx, batch, memories)
	if err != nil {
		switch {
		case errors.Is(err, ErrExtractionAuthorizationChanged):
			_ = w.repo.CancelExtractionBatch(ctx, batch, "authorization_changed")
		case errors.Is(err, ErrExtractionSourceMissing):
			_ = w.repo.CancelExtractionBatch(ctx, batch, "source_missing")
		case errors.Is(err, ErrExtractionLeaseLost):
			w.logger.Warn("memory extraction finalize lost lease", "conversation_id", batch.Scope.ConversationID)
		default:
			w.failBatch(ctx, batch, "finalize_failed", err)
		}
		return
	}
	w.logger.Info("memory extraction batch completed",
		"bot_id", batch.Scope.BotID,
		"conversation_id", batch.Scope.ConversationID,
		"jobs", len(batch.Jobs),
		"created", result.Created,
		"duplicates", result.Duplicates,
		"suppressed", result.Suppressed)
	if len(result.LearnedIndices) > 0 {
		w.refreshPortraits(ctx, batch.Scope, memories, result.LearnedIndices)
	}
}

func (w *ExtractionWorker) compareLearningBatched(ctx context.Context, batch domain.ExtractionBatch, memories []domain.Memory, snapshot *domain.PromptSnapshot) error {
	repo, hasRepository := w.repo.(learningComparisonRepository)
	comparer, hasComparer := w.extractor.(learningComparer)
	if !hasRepository || !hasComparer {
		return nil
	}
	if err := w.checkLearningAuthorization(ctx, batch.Scope); err != nil {
		return err
	}
	reviews, err := repo.BatchLearningComparisons(ctx, batch.Scope, memories)
	if err != nil {
		return err
	}
	var saved map[string]domain.LearningComparisonProgress
	if batch.PromptSnapshot != nil {
		saved = batch.PromptSnapshot.LearningCompareResume
	}
	type candidateInput struct {
		domain.Memory
		Proposal       *domain.LearningProposal
		Verified       bool
		PreviousQuoted bool
	}
	input := make([]candidateInput, len(memories))
	for index, candidate := range memories {
		input[index] = candidateInput{Memory: candidate, Proposal: candidate.Learning}
		if proposal := candidate.Learning; proposal != nil {
			input[index].Verified = proposal.Verified
			input[index].PreviousQuoted = proposal.PreviousQuoted
		}
	}
	comparisonInput, err := json.Marshal(struct {
		Auth       int64
		Prompt     string
		Messages   []domain.ExtractionSourceMessage
		Candidates []candidateInput
	}{Auth: batch.Scope.AuthorizationEventID, Prompt: snapshot.RenderedHash, Messages: batch.Messages, Candidates: input})
	if err != nil {
		return err
	}
	inputHash := sha256.Sum256(comparisonInput)
	for index := range memories {
		memories[index].LearningReview = reviews[index]
	}
	type subject struct {
		kind     domain.SubjectType
		id       string
		evidence domain.EvidenceKind
	}
	groups := make(map[subject][]*learningComparisonScan)
	for index := range memories {
		item := &memories[index]
		if item.LearningReview == nil {
			continue
		}
		key := fmt.Sprintf("%x:%d", inputHash, index)
		scan := newLearningComparisonScan(item, memories[:index], key, saved[key])
		group := subject{kind: item.SubjectType, id: item.SubjectID, evidence: item.Learning.Kind}
		groups[group] = append(groups[group], scan)
	}
	snapshot.LearningCompareResume = make(map[string]domain.LearningComparisonProgress)
	incomplete := false
	for _, group := range groups {
		if err := w.scanLearningGroup(ctx, repo, comparer, batch.Scope, group); err != nil {
			return err
		}
		for _, scan := range group {
			progress := scan.progress()
			snapshot.LearningCompareResume[scan.key] = progress
			incomplete = incomplete || !progress.Done
		}
	}
	if incomplete {
		return domain.ErrLearningComparisonIncomplete
	}
	return nil
}

func (w *ExtractionWorker) checkLearningAuthorization(ctx context.Context, scope domain.ExtractionScope) error {
	current, err := w.authorizer.ResolveMemoryAuthorization(ctx, scope.BotID, scopedomain.ScopeType(scope.ScopeType), scope.ScopeID)
	if err != nil {
		return err
	}
	if !current.Authorized || current.EventID != scope.AuthorizationEventID {
		return ErrExtractionAuthorizationChanged
	}
	return nil
}

type learningComparisonScan struct {
	item    *domain.Memory
	key     string
	pending []domain.LearningFact
	scanned int
	done    bool
}

func newLearningComparisonScan(item *domain.Memory, preceding []domain.Memory, key string, saved domain.LearningComparisonProgress) *learningComparisonScan {
	scan := &learningComparisonScan{item: item, key: key}
	review := item.LearningReview
	if saved.HistoryRevision == review.HistoryRevision {
		review.ResumeAt = saved.Cursor
		if saved.Done {
			scan.done, review.Incomplete = true, false
			if match := saved.Match; match != nil {
				review.Match = &domain.LearningMatch{Relation: match.Relation, MoreSpecific: match.MoreSpecific,
					Fact: domain.LearningFact{ID: match.MemoryID, Revision: match.Revision, BatchItem: match.BatchItem}}
			}
			return scan
		}
	}
	if review.ResumeAt == nil {
		for index, other := range preceding {
			if item.ComparableBatchLearning(other) {
				fact := other.LearningFact()
				fact.BatchItem = index + 1
				scan.pending = append(scan.pending, fact)
			}
		}
	}
	return scan
}

func (scan *learningComparisonScan) next(ctx context.Context, repo learningComparisonRepository, scope domain.ExtractionScope) ([]domain.LearningFact, error) {
	if scan.done {
		return nil, nil
	}
	const fetchPage = 32
	const scanBudget = 128
	const modelPage = 12
	review := scan.item.LearningReview
	if len(scan.pending) == 0 && !review.Exact && review.Incomplete && scan.scanned < scanBudget {
		facts, next, more, err := repo.LearningComparisonFacts(ctx, scope, *scan.item, review.ResumeAt, min(fetchPage, scanBudget-scan.scanned))
		if err != nil {
			return nil, err
		}
		scan.pending = facts
		scan.scanned += len(facts)
		review.ResumeAt, review.Incomplete = next, more
	}
	if len(scan.pending) == 0 {
		scan.done = true
		return nil, nil
	}
	end := min(modelPage, len(scan.pending))
	facts := scan.pending[:end]
	scan.pending = scan.pending[end:]
	return facts, nil
}

func (scan *learningComparisonScan) progress() domain.LearningComparisonProgress {
	review := scan.item.LearningReview
	out := domain.LearningComparisonProgress{HistoryRevision: review.HistoryRevision, Cursor: review.ResumeAt, Done: !review.Incomplete}
	if match := review.Match; match != nil {
		out.Match = &domain.LearningComparisonDecision{Relation: match.Relation,
			MoreSpecific: match.MoreSpecific, MemoryID: match.Fact.ID, Revision: match.Fact.Revision, BatchItem: match.Fact.BatchItem}
	}
	return out
}

func (w *ExtractionWorker) scanLearningGroup(ctx context.Context, repo learningComparisonRepository, comparer learningComparer, scope domain.ExtractionScope, scans []*learningComparisonScan) error {
	const candidatesPerCall = 4
	for {
		var selected []*learningComparisonScan
		var inputs []domain.LearningComparisonInput
		for _, scan := range scans {
			facts, err := scan.next(ctx, repo, scope)
			if err != nil {
				return err
			}
			if len(facts) > 0 {
				inputs = append(inputs, domain.LearningComparisonInput{New: scan.item.LearningFact(), Existing: facts})
				selected = append(selected, scan)
			}
			if len(inputs) == candidatesPerCall {
				break
			}
		}
		if len(inputs) == 0 {
			return nil
		}
		if err := w.checkLearningAuthorization(ctx, scope); err != nil {
			return err
		}
		matches, err := comparer.CompareLearningBatch(ctx, scope, inputs)
		if err != nil {
			return err
		}
		if len(matches) != len(inputs) {
			return fmt.Errorf("memory learning: %d results for %d comparisons", len(matches), len(inputs))
		}
		for index, match := range matches {
			scan := selected[index]
			if match != nil && extractionLearningMatch(scan.item.Learning.Action, match.Relation) {
				scan.item.LearningReview.Match = match
				scan.item.LearningReview.Incomplete, scan.done = false, true
			}
		}
	}
}

func extractionLearningMatch(action string, relation domain.LearningRelation) bool {
	switch relation {
	case domain.LearningSame, domain.LearningRefinement:
		return action == "remember"
	case domain.LearningConflict:
		return action == "remember" || action == "correct"
	case domain.LearningChange:
		return action == "correct"
	default:
		return false
	}
}

func (w *ExtractionWorker) failBatch(ctx context.Context, batch domain.ExtractionBatch, code string, cause error) {
	w.logger.Warn("memory extraction batch failed", "conversation_id", batch.Scope.ConversationID, "code", code, "error", cause)
	if err := w.repo.FailExtractionBatch(ctx, batch, code, w.opts.RetryDelays, w.opts.MaxAttempts); err != nil {
		w.logger.Warn("record memory extraction failure failed", "conversation_id", batch.Scope.ConversationID, "error", err)
	}
}

// materializeCandidates validates the model-supplied subject and source before
// building candidate memories. Any candidate that cannot be bound to one exact
// batch source rejects the whole batch instead of being silently dropped.
// materializeCandidates 在校验模型给出的主体与来源后才构造候选记忆；任一候选
// 无法绑定到本批确切来源时整批拒绝，不会静默丢弃。
func (w *ExtractionWorker) materializeCandidates(batch domain.ExtractionBatch, candidates []domain.ExtractionCandidate) ([]domain.Memory, error) {
	sources := make(map[int64]domain.ExtractionSourceMessage, len(batch.Messages))
	for _, message := range batch.Messages {
		sources[message.ID] = message
	}
	visibility := domain.VisibilityGroup
	if batch.Scope.ScopeType == "private" {
		visibility = domain.VisibilityPrivateUser
	}
	ownerKey := strconv.FormatInt(batch.Scope.ScopeID, 10)
	out := make([]domain.Memory, 0, len(candidates))
	for index, candidate := range candidates {
		source, ok := sources[candidate.SourceMessageID]
		if !ok {
			return nil, fmt.Errorf("candidate %d source_message_id %d is outside the batch", index, candidate.SourceMessageID)
		}
		if source.BotID != batch.Scope.BotID || source.ConversationID != batch.Scope.ConversationID || source.AuthorizationEventID != batch.Scope.AuthorizationEventID {
			return nil, fmt.Errorf("candidate %d source provenance does not match the batch", index)
		}
		content := strings.TrimSpace(candidate.Content)
		if content == "" {
			return nil, fmt.Errorf("candidate %d content is empty", index)
		}
		if candidate.Confidence < 0 || candidate.Confidence > 1 {
			return nil, fmt.Errorf("candidate %d confidence is outside [0,1]", index)
		}
		subjectType := domain.SubjectUnknown
		subjectID := ""
		reviewReason := normalizeReviewReason(candidate.ReviewReason)
		switch strings.ToLower(strings.TrimSpace(candidate.Subject)) {
		case "sender", "user":
			subjectType = domain.SubjectUser
			subjectID = strconv.FormatInt(source.SenderID, 10)
		case "group":
			if batch.Scope.ScopeType != "group" {
				return nil, fmt.Errorf("candidate %d group subject is invalid in a private scope", index)
			}
			subjectType = domain.SubjectGroup
			subjectID = strconv.FormatInt(batch.Scope.ScopeID, 10)
		case "relationship":
			subjectType = domain.SubjectRelationship
			subjectID = fmt.Sprintf("%d:%d", batch.Scope.BotID, source.SenderID)
		case "agent":
			subjectType = domain.SubjectAgent
			subjectID = strconv.FormatInt(batch.Scope.BotID, 10)
		case "unknown", "":
			subjectType = domain.SubjectUnknown
			subjectID = domain.ExtractionUnknownSubjectID(source.ID, source.SenderID)
			if reviewReason == "" {
				reviewReason = "subject_unknown"
			}
		default:
			return nil, fmt.Errorf("candidate %d has an invalid subject", index)
		}
		if subjectType == domain.SubjectUnknown && reviewReason == "" {
			reviewReason = "subject_unknown"
		}
		out = append(out, domain.Memory{
			BotID:           batch.Scope.BotID,
			Visibility:      visibility,
			OwnerKey:        ownerKey,
			Content:         content,
			SourceMessageID: source.ID,
			SourceSenderID:  source.SenderID,
			Source:          fmt.Sprintf("message:%d", source.ID),
			Origin:          domain.OriginExtraction,
			SubjectType:     subjectType,
			SubjectID:       subjectID,
			ReviewReason:    reviewReason,
			Learning:        candidate.Learning,
			Confidence:      candidate.Confidence,
			Status:          domain.StatusCandidate,
		})
	}
	return out, nil
}

func (w *ExtractionWorker) enabled() bool {
	return w.opts.Enabled == nil || w.opts.Enabled()
}

func (w *ExtractionWorker) botName() string {
	if w.opts.BotName == nil {
		return ""
	}
	return w.opts.BotName()
}

func normalizeReviewReason(value string) string {
	switch strings.TrimSpace(value) {
	case "subject_unknown", "subject_unresolved", "evidence_insufficient", "low_confidence":
		return strings.TrimSpace(value)
	default:
		return ""
	}
}
