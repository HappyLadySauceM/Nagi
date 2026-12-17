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

type exploringTopics struct {
	countingTopics
	extra int
}

func (e *exploringTopics) ExploreTopics(ctx context.Context, q TopicQuery, query string, prior TopicMatch) TopicMatch {
	if _, ok := ctx.Deadline(); !ok {
		panic("unbounded search")
	}
	e.extra++
	return TopicMatch{Context: query, Search: query + "x"}
}
func TestExplorationRequiresReplyAndSharesLimit(t *testing.T) {
	ctx := WithTopicRound(t.Context())
	s := new(exploringTopics)
	q := TopicQuery{Stage: "intent", ProfileRequest: ProfileRequest{TriggerID: 1}}
	first := RecallTopics(ctx, s, q)
	first.Search = "test"
	ExploreTopics(ctx, s, q, first)
	if s.extra != 0 {
		t.Fatal(s.extra)
	}
	q.Stage = "reply"
	for range 3 {
		if got := ExploreTopics(ctx, s, q, first); got.Context != "testx" || s.extra != 2 {
			t.Fatal(got, s.extra)
		}
	}
}
