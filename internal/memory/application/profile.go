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
