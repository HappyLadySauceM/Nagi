package contracts

import (
	"context"
	"errors"
	"slices"

	agent "github.com/HappyLadySauceM/Nagi/internal/agent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
)

type ReplyInputCandidate struct {
	Message domain.Message
	JobID   int64
}

type ReplyInputAction string

const (
	ReplyInputSeparate ReplyInputAction = "separate"
	ReplyInputAdd      ReplyInputAction = "add"
	ReplyInputCancel   ReplyInputAction = "cancel"
)

type ReplyInputDecision struct {
	RunID       string
	OriginJobID int64
	OriginRowID int64
	HistoryRows []int64
	Action      ReplyInputAction
	Needs       domain.ReplyNeeds
}

type ReplyInputStore interface {
	StartReplyInputCheck(context.Context, domain.Task) (bool, error)
	FinishReplyInputs(context.Context, domain.Task) error
	DeferReplyInputs(context.Context, domain.Task) (bool, error)
	FenceReplyWrite(context.Context, domain.Task, int) error
	WithReplyInputDisclosure(context.Context, domain.Task, func() error) error
	ReplyInputState(context.Context, domain.Task) ([]domain.Message, domain.ReplyNeeds, error)
	ReplyInputHistory(context.Context, domain.Task) ([]domain.Message, error)
	NextReplyInput(context.Context, domain.Task) (ReplyInputCandidate, error)
}

var ErrReplyInputPolicyChanged = errors.New("intent: reply input policy changed")

// ErrReplyDraftInvalid ends the job after its bounded draft revalidation attempts.
// ErrReplyDraftInvalid 表示回复草稿复核达到上限后结束任务。
var ErrReplyDraftInvalid = errors.New("intent: reply draft evidence invalidated")

// ErrReplyInputDeferred tells the worker that the job released its claim pending another inbound decision.
// ErrReplyInputDeferred 通知工作器任务已释放认领，待另一条入站完成决策后继续。
var ErrReplyInputDeferred = errors.New("intent: deferred until the next reply input is decided")

// ReplyInputCandidatesSQL is shared by job claiming and the locked first-send check.
// ReplyInputCandidatesSQL 由任务领取与加锁后的首次发送检查共用。
const ReplyInputCandidatesSQL = replyInputCandidatesQuery + "$1" + replyInputCandidatesConditions

// RelatedReplyInputSQL selects the same candidate using an outer row as the origin.
// RelatedReplyInputSQL 用外层会话排序行定位原任务并查询同一候选。
const RelatedReplyInputSQL = replyInputCandidatesQuery + "other.job_id" + replyInputCandidatesConditions

const replyInputCandidatesQuery = `
 SELECT later_job.id AS job_id, later.id AS message_id, later.platform_message_id, later.sender_id,
        later.text_content, later.segments, later.created_at
 FROM message_jobs original_job
 JOIN messages original ON original.id=original_job.incoming_message_id
 JOIN messages later ON later.conversation_id=original.conversation_id AND later.bot_id=original.bot_id
   AND later.sender_id=original.sender_id AND later.direction='incoming' AND later.control_kind=''
 JOIN message_jobs later_job ON later_job.incoming_message_id=later.id AND later_job.source_kind='incoming'
 WHERE original_job.id=`

const replyInputCandidatesConditions = ` AND original_job.reply_input_state @> '{"closed":false}'
   AND later.id>(original_job.reply_input_state->>'checked_through')::bigint
   AND COALESCE((` + replyInputPolicyQuery + `original_job.id),false)
   AND later.created_at>=original.created_at AND later.created_at<=original.created_at+interval '90 seconds'
   AND later_job.status IN ('pending','processing') AND NOT later_job.delivery_continuation AND NOT later_job.source_recalled
   AND later_job.attempts=0 AND later_job.last_error_code IS NULL AND later_job.reply_input_state='{}'::jsonb
   AND NOT EXISTS(SELECT 1 FROM intent_interaction_turns t WHERE t.source_message_id=later.id)
   AND NOT EXISTS(SELECT 1 FROM group_topic_inputs next WHERE next.route_id=later.id AND NOT EXISTS(
     SELECT 1 FROM group_topic_inputs head WHERE head.route_id=original.id AND head.topic_id=next.topic_id
   ))
   AND NOT EXISTS (SELECT 1 FROM agent_outbound_messages sent WHERE sent.job_id=original_job.id
    AND sent.status IN ('sending','sent','unknown','failed'))
 ORDER BY later.id`

// ReplyInputPolicySQL fences the source history grant for merged replies.
// ReplyInputPolicySQL 校验合并回复使用的来源历史许可。
const ReplyInputPolicySQL = replyInputPolicyQuery + "$1"

const replyInputPolicyQuery = `
 SELECT p.enabled AND p.store_messages AND p.allow_history_read AND p.reply_mode='intent_based'
   AND p.send_permit_instance::text=source_job.reply_input_state->>'policy_instance'
   AND p.version=(source_job.reply_input_state->>'policy_version')::bigint
 FROM message_jobs source_job
 JOIN messages source ON source.id=source_job.incoming_message_id
 JOIN conversations conversation ON conversation.id=source.conversation_id AND conversation.bot_id=source.bot_id
 JOIN LATERAL (
  SELECT enabled,store_messages,allow_history_read,reply_mode,send_permit_instance,version FROM scope_policies
  WHERE bot_id=conversation.bot_id AND scope_type='group' AND scope_id IN (conversation.target_id,0)
  ORDER BY scope_id DESC LIMIT 1
 ) p ON true WHERE conversation.kind='group'
 AND NOT EXISTS (
  SELECT 1 FROM jsonb_array_elements_text(source_job.reply_input_state->'members') member
  LEFT JOIN message_jobs j ON j.id=member.value::bigint AND j.source_kind='incoming'
   AND j.reply_input_state @> jsonb_build_object('merged_into',source_job.id) AND NOT j.source_recalled
  LEFT JOIN messages m ON m.id=j.incoming_message_id AND m.conversation_id=source.conversation_id
   AND m.bot_id=source.bot_id AND m.sender_id=source.sender_id AND m.direction='incoming' AND m.control_kind=''
  WHERE m.id IS NULL
 ) AND source_job.id=`

type replyDisclosureKey struct{}

func WithReplyInputDisclosure(ctx context.Context, fence func(context.Context, func() error) error) context.Context {
	return context.WithValue(ctx, replyDisclosureKey{}, fence)
}

func ReplyInputDisclosure(ctx context.Context) func(context.Context, func() error) error {
	fence, _ := ctx.Value(replyDisclosureKey{}).(func(context.Context, func() error) error)
	return fence
}

// FinalizeReplyInputsSQL moves the members and origin together. A source QQ
// receipt confirms the logical request. An uncertain write freezes membership.
// FinalizeReplyInputsSQL 同时落定成员和原请求。来源群 QQ 回执确认请求，未知写入冻结归属。
const FinalizeReplyInputsSQL = `
 WITH origin AS MATERIALIZED (
 SELECT j.id,j.reply_input_state, j.status,
  CASE WHEN EXISTS(
   SELECT 1 FROM agent_outbound_messages o JOIN messages m ON m.id=j.incoming_message_id
   JOIN conversations c ON c.id=m.conversation_id
   WHERE o.job_id=j.id AND o.status='sent' AND o.platform_message_id IS NOT NULL AND o.platform_message_id<>0
    AND o.bot_id=c.bot_id AND o.target_kind=c.kind AND o.target_id=c.target_id
  ) THEN 'sent'
  WHEN (j.reply_input_state @> '{"tool_write":true}') OR EXISTS(
   SELECT 1 FROM agent_outbound_messages o WHERE o.job_id=j.id AND o.status IN ('sending','unknown','sent')
  ) THEN 'frozen'
  ELSE 'released' END AS outcome
 FROM message_jobs j
 WHERE j.id=$1 AND j.reply_input_state @> '{"members_pending":true}'
   AND (($2::text<>'' AND j.status='processing' AND j.claim_token::text=$2
       AND j.lease_expires_at>clock_timestamp() AND NOT j.delivery_continuation)
     OR ($2::text='' AND j.status IN ('done','failed','cancelled'))) FOR UPDATE
 ), finalized_members AS (
 UPDATE message_jobs m SET
   status=CASE WHEN origin.outcome='sent' THEN 'done' WHEN origin.outcome='frozen' THEN 'cancelled' ELSE m.status END,
   last_error_code=CASE WHEN origin.outcome='sent' THEN 'merged_into_reply' WHEN origin.outcome='frozen' THEN 'reply_input_replay_frozen' ELSE m.last_error_code END,
   reply_input_state=CASE WHEN origin.outcome='released' THEN jsonb_build_object('released_from',origin.id)
    ELSE m.reply_input_state||jsonb_build_object('outcome',origin.outcome) END,
   updated_at=clock_timestamp()
 FROM origin WHERE m.reply_input_state @> jsonb_build_object('merged_into',origin.id)
   AND origin.reply_input_state->'members' @> jsonb_build_array(m.id) AND m.status='pending'
 ) UPDATE message_jobs root SET reply_input_state=root.reply_input_state||jsonb_build_object(
    'members_pending',false,'closed',true,'outcome',origin.outcome,
    'members',CASE WHEN origin.outcome='released' THEN '[]'::jsonb ELSE root.reply_input_state->'members' END,
    'previous_members',root.reply_input_state->'members')
 FROM origin WHERE root.id=origin.id`

type ReplyPlanSummary struct {
	Participation    string   `json:"participation"`
	ReplyStyle       string   `json:"reply_style"`
	InformationNeeds []string `json:"information_needs,omitempty"`
	CapabilityNeeds  []string `json:"capability_needs,omitempty"`
	TaskBound        bool     `json:"task_bound"`
	MaterialCount    int      `json:"task_material_count"`
}

type ReplyEvidence struct {
	SelectedMemoryIDs     []string                  `json:"selected_memory_ids,omitempty"`
	SubjectMaterials      []agent.ReplySubjectAudit `json:"subject_materials,omitempty"`
	HistoryAllowed        bool                      `json:"history_allowed"`
	HistoryMessages       int                       `json:"history_messages"`
	MemoryAllowed         bool                      `json:"memory_allowed"`
	MemoryQueried         bool                      `json:"memory_queried"`
	MemoryHits            int                       `json:"memory_hits"`
	PersonalMemoryHits    int                       `json:"personal_memory_hits"`
	GroupMemoryHits       int                       `json:"group_memory_hits"`
	MemoryBasis           string                    `json:"memory_basis,omitempty"`
	MessageAliases        []string                  `json:"message_aliases,omitempty"`
	AnswerEvidenceSupport string                    `json:"answer_evidence_support,omitempty"`
}

func ProjectReplyPlan(plan *domain.ReplyPlan) *ReplyPlanSummary {
	return &ReplyPlanSummary{
		Participation: plan.Participation, ReplyStyle: plan.ReplyStyle,
		InformationNeeds: slices.Clone(plan.InformationNeeds), CapabilityNeeds: slices.Clone(plan.CapabilityNeeds),
		TaskBound: plan.Binding != nil || len(plan.TaskMaterials) != 0, MaterialCount: len(plan.TaskMaterials) + len(plan.Supplements),
	}
}

type replyPlanReviewKey struct{}

func WithReplyPlanReview(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, replyPlanReviewKey{}, check)
}

func CheckReplyPlan(ctx context.Context) error {
	if check, ok := ctx.Value(replyPlanReviewKey{}).(func(context.Context) error); ok {
		return check(ctx)
	}
	return nil
}
