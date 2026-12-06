package application

import (
	"context"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
)

type maintenanceConsoleRepository interface {
	ListMaintenanceJobs(context.Context, int64, string, int, int) ([]contracts.MaintenanceJob, int, error)
	RetryMaintenanceJob(context.Context, int64, string) (bool, error)
	ListMemoryEvents(context.Context, int64, string, int, int) ([]contracts.MemoryEvent, int, bool, error)
}

func (s *Service) ListMaintenanceJobs(ctx context.Context, botID int64, status string, page, limit int) ([]contracts.MaintenanceJob, int, error) {
	repo, ok := s.repo.(maintenanceConsoleRepository)
	if !ok {
		return nil, 0, ErrMemoryNotFound
	}
	return repo.ListMaintenanceJobs(ctx, botID, status, page, limit)
}

func (s *Service) RetryMaintenanceJob(ctx context.Context, botID int64, id string) (bool, error) {
	repo, ok := s.repo.(maintenanceConsoleRepository)
	if !ok {
		return false, ErrMemoryNotFound
	}
	return repo.RetryMaintenanceJob(ctx, botID, id)
}

func (s *Service) ListMemoryEvents(ctx context.Context, botID int64, id string, page, limit int) ([]contracts.MemoryEvent, int, bool, error) {
	repo, ok := s.repo.(maintenanceConsoleRepository)
	if !ok {
		return nil, 0, false, ErrMemoryNotFound
	}
	return repo.ListMemoryEvents(ctx, botID, id, page, limit)
}
