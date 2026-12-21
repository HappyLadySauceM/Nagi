package assembly

import (
	"context"
	"testing"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

type blockedGeneration struct {
	started chan string
	release chan struct{}
}

func (b blockedGeneration) ExecuteReply(ctx context.Context, task domain.Task, _ []domain.Message) error {
	select {
	case b.started <- task.ConversationID:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-b.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestReserveDirectedCapacity(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	gen := blockedGeneration{make(chan string, 3), make(chan struct{})}
	c := &replyCapacity{next: gen, slots: make(chan struct{}, 2), optional: make(chan struct{}, 1)}
	optional := domain.Task{ConversationID: "group", ReplyPlan: &domain.ReplyPlan{Participation: domain.ParticipationOptional}}
	done := make(chan error, 2)
	go func() { done <- c.ExecuteReply(ctx, optional, nil) }()
	select {
	case <-gen.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, id := range []string{"group", "other"} {
		other := optional
		other.ConversationID = id
		if err := c.ExecuteReply(ctx, other, nil); err != nil {
			t.Fatal(err)
		}
	}
	go func() { done <- c.ExecuteReply(ctx, domain.Task{ConversationID: "directed"}, nil) }()
	select {
	case id := <-gen.started:
		if id != "directed" {
			t.Fatal(id)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(gen.release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
