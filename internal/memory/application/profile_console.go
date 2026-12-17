package application

import (
	"context"
	"errors"
	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/google/uuid"
	"slices"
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
	if query.View == "topics" {
		reader, ok := s.repo.(socialConsole)
		if !ok {
			return domain.ProfileConsoleDetail{}, domain.ErrProfileConsoleUnavailable
		}
		view, err := reader.SocialProfile(ctx, query, "")
		detail := domain.ProfileConsoleDetail{Social: &view}
		detail.Items = []domain.ProfileConsoleEntry{}
		return detail, err
	}
	detail, err := repo.ProfileDetail(ctx, query)
	if query.View == "archived" {
		return detail, err
	}
	reader, ok := s.repo.(socialConsole)
	if !ok || err != nil && !errors.Is(err, domain.ErrProfileEntryMissing) {
		return detail, err
	}
	social, readErr := reader.SocialProfile(ctx, query, "")
	if readErr != nil {
		return detail, readErr
	}
	if len(social.Topics)+len(social.Observations)+len(social.Revisions)+len(social.Relationships) == 0 {
		return detail, err
	}
	if query.View == "portrait" {
		social.Observations = slices.DeleteFunc(social.Observations, func(b domain.Behavior) bool { return b.Dimension != "阶段状态" })
	}
	detail.Social = &social
	if detail.Items == nil {
		detail.Items = []domain.ProfileConsoleEntry{}
	}
	return detail, nil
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
		if !ok || change.Kind != "personal" || change.SourceKind != "group" && change.SourceKind != "private" {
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

type socialConsole interface {
	SocialProfile(context.Context, domain.ProfileConsoleQuery, string) (domain.SocialView, error)
	ChangeObservation(context.Context, domain.ProfileConsoleQuery, uuid.UUID, domain.ObservationEdit) error
}

func (s *Service) ChangeObservation(ctx context.Context, q domain.ProfileConsoleQuery, id uuid.UUID, edit domain.ObservationEdit) error {
	repo, ok := s.repo.(socialConsole)
	if !ok {
		return domain.ErrProfileConsoleUnavailable
	}
	return repo.ChangeObservation(ctx, q, id, edit)
}

func (s *Service) LearningChanges(ctx context.Context, bot int64, corrections bool) ([]contracts.LearningChange, error) {
	repo, ok := s.repo.(interface {
		LearningChanges(context.Context, int64, bool) ([]contracts.LearningChange, error)
	})
	if !ok {
		return nil, domain.ErrProfileConsoleUnavailable
	}
	return repo.LearningChanges(ctx, bot, corrections)
}
