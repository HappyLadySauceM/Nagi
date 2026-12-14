package application

import (
	"context"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
)

func (s *Service) SharedPreferences(ctx context.Context, request contracts.SharedPreferenceRequest) (contracts.SharedPreferenceResult, error) {
	reader, ok := s.repo.(contracts.SharedPreferenceReader)
	if !ok {
		return contracts.SharedPreferenceResult{}, nil
	}
	return reader.SharedPreferences(ctx, request)
}

func (s *Service) ValidateSharedPreferences(ctx context.Context, request contracts.SharedPreferenceRequest, items []contracts.SharedPreference) error {
	reader, ok := s.repo.(contracts.SharedPreferenceReader)
	if !ok {
		return contracts.ErrReadChanged
	}
	return reader.ValidateSharedPreferences(ctx, request, items)
}

func (s *Service) PreviewSharedPreferences(ctx context.Context, request contracts.SharedPreferenceRequest) (contracts.SharedPreferenceResult, error) {
	reader, ok := s.repo.(contracts.SharedPreferencePreviewReader)
	if !ok {
		return contracts.SharedPreferenceResult{}, nil
	}
	return reader.PreviewSharedPreferences(ctx, request)
}
