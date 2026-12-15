package application

import (
	"context"
	"errors"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
)

type contactReader interface {
	ContactSources(context.Context, domain.ContactHistoryQuery) ([]domain.ContactSource, error)
	ContactMessages(context.Context, domain.ContactHistoryQuery) (domain.ContactPage, error)
}

// ContactHistory keeps management reads separate from model context and replay.
// ContactHistory 将管理台历史查询与模型上下文和回放隔离。
func (s *Service) ContactHistory(ctx context.Context, q domain.ContactHistoryQuery) (any, error) {
	repo, ok := s.repo.(contactReader)
	if !ok || q.BotID <= 0 || (q.UserID > 0) == (q.GroupID > 0) {
		return nil, errors.New("conversation: contact scope unavailable")
	}
	if q.ConversationID == "" {
		return repo.ContactSources(ctx, q)
	}
	return repo.ContactMessages(ctx, q)
}
