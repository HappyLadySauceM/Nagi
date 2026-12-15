package application

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

// PortraitGenerator summarizes only authorized facts, never raw conversations.
// PortraitGenerator 只概括已授权事实，不读取原始聊天。
type PortraitGenerator func(context.Context, domain.ProfileConsoleQuery, []domain.PortraitFact, func() error) (string, int, error)

type portraitRepository interface {
	PortraitFacts(context.Context, domain.ProfileConsoleQuery) ([]domain.PortraitFact, error)
	CurrentPortrait(context.Context, domain.ProfileConsoleQuery, []domain.PortraitFact) (domain.Portrait, error)
	SavePortrait(context.Context, domain.ProfileConsoleQuery, []domain.PortraitFact, domain.Portrait) error
}

// Refresh once per affected subject after the learning transaction has committed.
// 每个主体每批只处理一次，摘要失败不回滚已完成的学习。
func (w *ExtractionWorker) refreshPortraits(ctx context.Context, scope domain.ExtractionScope, memories []domain.Memory, learned []int) {
	repo, ok := w.repo.(portraitRepository)
	if !ok || w.opts.Portrait == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	seen := make(map[domain.ProfileConsoleQuery]bool)
	for _, index := range learned {
		m := memories[index]
		if ctx.Err() != nil || !w.enabled() {
			return
		}
		q := domain.ProfileConsoleQuery{BotID: scope.BotID}
		switch m.SubjectType {
		case domain.SubjectUser:
			q.Kind = "personal"
			q.ID, _ = strconv.ParseInt(m.SubjectID, 10, 64)
		case domain.SubjectGroup:
			if scope.ScopeType != "group" {
				continue
			}
			q.Kind, q.ID = "group", scope.ScopeID
		default:
			continue
		}
		if q.ID <= 0 || seen[q] {
			continue
		}
		seen[q] = true
		if err := refreshPortrait(ctx, repo, q, w.opts.Portrait); err != nil {
			w.logger.Warn("memory portrait refresh failed", "kind", q.Kind)
		}
	}
}

func refreshPortrait(ctx context.Context, repo portraitRepository, q domain.ProfileConsoleQuery, generate PortraitGenerator) error {
	facts, err := repo.PortraitFacts(ctx, q)
	if err != nil || len(facts) == 0 {
		return err
	}
	existing, err := repo.CurrentPortrait(ctx, q, facts)
	if err != nil || existing.Summary != "" {
		return err
	}
	check := func() error {
		current, err := repo.PortraitFacts(ctx, q)
		if err != nil {
			return err
		}
		if !slices.Equal(current, facts) {
			return domain.ErrProfileEntryMissing
		}
		return ctx.Err()
	}
	text, n, err := generate(ctx, q, facts, check)
	if err != nil {
		return err
	}
	if n <= 0 || n > len(facts) || strings.TrimSpace(text) == "" {
		return domain.ErrProfileConsoleUnavailable
	}
	if err = check(); err != nil {
		return err
	}
	return repo.SavePortrait(ctx, q, facts, domain.Portrait{Summary: strings.TrimSpace(text), Count: n})
}
