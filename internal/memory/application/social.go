package application

import (
	"context"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	"log/slog"
	"time"
)

type ObservationQueue interface {
	ClaimObservations(context.Context) (string, []domain.SocialSource, error)
	CheckObservations(context.Context, string, []domain.SocialSource) error
	FinishObservations(context.Context, string, []domain.SocialSource, []domain.Observation) error
	RetryObservations(context.Context, string) error
}
type Observer func(context.Context, []domain.SocialSource, func() error) ([]domain.Observation, error)
type SocialWorker struct {
	Queue   ObservationQueue
	Observe Observer
	Enabled func() bool
}

func (w SocialWorker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		delay := 15 * time.Second
		if w.Enabled() {
			active, err := w.Step(ctx)
			if err != nil {
				slog.Warn("social observation batch unavailable")
			} else if active {
				delay = time.Second
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (w SocialWorker) Step(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	lease, rows, err := w.Queue.ClaimObservations(ctx)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	check := func() error {
		if !w.Enabled() {
			return context.Canceled
		}
		return w.Queue.CheckObservations(ctx, lease, rows)
	}
	result, err := w.Observe(ctx, rows, check)
	if err == nil {
		err = check()
	}
	if err == nil {
		err = w.Queue.FinishObservations(ctx, lease, rows, result)
	}
	if err != nil {
		_ = w.Queue.RetryObservations(ctx, lease)
	}
	return true, err
}
