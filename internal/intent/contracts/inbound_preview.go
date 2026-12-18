package contracts

import (
	"context"
	"time"

	agent "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	access "github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
)

type InboundItem struct {
	RowID     int64     `json:"row_id,string"`
	CreatedAt time.Time `json:"created_at"`
}

type InboundPage struct {
	Items           []InboundItem `json:"items"`
	NextBeforeRowID int64         `json:"next_before_row_id,string,omitempty"`
}

type InboundContext struct {
	Scope        access.Scope
	Input        domain.Input
	Turns        []InteractionSnapshot
	WithHistory  bool
	QuoteAuthors []int64
	Silenced     bool
	PolicyKey    string
}

// InboundPreviewSource reads metadata and authorized content. ResolveInbound
// can run before auditing because it only returns a tuple the client has.
// InboundPreviewSource 读取元数据和获准内容。ResolveInbound 只返回已授权的四元组，可在审计开始前执行。
type InboundPreviewSource interface {
	ResolveInbound(context.Context, int64, []access.Scope) (access.Scope, error)
	ListInbound(context.Context, access.Scope, int64, int) (InboundPage, error)
	ReadInbound(context.Context, access.Scope, int64, bool) (InboundContext, error)
	RecheckInbound(context.Context, InboundContext) error
	MemorySourcesCurrent(context.Context, domain.Task, []int64) (map[int64]bool, error)
}

type InboundQuoteAuthorSource interface {
	ReadInboundQuoteAuthors(context.Context, access.Scope, int64, bool, []int64) (InboundContext, error)
}

// InboundRecheck validates the model output's dependencies before transport returns it.
// InboundRecheck 在传输层返回模型结果前复核该结果依赖的授权及内容。
type InboundRecheck func(context.Context) error

type InboundModelCall struct {
	Model        string `json:"model,omitempty"`
	Protocol     string `json:"protocol,omitempty"`
	Requests     int64  `json:"requests"`
	InputTokens  *int64 `json:"input_tokens,omitempty"`
	OutputTokens *int64 `json:"output_tokens,omitempty"`
	LatencyMS    int64  `json:"latency_ms"`
}

type InboundEvaluation struct {
	RecordedInput        string                        `json:"-"`
	SubjectResolution    domain.SubjectResolution      `json:"subject_resolution,omitempty"`
	MemorySubjects       []string                      `json:"memory_subjects,omitempty"`
	MentionRoles         map[string]domain.MentionRole `json:"mention_roles,omitempty"`
	ReplyPlan            *ReplyPlanSummary             `json:"reply_plan,omitempty"`
	ReplyEvidence        *ReplyEvidence                `json:"reply_evidence,omitempty"`
	DialogueAction       *DialogueAction               `json:"dialogue_action,omitempty"`
	DecisionSource       string                        `json:"decision_source,omitempty"`
	ResponseObligation   string                        `json:"response_obligation,omitempty"`
	ObligationBlock      string                        `json:"obligation_block,omitempty"`
	ObligationRefs       []string                      `json:"obligation_refs,omitempty"`
	First                *domain.ParticipationDecision `json:"first,omitempty"`
	Review               *domain.ParticipationDecision `json:"review,omitempty"`
	Final                *domain.ParticipationDecision `json:"final,omitempty"`
	FirstCall            *InboundModelCall             `json:"first_call,omitempty"`
	ReviewCall           *InboundModelCall             `json:"review_call,omitempty"`
	Generation           *InboundModelCall             `json:"generation,omitempty"`
	TurnRefs             []string                      `json:"turn_refs,omitempty"`
	EvidenceRefs         []string                      `json:"evidence_refs,omitempty"`
	ConflictReasons      []string                      `json:"conflict_reasons,omitempty"`
	ReviewStatus         string                        `json:"review_status,omitempty"`
	FinalStage           string                        `json:"final_stage,omitempty"`
	MemoryHits           int                           `json:"memory_hits"`
	GenerationMemoryHits int                           `json:"generation_memory_hits"`
	LatencyMS            int64                         `json:"latency_ms"`

	RowID             int64        `json:"row_id,string"`
	Outcome           string       `json:"outcome"`
	Reason            string       `json:"reason"`
	Target            string       `json:"target,omitempty"`
	ResponseNeed      string       `json:"response_need,omitempty"`
	Relation          string       `json:"relation,omitempty"`
	ReplyPath         string       `json:"reply_path,omitempty"`
	ConversationState string       `json:"conversation_state,omitempty"`
	TurnKind          string       `json:"turn_kind,omitempty"`
	PreviewStatus     string       `json:"preview_status,omitempty"`
	Reply             string       `json:"reply,omitempty"`
	Usage             access.Usage `json:"-"`
}

type InboundPreview interface {
	EvaluateInbound(context.Context, access.Principal, access.Call, access.Scope, int64, bool) (InboundEvaluation, InboundRecheck, error)
}

type InboundReplyInput struct {
	Identities   []domain.ParticipantIdentity `json:"-"`
	Materials    agent.ReplyMaterials
	MentionNames map[int64]string
	Task         domain.Task
	History      []domain.Message
	BotName      string
	Participant  *domain.ParticipantContext
}

type InboundDispatchGuard func(context.Context, func() error) error

// MessageSearchSource searches text from one explicitly authorized sender.
// MessageSearchSource 仅检索单个已授权发言人在指定会话中的文本。
type MessageSearchSource interface {
	SearchMessages(context.Context, access.Scope, MessageQuery) (MessagePage, error)
}

type MessageQuery struct {
	Keyword string
	Since   time.Time
	Before  int64
}

type MessageMatch struct {
	RowID     int64     `json:"row_id,string"`
	CreatedAt time.Time `json:"created_at"`
	Excerpt   string    `json:"excerpt"`
}

type MessagePage struct {
	Items           []MessageMatch `json:"items"`
	NextBeforeRowID int64          `json:"next_before_row_id,string,omitempty"`
}
