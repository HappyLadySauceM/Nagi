package application

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

type MaintenanceRepository interface {
	PurgeMemoryArchives(ctx context.Context) error
	ClaimMemoryMaintenance(ctx context.Context) (domain.MaintenanceBatch, error)
	FinishMemoryMaintenance(ctx context.Context, batch domain.MaintenanceBatch, decisions []domain.ArchiveDecision, succeeded bool) error
}

type MaintenanceModel interface {
	AssessMemories(ctx context.Context, batch domain.MaintenanceBatch) ([]domain.ArchiveDecision, error)
}

type MaintenanceWorker struct {
	repo  MaintenanceRepository
	model MaintenanceModel
	log   *slog.Logger
}

func NewMaintenanceWorker(repo MaintenanceRepository, model MaintenanceModel, log *slog.Logger) *MaintenanceWorker {
	return &MaintenanceWorker{repo: repo, model: model, log: log}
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
		if err := w.RunOnce(ctx); err != nil && ctx.Err() == nil {
			w.log.Warn("memory maintenance pass failed")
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
	batch, err := w.repo.ClaimMemoryMaintenance(ctx)
	if err != nil || batch.Claim == "" {
		return err
	}
	if len(batch.Items) == 0 {
		return w.repo.FinishMemoryMaintenance(ctx, batch, nil, true)
	}
	modelCtx, cancel := context.WithTimeout(ctx, time.Minute)
	decisions, err := w.model.AssessMemories(modelCtx, batch)
	cancel()
	if err == nil {
		err = validateArchiveDecisions(batch, decisions)
	}
	if finishErr := w.repo.FinishMemoryMaintenance(ctx, batch, decisions, err == nil); finishErr != nil {
		return finishErr
	}
	return err
}

func validateArchiveDecisions(batch domain.MaintenanceBatch, decisions []domain.ArchiveDecision) error {
	candidates := make(map[string]bool, len(batch.Items))
	for _, item := range batch.Items {
		candidates[item.ID] = true
	}
	for _, decision := range decisions {
		if !decision.Reason.ModelValid() || !candidates[decision.ID] {
			return fmt.Errorf("memory maintenance: invalid archive decision")
		}
		delete(candidates, decision.ID)
	}
	return nil
}
