package application

import (
	"context"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

type sharedPreferenceReviewRepository interface {
	ClaimSharedPreferenceReview(context.Context, int64) (domain.SharedPreferenceReview, bool, error)
	SharedPreferenceReviewCurrent(context.Context, domain.SharedPreferenceReview) (bool, error)
	FinishSharedPreferenceReview(context.Context, int64, domain.SharedPreferenceReview, domain.SharedPreferenceReviewDecision) error
}

type sharedPreferenceReviewer interface {
	ReviewSharedPreference(context.Context, domain.SharedPreferenceReview, func(context.Context) error) (domain.SharedPreferenceReviewDecision, error)
}

func (w *ExtractionWorker) reviewSharedPreference(ctx context.Context, revision int64) error {
	repo, ok := w.repo.(sharedPreferenceReviewRepository)
	model, supported := w.extractor.(sharedPreferenceReviewer)
	if !ok || !supported {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	item, found, err := repo.ClaimSharedPreferenceReview(ctx, revision)
	if err != nil || !found {
		return err
	}
	refresh := func(call context.Context) error {
		current := w.runtimeOptions()
		if !current.Enabled() || current.SettingsRevision != revision {
			return ErrExtractionLeaseLost
		}
		ok, err := repo.SharedPreferenceReviewCurrent(call, item)
		if err != nil {
			return err
		}
		if !ok {
			return ErrExtractionLeaseLost
		}
		return nil
	}
	if err = refresh(ctx); err != nil {
		return err
	}
	decision, err := model.ReviewSharedPreference(ctx, item, refresh)
	if err != nil {
		return err
	}
	if err = refresh(ctx); err != nil {
		return err
	}
	return repo.FinishSharedPreferenceReview(ctx, revision, item, decision)
}
