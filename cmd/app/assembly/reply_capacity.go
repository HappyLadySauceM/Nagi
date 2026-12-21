package assembly

import (
	"context"
	"sync"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

// replyCapacity reserves classifier headroom without increasing concurrent generations.
// replyCapacity 保留判定余量，同时维持原有生成并发上限。
type replyCapacity struct {
	next     contracts.ReplyExecutor
	slots    chan struct{}
	active   sync.Map
	optional chan struct{}
}

func (c *replyCapacity) ExecuteReply(ctx context.Context, task domain.Task, history []domain.Message) error {
	if task.ReplyPlan != nil && task.ReplyPlan.Participation == domain.ParticipationOptional {
		if _, busy := c.active.LoadOrStore(task.ConversationID, true); busy {
			return nil
		}
		defer c.active.Delete(task.ConversationID)
		// Leave the last slot to directed work in multi-slot pools.
		// 多槽时为定向请求保留最后一席。
		select {
		case c.optional <- struct{}{}:
			defer func() { <-c.optional }()
		default:
			return nil
		}
		select {
		case c.slots <- struct{}{}:
		default:
			return nil
		}
	} else {
		select {
		case c.slots <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() { <-c.slots }()
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.next.ExecuteReply(ctx, task, history)
}
