package contracts

import (
	"context"
	"strings"
)

type Impression struct {
	Text, Relation, Intent, Version string
	Sources                         string `json:"-"`
}

// Covers accepts only additions to a verified set of observation revisions and relation flags.
// Covers 只允许在已核验的观察版本和关系标签集合上新增依据。
func (s Impression) Covers(version, sources string) bool {
	if s.Version == "" || version == "" {
		return false
	}
	if s.Version == version {
		return true
	}
	if sources == "" || s.Sources == "" {
		return false
	}
	before, after := strings.Fields(sources), strings.Fields(s.Sources)
	if len(before) == 0 || len(before) >= len(after) {
		return false
	}
	live := make(map[string]bool, len(after))
	for _, key := range after {
		live[key] = true
	}
	for _, key := range before {
		if !live[key] {
			return false
		}
	}
	return true
}

type ImpressionReader interface {
	ImpressionSnapshot(context.Context, ProfileRequest) (Impression, error)
}

func TrackImpression(ctx context.Context, reader ImpressionReader, in ProfileRequest, s Impression) {
	reads, _ := ctx.Value(runReadsKey{}).(*RunReads)
	if reads == nil || (s.Text == "" && s.Relation == "") {
		return
	}
	reads.mu.Lock()
	defer reads.mu.Unlock()
	reads.dependencies = append(reads.dependencies, ReadDependency{ID: s.Version, ImpressionSources: s.Sources, ImpressionUserID: in.UserID})
	reads.checks = append(reads.checks, func(call context.Context) error {
		current, err := reader.ImpressionSnapshot(call, in)
		if err != nil || !current.Covers(s.Version, s.Sources) {
			return ErrReadChanged
		}
		return nil
	})
}

type LearningChange struct {
	User         string `json:"user"`
	Conversation string `json:"conversation"`
	Source       string `json:"source"`
	Action       string `json:"action"`
	Content      string `json:"content"`
	At           string `json:"at"`
}
