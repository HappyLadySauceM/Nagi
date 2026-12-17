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
	Search            string `json:"-"`
	MatchedName       string `json:"-"`
	Proof             TopicProof
	Subject           int64
	Category, Context string
	Audit             TopicAudit
}
type TopicAudit struct {
	Timings                                    map[string]int64 `json:",omitempty"`
	Failure, Fallback                          string
	InputTokens, OutputTokens, ReasoningTokens int

	Round                                  int
	Stage, Outcome, Model                  string
	Routes                                 map[string]int
	Pool, Excluded, Filtered, Budget, Used int
	Candidates, Tokens                     int
	Milliseconds                           int64
	Roots                                  []int64
}
type TopicSelector interface {
	SelectTopics(context.Context, TopicQuery) TopicMatch
	RestoreTopics(context.Context, ProfileRequest, TopicProof) (string, error)
}
type topicKey struct{}
type topicRound struct {
	extra    sync.Once
	expanded TopicMatch
	once     sync.Once
	result   TopicMatch
	request  ProfileRequest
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
		deadline, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		r.request = q.ProfileRequest
		r.result = s.SelectTopics(deadline, q)
		if deadline.Err() != nil {
			r.result = TopicMatch{Audit: r.result.Audit}
			r.result.Audit.Outcome = "timeout"
			r.result.Audit.Roots = nil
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

// TopicExplorer searches with the original trigger and cannot change the caller's scope.
// 追加检索始终绑定原始入站请求，不接受模型指定的账号或授权范围。
type TopicExplorer interface {
	ExploreTopics(context.Context, TopicQuery, string, TopicMatch) TopicMatch
}

func ExploreTopics(ctx context.Context, s TopicSelector, q TopicQuery, initial TopicMatch) TopicMatch {
	explorer, ok := s.(TopicExplorer)
	r, _ := ctx.Value(topicKey{}).(*topicRound)
	if !ok || r == nil || q.Stage != "reply" || initial.Search == "" || q.ProfileRequest != r.request {
		return initial
	}
	r.extra.Do(func() {
		r.expanded = initial
		deadline, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		seen := map[string]bool{}
		query := initial.Search
		for round := 1; round <= 2 && query != "" && !seen[query] && deadline.Err() == nil; round++ {
			seen[query] = true
			start := time.Now()
			m := explorer.ExploreTopics(deadline, q, query, r.expanded)
			if deadline.Err() != nil {
				m = TopicMatch{Audit: m.Audit}
				m.Audit.Outcome = "timeout"
				m.Audit.Roots = nil
			}
			m.Audit.Stage = "explore"
			m.Audit.Round = round
			m.Audit.Milliseconds = time.Since(start).Milliseconds()
			if ev, err := audit.StartEvent(ctx, "memory.topics", nil); err == nil {
				_ = audit.FinishEvent(ctx, ev, "succeeded", "", map[string]any{"metrics": m.Audit, "proof": m.Proof})
			}
			query = m.Search
			if m.Context != "" {
				r.expanded = m
			}
		}
	})
	return r.expanded
}
