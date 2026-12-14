package contracts

import (
	"context"
	"errors"

	agent "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

var (
	ErrInvalidSyntheticCase = errors.New("invalid synthetic case")
	ErrSyntheticUnavailable = errors.New("synthetic preview unavailable")
)

// SyntheticPreview evaluates fictional conversations without interacting with their real counterparts.
// SyntheticPreview 对虚构会话做判定和预览，不接触真实会话。
type SyntheticPreview interface {
	Evaluate(context.Context, SyntheticCase) (SyntheticDecision, error)
	Regression(context.Context, SyntheticRegressionRequest) (SyntheticRegression, error)
	ReplyPreview(context.Context, SyntheticCase) (SyntheticReply, error)
}

type SyntheticCase struct {
	ID     string                 `json:"id"`
	Source string                 `json:"source,omitempty"`
	State  SyntheticDialogueState `json:"state"`
}

type SyntheticDialogueState struct {
	SelfSender           string                   `json:"self_sender"`
	TriggerID            string                   `json:"trigger_id"`
	DecisionAtMS         int64                    `json:"decision_at_ms"`
	ReplyMode            string                   `json:"reply_mode,omitempty"`
	ConversationKind     string                   `json:"conversation_kind,omitempty"`
	AllowProactive       bool                     `json:"allow_proactive,omitempty"`
	AllowHistoryRead     *bool                    `json:"allow_history_read,omitempty"`
	AllowMemoryRead      *bool                    `json:"allow_memory_read,omitempty"`
	Truncated            bool                     `json:"truncated,omitempty"`
	Messages             []SyntheticMessage       `json:"messages"`
	Candidates           []SyntheticTurn          `json:"candidates,omitempty"`
	SyntheticParticipant *SyntheticParticipant    `json:"synthetic_participant,omitempty"`
	SyntheticMemories    []SyntheticSubjectMemory `json:"synthetic_memories,omitempty" jsonschema:"Fictional preferences by input speaker alias"`
}

type SyntheticMessage struct {
	ID               string   `json:"id"`
	Sender           string   `json:"sender"`
	Text             string   `json:"text"`
	AtMS             int64    `json:"at_ms"`
	Bot              bool     `json:"bot,omitempty"`
	ReplyTo          string   `json:"reply_to,omitempty"`
	ReplyToSender    string   `json:"reply_to_sender,omitempty"`
	Mentions         []string `json:"mentions,omitempty"`
	ImageDescription string   `json:"image_description,omitempty"`
}

type SyntheticTurn struct {
	MemorySubjects   []string `json:"memory_subjects,omitempty"`
	ID               string   `json:"id"`
	SourceID         string   `json:"source_id"`
	ReplyID          string   `json:"reply_id"`
	InteractionKind  string   `json:"interaction_kind,omitempty"`
	ExpectedSlots    []string `json:"expected_slots,omitempty"`
	Paused           bool     `json:"paused,omitempty"`
	TaskState        string   `json:"task_state,omitempty"`
	LastActivityAtMS int64    `json:"last_activity_at_ms,omitempty"`
}

type SyntheticParticipant struct {
	DisplayName string            `json:"display_name,omitempty"`
	Memories    []SyntheticMemory `json:"memories,omitempty"`
}

type SyntheticSubjectMemory struct {
	ID         string `json:"id"`
	Subject    string `json:"subject"`
	Kind       string `json:"kind"`
	Value      string `json:"value"`
	Visibility string `json:"visibility"`
}

type SyntheticMemory struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type SyntheticJudgment struct {
	SubjectResolution  domain.SubjectResolution      `json:"subject_resolution,omitempty"`
	MemorySubjects     []string                      `json:"memory_subjects,omitempty"`
	MentionRoles       map[string]domain.MentionRole `json:"mention_roles,omitempty"`
	Addressee          string                        `json:"addressee"`
	Relation           string                        `json:"relation"`
	ResponseNeed       string                        `json:"response_need"`
	ReplyPath          string                        `json:"reply_path"`
	Control            string                        `json:"control"`
	EvidenceMessageIDs []string                      `json:"evidence_message_ids,omitempty"`
}

type SyntheticModelCall struct {
	Model        string `json:"model,omitempty"`
	Protocol     string `json:"protocol,omitempty"`
	Requests     int    `json:"requests"`
	InputTokens  *int64 `json:"input_tokens"`
	OutputTokens *int64 `json:"output_tokens"`
	LatencyMS    int64  `json:"latency_ms"`
	Failure      string `json:"failure,omitempty"`
}

type SyntheticDecision struct {
	SubjectResolution  string                        `json:"subject_resolution,omitempty"`
	MemorySubjects     []string                      `json:"memory_subjects,omitempty"`
	MentionRoles       map[string]domain.MentionRole `json:"mention_roles,omitempty"`
	ReplyPlan          *ReplyPlanSummary             `json:"reply_plan,omitempty"`
	DialogueAction     *DialogueAction               `json:"dialogue_action,omitempty"`
	First              *SyntheticJudgment            `json:"first,omitempty"`
	Review             *SyntheticJudgment            `json:"review,omitempty"`
	Final              *SyntheticJudgment            `json:"final,omitempty"`
	FinalStage         string                        `json:"final_stage,omitempty"`
	ConversationState  string                        `json:"conversation_state,omitempty"`
	ReviewEvidence     []string                      `json:"review_evidence_message_ids,omitempty"`
	DecisionSource     string                        `json:"decision_source,omitempty"`
	ConflictReasons    []string                      `json:"conflict_reasons,omitempty"`
	ReviewStatus       string                        `json:"review_status,omitempty"`
	ReviewVeto         string                        `json:"review_veto,omitempty"`
	ResponseObligation string                        `json:"response_obligation,omitempty"`
	ObligationRefs     []string                      `json:"obligation_refs,omitempty"`
	ObligationBlock    string                        `json:"obligation_block,omitempty"`
	ReplyPath          string                        `json:"reply_path,omitempty"`
	BoundSourceID      string                        `json:"bound_source_id,omitempty"`
	BoundReplyID       string                        `json:"bound_reply_id,omitempty"`
	FirstOutcome       string                        `json:"first_outcome,omitempty"`
	MemoryHits         int                           `json:"memory_hits"`
	FirstCall          *SyntheticModelCall           `json:"first_call,omitempty"`
	ReviewCall         *SyntheticModelCall           `json:"review_call,omitempty"`
	LatencyMS          int64                         `json:"latency_ms"`
	Failure            string                        `json:"failure,omitempty"`
	ToolLimit          string                        `json:"tool_limit,omitempty"`

	ID                 string   `json:"id"`
	Status             string   `json:"status"`
	Outcome            string   `json:"outcome"`
	Reason             string   `json:"reason,omitempty"`
	Target             string   `json:"target,omitempty"`
	ResponseNeed       string   `json:"response_need,omitempty"`
	FocusRelation      string   `json:"focus_relation,omitempty"`
	FocusCandidateID   string   `json:"focus_candidate_id,omitempty"`
	EvidenceMessageIDs []string `json:"evidence_message_ids,omitempty"`
	ModelRequests      int      `json:"model_requests"`
	VerificationUsed   bool     `json:"verification_used"`
}

type SyntheticReply struct {
	ReplyEvidence *ReplyEvidence      `json:"reply_evidence,omitempty"`
	Decision      SyntheticDecision   `json:"decision"`
	Status        string              `json:"status"`
	ToolLimit     string              `json:"tool_limit,omitempty"`
	Generation    *SyntheticModelCall `json:"generation,omitempty"`
	Text          string              `json:"text,omitempty"`
}

type SyntheticRegressionRequest struct {
	Dataset string          `json:"dataset,omitempty"`
	Cases   []SyntheticCase `json:"cases,omitempty"`
}

// SyntheticReplyInput carries only authorized, already projected context into text generation.
// SyntheticReplyInput 只把经过授权和投影的上下文交给文本生成。
type SyntheticReplyInput struct {
	Materials         agent.ReplyMaterials
	SelectedMemoryIDs []string
	Task              domain.Task
	History           []domain.Message
	Participant       *SyntheticParticipant
	BotName           string
	ImageDescription  string
	MentionNames      map[int64]string
}

type SyntheticGenerated struct {
	Text string
	Call SyntheticModelCall
}

type SyntheticRegressionScore struct {
	Matched int `json:"matched"`
	Total   int `json:"total"`
}

type SyntheticRegression struct {
	Score       *SyntheticRegressionScore `json:"score,omitempty"`
	Dataset     string                    `json:"dataset,omitempty"`
	Results     []SyntheticDecision       `json:"results"`
	Valid       int                       `json:"valid"`
	Failed      int                       `json:"failed"`
	Corrections int                       `json:"corrections"`
}

type syntheticDispatchCheckKey struct{}

// WithSyntheticDispatchCheck carries the audited caller's authorization into model dispatch.
// WithSyntheticDispatchCheck 把已审计调用方的授权复核传给模型分发。
func WithSyntheticDispatchCheck(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, syntheticDispatchCheckKey{}, check)
}

func SyntheticDispatchCheck(ctx context.Context) func(context.Context) error {
	check, _ := ctx.Value(syntheticDispatchCheckKey{}).(func(context.Context) error)
	return check
}
