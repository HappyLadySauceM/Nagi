package contracts

import (
	"context"
	"sync"
	"time"

	audit "github.com/HappyLadySauceM/Nagi/internal/audit/contracts"
)

type TopicQuery struct {
	ProfileRequest
	Stage string
	Prior int64
	Quote int64
}
type TopicProof struct {
	IDs     []int64
	Version string
}
type TopicMatch struct {
	MatchedName       string `json:"-"`
	Proof             TopicProof
	Subject           int64
	Category, Context string
	Audit             TopicAudit
}
type TopicAudit struct {
	Stage, Outcome, Model string
	Candidates, Tokens    int
	Milliseconds          int64
	Roots                 []int64
}
type TopicSelector interface {
	SelectTopics(context.Context, TopicQuery) TopicMatch
	RestoreTopics(context.Context, ProfileRequest, TopicProof) (string, error)
}
type topicKey struct{}
type topicRound struct {
	once    sync.Once
	result  TopicMatch
	request ProfileRequest
}

func WithTopicRound(ctx context.Context) context.Context {
	if ctx.Value(topicKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, topicKey{}, new(topicRound))
}
func RecallTopics(ctx context.Context, s TopicSelector, q TopicQuery) TopicMatch {
	r, _ := ctx.Value(topicKey{}).(*topicRound)
	if r == nil || s == nil || q.TriggerID <= 0 {
		return TopicMatch{}
	}
	r.once.Do(func() {
		start := time.Now()
		deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		r.request = q.ProfileRequest
		r.result = s.SelectTopics(deadline, q)
		if deadline.Err() != nil {
			r.result = TopicMatch{Audit: TopicAudit{Outcome: "timeout", Model: r.result.Audit.Model, Candidates: r.result.Audit.Candidates}}
		}
		r.result.Audit.Stage = q.Stage
		r.result.Audit.Milliseconds = time.Since(start).Milliseconds()
		if ev, err := audit.StartEvent(ctx, "memory.topics", nil); err == nil {
			_ = audit.FinishEvent(ctx, ev, "succeeded", "", map[string]any{"metrics": r.result.Audit, "proof": r.result.Proof})
		}
	})
	if r.request.TriggerID != q.TriggerID || r.request.BotID != q.BotID || r.request.ConversationID != q.ConversationID || r.request.UserID != q.UserID {
		return TopicMatch{}
	}
	return r.result
}
func TrackTopics(ctx context.Context, s TopicSelector, q ProfileRequest, m TopicMatch) {
	reads, _ := ctx.Value(runReadsKey{}).(*RunReads)
	if reads == nil || m.Context == "" {
		return
	}
	reads.mu.Lock()
	defer reads.mu.Unlock()
	reads.dependencies = append(reads.dependencies, ReadDependency{ID: m.Proof.Version, TopicSources: &m.Proof})
	reads.checks = append(reads.checks, func(call context.Context) error {
		text, err := s.RestoreTopics(call, q, m.Proof)
		if err != nil || text != m.Context {
			return ErrReadChanged
		}
		return nil
	})
}

type TopicSource struct {
	ID, Root, Speaker int64
	Text              string
}
type TopicSourceReader interface {
	TopicSources(context.Context, int64, int64, TopicProof) ([]TopicSource, error)
}
