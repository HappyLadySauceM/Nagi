package assembly

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
)

// replyCapacity reserves classifier headroom without increasing concurrent generations.
// replyCapacity 保留判定余量，同时维持原有生成并发上限。
type replyCapacity struct {
	next     contracts.ReplyExecutor
	slots    chan struct{}
	active   sync.Map
	recent   sync.Map
	optional chan struct{}
}

func (c *replyCapacity) ExecuteReply(ctx context.Context, task domain.Task, history []domain.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	started := time.Now()
	optional := task.ReplyPlan != nil && task.ReplyPlan.Participation == domain.ParticipationOptional
	if optional {
		if !task.Message.CreatedAt.IsZero() && time.Since(task.Message.CreatedAt) >= domain.GroupParticipationFreshness {
			return nil
		}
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
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.Int64("nagi.generation.wait_ms", time.Since(started).Milliseconds()))
	if !optional {
		return c.next.ExecuteReply(ctx, task, history)
	}
	if !c.reserveQuestion(task) {
		span.AddEvent("nagi.proactive.duplicate")
		return nil
	}
	if task.Message.CreatedAt.IsZero() {
		return c.next.ExecuteReply(ctx, task, history)
	}
	expired := errors.New("proactive opportunity expired")
	run, cancel := context.WithDeadlineCause(ctx, task.Message.CreatedAt.Add(domain.GroupParticipationFreshness), expired)
	defer cancel()
	err := c.next.ExecuteReply(run, task, history)
	if context.Cause(run) == expired && errors.Is(err, context.DeadlineExceeded) {
		span.AddEvent("nagi.proactive.expired")
		return nil
	}
	return err
}

// reserveQuestion coalesces repeated public text requests without retaining message bodies.
// reserveQuestion 只合并同群短时重复的公开纯文本问题，不保存原文。
func (c *replyCapacity) reserveQuestion(task domain.Task) bool {
	p := task.ReplyPlan
	if task.ConversationID == "" || p.SocialIntent != "open_help" || len(p.MemorySubjects)+len(p.TaskMaterials)+len(p.InformationNeeds)+len(p.CapabilityNeeds) > 0 {
		return true
	}
	for _, list := range [][]ob.Segment{task.Segments, task.Message.Segments} {
		for _, seg := range list {
			if seg.Type != ob.SegText {
				return true
			}
		}
	}
	text := strings.TrimSpace(task.Message.Text)
	if text == "" {
		return true
	}
	key := struct {
		conversation string
		digest       [32]byte
	}{task.ConversationID, sha256.Sum256([]byte(text))}
	if _, used := c.recent.LoadOrStore(key, true); used {
		return false
	}
	time.AfterFunc(15*time.Second, func() { c.recent.Delete(key) })
	return true
}
