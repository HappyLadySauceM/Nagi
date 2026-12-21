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

func TestOptionalDeadlineReleasesCapacity(t *testing.T) {
	gen := blockedGeneration{make(chan string, 2), make(chan struct{})}
	c := &replyCapacity{next: gen, slots: make(chan struct{}, 1), optional: make(chan struct{}, 1)}
	task := domain.Task{ConversationID: "group", ReplyPlan: &domain.ReplyPlan{Participation: domain.ParticipationOptional}}
	task.Message.CreatedAt = time.Now().Add(-domain.GroupParticipationFreshness)
	if err := c.ExecuteReply(t.Context(), task, nil); err != nil || len(gen.started) != 0 {
		t.Fatal("expired request started")
	}
	task.Message.CreatedAt = task.Message.CreatedAt.Add(250 * time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := c.ExecuteReply(ctx, task, nil); err != nil || len(gen.started) != 1 || len(c.slots) != 0 || len(c.optional) != 0 {
		t.Fatalf("expiry failed: %v", err)
	}
	cancel()
	if err := c.ExecuteReply(ctx, task, nil); err != context.Canceled {
		t.Fatalf("caller cancellation hidden: %v", err)
	}
}

func TestRepeatedOpenQuestionSharesOneAttempt(t *testing.T) {
	gen := blockedGeneration{make(chan string, 4), make(chan struct{})}
	close(gen.release)
	c := &replyCapacity{next: gen, slots: make(chan struct{}, 2), optional: make(chan struct{}, 1)}
	task := domain.Task{ConversationID: "group", ReplyPlan: &domain.ReplyPlan{Participation: domain.ParticipationOptional, SocialIntent: "open_help"}}
	task.Message.Text = "请问怎么打印表格？"
	run := func() {
		t.Helper()
		if err := c.ExecuteReply(t.Context(), task, nil); err != nil {
			t.Fatal(err)
		}
	}
	run()
	task.JobID++
	run()
	task.ConversationID = "second"
	run()
	task.ReplyPlan.Participation = domain.ParticipationRequired
	run()
	if len(gen.started) != 3 {
		t.Fatal("unrelated or directed work coalesced")
	}
}
