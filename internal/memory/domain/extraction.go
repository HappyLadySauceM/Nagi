package domain

import (
	"context"
	"errors"
	"strings"
	"time"
)

// ErrLearningComparisonIncomplete reports unscanned history during comparison.
var ErrLearningComparisonIncomplete = errors.New("memory: learning comparison incomplete")

// ExtractionJob is one managed memory-extraction work item. MessageID is zero
// when the source message has already been removed by retention.
// ExtractionJob 是一条记忆提取任务；来源消息被留存清理后 MessageID 为零。
type ExtractionJob struct {
	SocialOnly                                               bool
	BatchID, BatchSources                                    string
	InputTokens, Signals, BatchSize                          int
	ThreadCount, Continued, Rejected, ImageCount, ImagesRead int
	ID                                                       string
	BotID                                                    int64
	ConversationID                                           string
	ScopeType                                                string
	ScopeID                                                  int64
	MessageID                                                int64
	MessageAuthorizationEventID                              int64
	AuthorizationEventID                                     int64
	Status                                                   string
	Attempts                                                 int
	RoundAttempts                                            int
	NextRunAt                                                time.Time
	LastErrorCode                                            string
	ManualRetries                                            int
	SourceAvailable                                          bool
	PromptSnapshot                                           *PromptSnapshot
	CreatedAt                                                time.Time
	UpdatedAt                                                time.Time
}

// ExtractionJobFilter is the management list filter.
// ExtractionJobFilter 是管理列表过滤条件。
type ExtractionJobFilter struct {
	BotID          int64
	ConversationID string
	Status         string
	Page           int
	Limit          int
}

// Normalized clamps paging and trims user-provided filters.
// Normalized 收敛分页并去除用户过滤值两端空白。
func (f ExtractionJobFilter) Normalized() ExtractionJobFilter {
	f.ConversationID = strings.TrimSpace(f.ConversationID)
	f.Status = strings.TrimSpace(f.Status)
	if f.Page < 1 {
		f.Page = 1
	}
	if f.Limit < 1 {
		f.Limit = 50
	}
	if f.Limit > 200 {
		f.Limit = 200
	}
	return f
}

// Offset is the SQL offset for the normalized filter.
// Offset 返回规范化过滤条件的 SQL 偏移量。
func (f ExtractionJobFilter) Offset() int { return (f.Page - 1) * f.Limit }

// ExtractionScope is one authorized conversation and its current memory
// authorization generation.
// ExtractionScope 是一个已授权会话及其当前记忆授权代际。
type ExtractionScope struct {
	BotID                int64
	ConversationID       string
	ScopeType            string
	ScopeID              int64
	AuthorizationEventID int64
}

// ExtractionBatch is a claimed set of one-message jobs coalesced for one model
// call. All jobs share the same bot, conversation and authorization generation.
// ExtractionBatch 是为一次模型调用合并的一组单消息任务；同批任务共享同一
// bot、会话与授权代际。
type ExtractionBatch struct {
	SourceTokens   int
	OutputTokens   int
	TokenBudget    int
	Prompt         *ExtractionPrompt
	Analysis       *TopicAnalysis
	Scope          ExtractionScope
	Jobs           []ExtractionJob
	Messages       []ExtractionSourceMessage
	PromptSnapshot *PromptSnapshot
	ClaimToken     string
	LeaseExpiresAt time.Time
}

// ExtractionSchedule binds the registration threshold to the active prompt and configuration revision.
// ExtractionSchedule 将入队阈值绑定到当前提示词及配置版本。
type ExtractionSchedule struct {
	Revision int64
	Prompt   ExtractionPrompt
}

// ExtractionClaimOptions bounds one claimed batch.
// ExtractionClaimOptions 限定一次认领批次的大小与租约。
type ExtractionClaimOptions struct {
	ResolvePrompt    func(context.Context, ExtractionRequest) (ExtractionPrompt, error)
	BotName          string
	TokenBudget      int
	SettingsRevision int64
	MaxAttempts      int
	Lease            time.Duration
}

// LearningProposal carries a model proposal and the independent source review.
// LearningProposal 携带模型提案与独立的来源审核结论。
type LearningProposal struct {
	SharingReview  *SharedPreferenceReviewDecision `json:"-"`
	Category       string                          `json:"category"`
	Value          string                          `json:"value,omitempty"`
	Verified       bool                            `json:"-"`
	Evidence       string                          `json:"evidence"`
	Kind           EvidenceKind                    `json:"kind"`
	Action         string                          `json:"action"`
	Previous       string                          `json:"previous,omitempty"`
	PreviousQuoted bool                            `json:"-"`
	Explicit       bool                            `json:"explicit,omitempty"`
	Protected      bool                            `json:"protected,omitempty"`
}

type SharedPreferenceReview struct {
	ID           string
	Version      int64
	Scope        ExtractionScope
	Source       ExtractionSourceMessage
	Content      string
	Value        string
	Evidence     string
	ClaimedUntil time.Time
}

type SharedPreferenceReviewDecision struct {
	Category string
	Value    string
}

type ExtractionFailure string

const (
	ExtractionModelCallFailed ExtractionFailure = "extractor_model_call_failed"
	ExtractionOutputEmpty     ExtractionFailure = "extractor_output_empty"
	ExtractionOutputTruncated ExtractionFailure = "extractor_output_truncated"
	ExtractionOutputFormat    ExtractionFailure = "extractor_output_format"
	ExtractionOutputStructure ExtractionFailure = "extractor_output_structure"
	ExtractionOutputFiltered  ExtractionFailure = "extractor_output_filtered"
)

func (e ExtractionFailure) Error() string { return string(e) }

// ExtractionCandidate is one candidate returned by the extractor. Subject is
// the model's asserted relation: "sender", "group" or "unknown"; the worker
// validates it against the source message before persistence.
// ExtractionCandidate 是抽取器返回的一条候选。Subject 是模型断言的主体关系：
// "sender"、"group" 或 "unknown"；工作器在落库前按来源消息校验。
type ExtractionCandidate struct {
	Content         string
	Confidence      float64
	SourceMessageID int64
	Subject         string
	SubjectLabel    string
	Learning        *LearningProposal
	ReviewReason    string
}

// ExtractionRequest is the bounded input of one model extraction call.
// ExtractionRequest 是一次模型抽取调用的有界输入。
type ExtractionRequest struct {
	OutputTokens int
	TokenBudget  int
	SocialOnly   bool
	Analysis     *TopicAnalysis
	Scope        ExtractionScope
	Messages     []ExtractionSourceMessage
	BotName      string
	// RefreshSources revalidates Messages and refreshes their author context before another model call.
	// RefreshSources 在再次调用模型前重新校验 Messages 并更新同一作者的上下文。
	RefreshSources func(context.Context) error
	// Prompt is the pre-resolved immutable prompt for this extraction call.
	// Prompt 是本次抽取调用预先解析的不可变 Prompt。
	Prompt *ExtractionPrompt
	// PromptSnapshot requests reconstruction from an already persisted task snapshot.
	// PromptSnapshot 请求按已持久化任务快照重建 Prompt。
	PromptSnapshot *PromptSnapshot
}

// FinalizeResult reports the candidate persistence outcome of one batch.
// FinalizeResult 报告一个批次的候选落库结果。
type FinalizeResult struct {
	LearnedIndices []int
	Created        int
	Duplicates     int
	Suppressed     int
}

type LearningFact struct {
	BatchItem int    `json:"-"`
	ID        string `json:"-"`
	Revision  string `json:"-"`
	Content   string `json:"content"`
	Value     string `json:"value"`
	Evidence  string `json:"evidence"`
	Previous  string `json:"previous,omitempty"`
}

type LearningComparisonInput struct {
	New      LearningFact   `json:"new"`
	Existing []LearningFact `json:"existing"`
}

type LearningRelation string

const (
	LearningSame        LearningRelation = "same"
	LearningRefinement  LearningRelation = "refinement"
	LearningChange      LearningRelation = "change"
	LearningIndependent LearningRelation = "independent"
	LearningConflict    LearningRelation = "conflict"
)

func (r LearningRelation) Valid() bool {
	switch r {
	case LearningSame, LearningRefinement, LearningChange, LearningIndependent, LearningConflict:
		return true
	}
	return false
}

type LearningMatch struct {
	Fact         LearningFact
	Relation     LearningRelation
	MoreSpecific string
}

const (
	LearningIncomingMoreSpecific = "new"
	LearningExistingMoreSpecific = "existing"
)

func (m LearningMatch) HasRefinementDirection() bool {
	return m.MoreSpecific == LearningIncomingMoreSpecific || m.MoreSpecific == LearningExistingMoreSpecific
}

func (m Memory) LearningFact() LearningFact {
	return LearningFact{Content: m.Content, Value: m.Learning.Value, Evidence: m.Learning.Evidence, Previous: m.Learning.Previous}
}

func (m Memory) ComparableBatchLearning(other Memory) bool {
	return m.LearningReview != nil && other.LearningReview != nil &&
		m.SubjectType == other.SubjectType && m.SubjectID == other.SubjectID &&
		m.Learning.Kind == other.Learning.Kind && other.Learning.Action == "remember" &&
		(m.Learning.Action == "remember" || m.Learning.Action == "correct")
}

type LearningComparisonCursor struct {
	ValueRank int    `json:"value_rank"`
	CreatedAt string `json:"created_at"`
	MemoryID  string `json:"memory_id"`
}

type LearningComparisonProgress struct {
	HistoryRevision string                      `json:"history_revision"`
	Cursor          *LearningComparisonCursor   `json:"cursor,omitempty"`
	Done            bool                        `json:"done,omitempty"`
	Match           *LearningComparisonDecision `json:"match,omitempty"`
}

type LearningComparisonDecision struct {
	Relation     LearningRelation `json:"relation"`
	MoreSpecific string           `json:"more_specific,omitempty"`
	MemoryID     string           `json:"memory_id,omitempty"`
	Revision     string           `json:"revision,omitempty"`
	BatchItem    int              `json:"batch_item,omitempty"`
}

type LearningReview struct {
	HistoryRevision string
	Facts           []LearningFact
	Exact           bool
	Match           *LearningMatch
	Incomplete      bool
	ResumeAt        *LearningComparisonCursor
}
