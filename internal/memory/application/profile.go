package application

import (
	"context"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
)

func (s *Service) PersonalProfile(ctx context.Context, in contracts.ProfileRequest) ([]contracts.ProfileItem, error) {
	reader, ok := s.repo.(contracts.ProfileReader)
	if !ok {
		return nil, nil
	}
	return reader.PersonalProfile(ctx, in)
}

func (s *Service) ImpressionSnapshot(ctx context.Context, in contracts.ProfileRequest) (contracts.Impression, error) {
	if reader, ok := s.repo.(contracts.ImpressionReader); ok {
		return reader.ImpressionSnapshot(ctx, in)
	}
	return contracts.Impression{}, nil
}

func (s *Service) RecallPerson(ctx context.Context, q contracts.PersonQuery) (contracts.PersonResult, error) {
	if r, ok := s.repo.(contracts.PersonReader); ok {
		return r.RecallPerson(ctx, q)
	}
	return contracts.PersonResult{}, nil
}

func (s *Service) TopicSources(ctx context.Context, bot, job int64, p contracts.TopicProof) ([]contracts.TopicSource, error) {
	if r, ok := s.repo.(contracts.TopicSourceReader); ok && len(p.IDs) > 0 {
		return r.TopicSources(ctx, bot, job, p)
	}
	return nil, contracts.ErrReadChanged
}
