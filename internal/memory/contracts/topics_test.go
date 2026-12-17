package contracts

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

type countingTopics struct{ calls atomic.Int32 }

func (c *countingTopics) SelectTopics(ctx context.Context, _ TopicQuery) TopicMatch {
	c.calls.Add(1)
	return TopicMatch{Context: "selected"}
}
func (*countingTopics) RestoreTopics(context.Context, ProfileRequest, TopicProof) (string, error) {
	return "", ErrReadChanged
}

func TestTopicRound(t *testing.T) {
	ctx := WithTopicRound(context.Background())
	s := new(countingTopics)
	q := TopicQuery{ProfileRequest: ProfileRequest{TriggerID: 1}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if RecallTopics(WithTopicRound(ctx), s, q).Context != "selected" {
				t.Error("missing shared match")
			}
		}()
	}
	wg.Wait()
	if s.calls.Load() != 1 {
		t.Fatal(s.calls.Load())
	}
	q.TriggerID = 2
	if RecallTopics(ctx, s, q).Context != "" {
		t.Fatal("reused for another message")
	}
	expired, cancel := context.WithCancel(WithTopicRound(context.Background()))
	cancel()
	if m := RecallTopics(expired, s, q); m.Context != "" || m.Audit.Outcome != "timeout" {
		t.Fatal(m)
	}
}
