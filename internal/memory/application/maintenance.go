package application

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

type MaintenanceRepository interface {
	PurgeMemoryArchives(ctx context.Context) error
	ClaimMemoryMaintenance(ctx context.Context) (domain.MaintenanceBatch, error)
	FinishMemoryMaintenance(ctx context.Context, batch domain.MaintenanceBatch, decisions []domain.MaintenanceDecision, code string) error
}

type MaintenanceModel interface {
	AssessMemories(ctx context.Context, batch domain.MaintenanceBatch) ([]domain.MaintenanceDecision, error)
}

type MaintenanceWorker struct {
	repo        MaintenanceRepository
	model       MaintenanceModel
	log         *slog.Logger
	concurrency int
}

func NewMaintenanceWorker(repo MaintenanceRepository, model MaintenanceModel, log *slog.Logger, concurrency int) *MaintenanceWorker {
	return &MaintenanceWorker{repo: repo, model: model, log: log, concurrency: concurrency}
}

// Run starts a cancellable, single-model-call maintenance loop.
// Run 启动可取消的维护循环，每次仅调用一个模型请求。
func (w *MaintenanceWorker) Run(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		if err := w.repo.PurgeMemoryArchives(ctx); err != nil {
			if ctx.Err() == nil {
				w.log.Warn("memory maintenance purge failed")
			}
		} else {
			var workers sync.WaitGroup
			for range w.concurrency {
				workers.Go(func() {
					if err := w.runClaim(ctx); err != nil && ctx.Err() == nil {
						w.log.Warn("memory maintenance pass failed")
					}
				})
			}
			workers.Wait()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *MaintenanceWorker) RunOnce(ctx context.Context) error {
	if err := w.repo.PurgeMemoryArchives(ctx); err != nil {
		return err
	}
	return w.runClaim(ctx)
}

func (w *MaintenanceWorker) runClaim(ctx context.Context) error {
	batch, err := w.repo.ClaimMemoryMaintenance(ctx)
	if err != nil || batch.Claim == "" {
		return err
	}
	if len(batch.Items) == 0 {
		return w.repo.FinishMemoryMaintenance(ctx, batch, nil, "")
	}
	modelCtx, cancel := context.WithTimeout(ctx, time.Minute)
	decisions, err := w.model.AssessMemories(modelCtx, batch)
	cancel()
	code := ""
	if err != nil {
		code = "model_failed"
	} else if err = validateMaintenanceDecisions(batch, decisions); err != nil {
		code = "invalid_decision"
	}
	if finishErr := w.repo.FinishMemoryMaintenance(ctx, batch, decisions, code); finishErr != nil {
		return finishErr
	}
	return err
}

func validateMaintenanceDecisions(batch domain.MaintenanceBatch, decisions []domain.MaintenanceDecision) error {
	items := make(map[string]domain.MaintenanceItem, len(batch.Items))
	for _, item := range batch.Items {
		items[item.ID] = item
	}
	operations := make(map[string]domain.DreamOperation, len(decisions))
	for _, decision := range decisions {
		_, found := items[decision.ID]
		_, duplicate := operations[decision.ID]
		if !found || duplicate {
			return fmt.Errorf("memory maintenance: duplicate or unknown item")
		}
		operations[decision.ID] = decision.Operation
	}
	for _, decision := range decisions {
		item := items[decision.ID]
		switch decision.Operation {
		case domain.DreamKeep:
			if decision.Content == "" && decision.TargetID == "" && decision.Reason == "" {
				continue
			}
		case domain.DreamArchive, domain.DreamForget:
			if decision.TargetID == "" && decision.Content == "" &&
				(decision.Reason == domain.ArchiveLowValue || decision.Reason == domain.ArchiveExpired || decision.Reason == domain.ArchiveDuplicate) &&
				(decision.Operation != domain.DreamForget || forgettable(item, decision.Reason, time.Now())) {
				continue
			}
		case domain.DreamCompress:
			content := strings.TrimSpace(decision.Content)
			if item.Compressible && decision.TargetID == "" && decision.Reason == "" && isExtractiveCompression(item.Content, content) {
				continue
			}
		case domain.DreamUpdate, domain.DreamMerge:
			target, exists := items[decision.TargetID]
			targetOperation := operations[decision.TargetID]
			if exists && decision.TargetID != decision.ID && (targetOperation == "" || targetOperation == domain.DreamKeep) &&
				item.SubjectType == target.SubjectType && item.SubjectID != "" && item.SubjectID == target.SubjectID &&
				item.EvidenceKind == target.EvidenceKind && item.Profile == target.Profile &&
				target.State == string(domain.StatusActive) && decision.Content == "" && decision.Reason == "" &&
				(decision.Operation == domain.DreamMerge && (item.State == string(domain.StatusActive) || item.State == string(domain.StatusCandidate)) ||
					decision.Operation == domain.DreamUpdate && item.SubjectType != domain.SubjectUser &&
						item.SubjectType != domain.SubjectRelationship && item.Category == target.Category && target.UpdatedAt.After(item.UpdatedAt)) {
				continue
			}
		}
		return fmt.Errorf("memory maintenance: invalid decision")
	}
	return nil
}

func forgettable(item domain.MaintenanceItem, reason domain.ArchiveReason, now time.Time) bool {
	switch reason {
	case domain.ArchiveExpired:
		return !item.ExpiresAt.IsZero() && !item.ExpiresAt.After(now)
	case domain.ArchiveLowValue:
		return !item.UpdatedAt.IsZero() && now.Sub(item.UpdatedAt) >= 30*24*time.Hour &&
			item.Evidence <= 1 && item.UseCount == 0 && item.EvidenceKind != domain.EvidenceSelfReport
	default:
		return false
	}
}

func (s *Service) NoteMemoryRead(id string) {
	if usage, ok := s.repo.(interface{ NoteMemoryRead(string) }); ok {
		usage.NoteMemoryRead(id)
	}
}

func (s *Service) NoteEffectiveMemoryUse(id string) {
	if usage, ok := s.repo.(interface{ NoteEffectiveMemoryUse(string) }); ok {
		usage.NoteEffectiveMemoryUse(id)
	}
}

func isExtractiveCompression(original, content string) bool {
	original = strings.TrimSpace(original)
	if content == "" || content == original {
		return false
	}
	before, after, found := strings.Cut(original, content)
	if !found {
		return false
	}
	before, after = strings.TrimSpace(before), strings.TrimSpace(after)
	first, _ := utf8.DecodeRuneInString(after)
	last, _ := utf8.DecodeLastRuneInString(before)
	const clauseEnd = "，。；：！？,.!?;:"
	return (before == "" || strings.ContainsRune(clauseEnd, last)) && (after == "" || strings.ContainsRune(clauseEnd, first))
}
