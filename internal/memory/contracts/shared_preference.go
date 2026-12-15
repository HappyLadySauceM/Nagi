package contracts

import (
	"context"
	"slices"
)

// SharedPreferenceOutputSQL identifies outputs that may disclose adopted third-party material.
// SharedPreferenceOutputSQL 标记可能披露已采用第三方资料的出站消息。
const SharedPreferenceOutputSQL = `(o.memory_dependencies @> '[{"shared_preference":{}}]'::jsonb OR o.memory_dependencies @> '[{"person_read":{}}]'::jsonb)`

// PreferenceLeisure limits a broad interest query to game and hobby facts.
// PreferenceLeisure 将泛休闲查询限制在游戏和其他爱好。
const PreferenceLeisure = "leisure"

// MatchesPreferenceScope checks a query scope against a canonical fact category.
// MatchesPreferenceScope 核对查询范围是否允许已分类的事实。
func MatchesPreferenceScope(scope, category string) bool {
	return scope == category || scope == "general" || scope == PreferenceLeisure && (category == "game" || category == "hobby")
}

type SharedPreferenceSubject struct {
	ContinuationInteractionID string `json:"continuation_interaction_id,omitempty"`
	ContinuationReplyRowID    int64  `json:"continuation_reply_row_id,omitempty"`
	UserID                    int64  `json:"user_id"`
	Category                  string `json:"category"`
	EvidenceKind              string `json:"evidence_kind"`
	OriginalEvidenceKind      string `json:"original_evidence_kind,omitempty"`
	EvidenceRowID             int64  `json:"evidence_row_id"`
	EvidenceMessageID         int64  `json:"evidence_message_id"`
	EvidenceTriggerRowID      int64  `json:"evidence_trigger_row_id"`
	EvidenceTriggerMessageID  int64  `json:"evidence_trigger_message_id"`
}

type SharedPreferenceRequest struct {
	BotID, TargetID, TriggerRowID int64
	ConversationID, Kind          string
	Subjects                      []SharedPreferenceSubject
}

type SharedPreference struct {
	UserID               int64  `json:"user_id"`
	Category             string `json:"category"`
	Value                string `json:"value"`
	ID                   string `json:"-"`
	FactVersion          int64  `json:"-"`
	SourceMessageID      int64  `json:"-"`
	AuthorizationEventID int64  `json:"-"`
	VerificationVersion  int    `json:"-"`
}

type SharedPreferenceStatus struct {
	UserID   int64  `json:"user_id"`
	Category string `json:"category"`
	Reason   string `json:"reason"`
}

type SharedPreferenceResult struct {
	Items    []SharedPreference
	Statuses []SharedPreferenceStatus
}

type SharedPreferenceReader interface {
	SharedPreferences(context.Context, SharedPreferenceRequest) (SharedPreferenceResult, error)
	ValidateSharedPreferences(context.Context, SharedPreferenceRequest, []SharedPreference) error
}

type SharedPreferencePreviewReader interface {
	PreviewSharedPreferences(context.Context, SharedPreferenceRequest) (SharedPreferenceResult, error)
}

type SharedPreferenceDependency struct {
	Subject              SharedPreferenceSubject `json:"subject"`
	FactVersion          int64                   `json:"fact_version"`
	SourceMessageID      int64                   `json:"source_message_id"`
	AuthorizationEventID int64                   `json:"authorization_event_id"`
	VerificationVersion  int                     `json:"verification_version"`
}

// TrackSharedPreferences binds adopted disclosures to generation and delivery.
// TrackSharedPreferences 将实际采用的披露绑定到生成与投递复核。
func TrackSharedPreferences(ctx context.Context, reader SharedPreferenceReader, in SharedPreferenceRequest, items []SharedPreference) {
	reads, _ := ctx.Value(runReadsKey{}).(*RunReads)
	if reads == nil || len(items) == 0 {
		return
	}
	in.Subjects = slices.Clone(in.Subjects)
	items = slices.Clone(items)
	reads.mu.Lock()
	defer reads.mu.Unlock()
	for _, item := range items {
		idx := slices.IndexFunc(in.Subjects, func(subject SharedPreferenceSubject) bool {
			return subject.UserID == item.UserID && MatchesPreferenceScope(subject.Category, item.Category)
		})
		if idx < 0 {
			reads.checks = append(reads.checks, func(context.Context) error { return ErrReadChanged })
			continue
		}
		reads.dependencies = append(reads.dependencies, ReadDependency{ID: item.ID, SharedPreference: &SharedPreferenceDependency{
			Subject: in.Subjects[idx], FactVersion: item.FactVersion, SourceMessageID: item.SourceMessageID,
			AuthorizationEventID: item.AuthorizationEventID, VerificationVersion: item.VerificationVersion,
		}})
	}
	reads.checks = append(reads.checks, func(call context.Context) error {
		return reader.ValidateSharedPreferences(call, in, items)
	})
}
