package application

import (
	"context"
	"slices"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

const coreSnapshotCacheSize = 256

type coreCacheEntry struct {
	snapshot contracts.CoreSnapshot
	expires  time.Time
}

func cloneCoreSnapshot(snapshot contracts.CoreSnapshot) contracts.CoreSnapshot {
	snapshot.Personal = slices.Clone(snapshot.Personal)
	snapshot.Memories = slices.Clone(snapshot.Memories)
	return snapshot
}

func (s *Service) CoreSnapshot(ctx context.Context, in contracts.ProfileRequest) (contracts.CoreSnapshot, error) {
	snapshot := contracts.CoreSnapshot{}
	if in.UserID <= 0 || in.UserID == in.BotID || in.Kind == "private" && in.UserID != in.TargetID {
		return snapshot, nil
	}
	allowed, err := s.canRead(ctx, domain.SearchRequest{BotID: in.BotID, Kind: in.Kind, TargetID: in.TargetID, ConversationID: in.ConversationID})
	if err != nil || !allowed {
		s.invalidateCoreSnapshot(in)
		return snapshot, err
	}
	repo, ok := s.repo.(interface {
		CoreMemories(context.Context, contracts.ProfileRequest) ([]domain.Memory, error)
		CoreVersion(context.Context, contracts.ProfileRequest) (string, error)
	})
	if !ok {
		return snapshot, nil
	}
	version, err := repo.CoreVersion(ctx, in)
	if err != nil || version == "" {
		s.invalidateCoreSnapshot(in)
		return snapshot, err
	}
	s.coreMu.Lock()
	cached, found := s.coreCache[in]
	s.coreMu.Unlock()
	if found && cached.snapshot.Version == version && time.Now().Before(cached.expires) {
		return cloneCoreSnapshot(cached.snapshot), nil
	}
	snapshot.Personal, err = s.PersonalProfile(ctx, in)
	if err != nil {
		return contracts.CoreSnapshot{}, err
	}
	records, err := repo.CoreMemories(ctx, in)
	if err != nil {
		return contracts.CoreSnapshot{}, err
	}
	current, err := repo.CoreVersion(ctx, in)
	if err != nil || current != version {
		return contracts.CoreSnapshot{}, err
	}
	snapshot.Version = version

	for _, item := range records {
		snapshot.Memories = append(snapshot.Memories, contracts.RecallItem{
			MemoryID: item.ID, Content: item.Content, Visibility: string(item.Visibility), SubjectType: string(item.SubjectType),
			SubjectID: item.SubjectID, SourceMessageID: item.SourceMessageID, SourceSenderID: item.SourceSenderID,
			AuthorizationVersion: item.AuthorizationVersion, UpdatedAt: item.UpdatedAt, Source: "core_" + string(item.SubjectType), Memory: item,
		})
	}
	s.coreMu.Lock()
	defer s.coreMu.Unlock()
	if s.coreCache == nil || len(s.coreCache) >= coreSnapshotCacheSize {
		s.coreCache = make(map[contracts.ProfileRequest]coreCacheEntry)
	}
	s.coreCache[in] = coreCacheEntry{snapshot: snapshot, expires: time.Now().Add(time.Minute)}
	return cloneCoreSnapshot(snapshot), nil
}

func (s *Service) invalidateCoreSnapshot(in contracts.ProfileRequest) {
	s.coreMu.Lock()
	defer s.coreMu.Unlock()
	delete(s.coreCache, in)
}

func (s *Service) SetLearningEnabled(enabled func() bool) {
	s.learningEnabled = enabled
}

func (s *Service) QueueCurrentLearning(ctx context.Context, request contracts.LearningRequest) (bool, error) {
	if s.learningEnabled == nil || !s.learningEnabled() {
		return false, nil
	}
	repo, ok := s.repo.(interface {
		QueueCurrentLearning(context.Context, contracts.LearningRequest) (bool, error)
	})
	if !ok {
		return false, nil
	}
	return repo.QueueCurrentLearning(ctx, request)
}
