package contracts

import "context"

type Impression struct{ Text, Relation, Intent, Version string }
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
	reads.dependencies = append(reads.dependencies, ReadDependency{ID: s.Version, ImpressionUserID: in.UserID})
	reads.checks = append(reads.checks, func(call context.Context) error {
		current, err := reader.ImpressionSnapshot(call, in)
		if err != nil || current != s {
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
