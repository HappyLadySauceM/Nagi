package application

import (
	"context"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

type profileConsoleRepository interface {
	ListProfiles(context.Context, domain.ProfileConsoleQuery) (domain.ProfileConsolePage[domain.ProfileConsoleRecord], error)
	ProfileDetail(context.Context, domain.ProfileConsoleQuery) (domain.ProfileConsoleDetail, error)
	GroupMemoryLifecycle(context.Context, int64, int64, string, time.Time, domain.MemoryAction) error
	ProfileLifecycle(context.Context, int64, int64, string, int64, string, time.Time, domain.MemoryAction) error
}

func (s *Service) ListProfiles(ctx context.Context, query domain.ProfileConsoleQuery) (domain.ProfileConsolePage[domain.ProfileConsoleRecord], error) {
	repo, ok := s.repo.(profileConsoleRepository)
	if !ok {
		return domain.ProfileConsolePage[domain.ProfileConsoleRecord]{}, domain.ErrProfileConsoleUnavailable
	}
	return repo.ListProfiles(ctx, query)
}

func (s *Service) ProfileDetail(ctx context.Context, query domain.ProfileConsoleQuery) (domain.ProfileConsoleDetail, error) {
	repo, ok := s.repo.(profileConsoleRepository)
	if !ok {
		return domain.ProfileConsoleDetail{}, domain.ErrProfileConsoleUnavailable
	}
	return repo.ProfileDetail(ctx, query)
}

func (s *Service) ChangeProfileEntry(ctx context.Context, change domain.ProfileConsoleChange) error {
	repo, ok := s.repo.(profileConsoleRepository)
	if !ok {
		return domain.ErrProfileConsoleUnavailable
	}
	if change.Action == domain.MemoryDisableSharing {
		repo, ok := s.repo.(interface {
			DisableSharedPreference(context.Context, domain.ProfileConsoleChange) error
		})
		if !ok || change.Kind != "personal" || change.SourceKind != "group" {
			return domain.ErrProfileConsoleUnavailable
		}
		return repo.DisableSharedPreference(ctx, change)
	}
	if change.Kind == "group" {
		return repo.GroupMemoryLifecycle(ctx, change.BotID, change.ProfileID, change.EntryID, change.ExpectedUpdatedAt, change.Action)
	}
	return repo.ProfileLifecycle(ctx, change.BotID, change.ProfileID, change.SourceKind, change.SourceID,
		change.EntryID, change.ExpectedUpdatedAt, change.Action)
}

type profileEntryWriter interface {
	WriteProfileEntry(context.Context, domain.ProfileEntryWrite) (string, error)
}

// WriteProfileEntry saves an entry through the profile management port.
// WriteProfileEntry 通过档案管理端口保存条目。
func (s *Service) WriteProfileEntry(ctx context.Context, write domain.ProfileEntryWrite) (string, error) {
	repo, ok := s.repo.(profileEntryWriter)
	if !ok {
		return "", domain.ErrProfileConsoleUnavailable
	}
	return repo.WriteProfileEntry(ctx, write)
}
