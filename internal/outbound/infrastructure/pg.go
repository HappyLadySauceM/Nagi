// Package infrastructure implements the PostgreSQL outbound delivery ledger.
// outbound/infrastructure 实现基于 PostgreSQL 的出站投递台账。
package infrastructure

import (
	ordering "github.com/HappyLadySauceM/Nagi/internal/conversation/contracts"

	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	scopecontracts "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/db/ent"
	eo "github.com/HappyLadySauceM/Nagi/pkg/db/ent/agentoutboundmessage"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/pkg/db"

	"github.com/HappyLadySauceM/Nagi/internal/outbound/application"
	"github.com/HappyLadySauceM/Nagi/internal/outbound/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/outbound/domain"
)

// Repo is the Ent-backed delivery ledger.
// Repo 是基于 Ent 的投递台账。
type Repo struct {
	pool             *db.Pool
	authorize        gatePermissions
	consentGate      ConsentGate
	memoryReads      memory.DeliveryReadValidator
	observeConfirmed func(context.Context, string)
	checkInteraction func(context.Context, *db.Tx, string, int64) (bool, error)
}

// ConsentGate locks consent state and validates a control dispatch inside MarkSending.
// ConsentGate 在 MarkSending 事务中锁定授权状态并核验控制投递。
type ConsentGate interface {
	LockConsentSend(context.Context, *db.Tx, int64) error
	ValidateConsentSend(context.Context, *db.Tx, int64, string) error
	ValidateConsentReply(context.Context, *db.Tx, int64, string, []memory.ConsentRead) error
}

func (r *Repo) SetDeliveryReadValidator(validator memory.DeliveryReadValidator) {
	r.memoryReads = validator
}

func (r *Repo) SetConsentGate(gate ConsentGate) { r.consentGate = gate }

// SetInteractionLifecycle binds the interaction send guard and confirmed-receipt observer.
// SetInteractionLifecycle 装配交互发送保护与已送达回执观察器。
func (r *Repo) SetInteractionLifecycle(check func(context.Context, *db.Tx, string, int64) (bool, error), observe func(context.Context, string)) {
	r.checkInteraction, r.observeConfirmed = check, observe
}

// NewRepo builds the repository; the pool must not be nil.
// NewRepo 构建仓库；pool 不能为 nil。
func NewRepo(pool *db.Pool) (*Repo, error) {
	if pool == nil {
		return nil, fmt.Errorf("outbound: pool required")
	}
	return &Repo{pool: pool}, nil
}

// Reserve allocates the next sequence and budget for one message in a single
// transaction. The job row is locked first so sequence allocation, budget
// accounting and the delivered check are serialized per job, no matter how many
// runs or workers touch it. A rejected reservation inserts nothing and leaves
// the budget untouched.
// Reserve 在单个事务内为一条消息分配下一个序号与预算。先锁任务行，使序号分配、
// 预算累加与投递检查按任务串行，不受运行或工作器并发影响。
// 被拒绝的预留不插入任何记录，也不占用预算。
func (r *Repo) Reserve(ctx context.Context, in domain.ReserveInput) (domain.Record, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.Record{}, fmt.Errorf("outbound: begin reserve: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if in.ClaimToken == "" {
		return domain.Record{}, ErrLeaseLost
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var sourceKind string
	var sourceTarget int64
	if err := tx.QueryRow(ctx, "SELECT kind,target_id FROM conversations WHERE id=$1 AND bot_id=$2", in.ConversationID, in.BotID).Scan(&sourceKind, &sourceTarget); err != nil {
		return domain.Record{}, err
	}
	if in.TargetKind == "" {
		in.TargetKind = sourceKind
		in.TargetID = sourceTarget
	}
	if (in.TargetKind != "group" && in.TargetKind != "private") || in.TargetID <= 0 {
		return domain.Record{}, fmt.Errorf("outbound: invalid target")
	}
	if in.Action == "" {
		in.Action = "send_" + in.TargetKind + "_msg"
	}
	if in.Payload == "" {
		raw, _ := json.Marshal(map[string]any{"message": in.Text, "segments": []map[string]any{{"type": "text", "data": map[string]string{"text": in.Text}}}})
		in.Payload = string(raw)
	}
	if !json.Valid([]byte(in.Payload)) || len(in.Payload) > 65536 {
		return domain.Record{}, fmt.Errorf("outbound: invalid payload")
	}
	// The repository alone can add recovery evidence to the stored payload.
	// 换手凭据只由仓储追加到持久化载荷。
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(in.Payload), &object) == nil {
		if _, reserved := object["lease_recoveries"]; reserved {
			return domain.Record{}, fmt.Errorf("outbound: invalid payload metadata")
		}
	}
	_, explicitPayload := object["params"]
	if in.ChargeChars == 0 {
		in.ChargeChars = len([]rune(in.Text))
	}
	if in.ChargeChars < 0 {
		return domain.Record{}, fmt.Errorf("outbound: invalid cost")
	}
	reads := memory.ConsentReads(ctx)
	localReads := memory.ReadDependencies(ctx)
	dependencies, err := json.Marshal(localReads)
	if err != nil {
		return domain.Record{}, err
	}
	if len(localReads) > 0 && (r.memoryReads == nil || r.authorize == nil) {
		return domain.Record{}, domain.ErrConsentSendDenied
	}
	derived := len(reads) != 0
	control := in.ToolCallID == "memory_consent_prompt"
	if marker, digest, err := consentMarker(in.Payload); err != nil || marker != derived || (derived && (control || in.ToolCallID == "" || digest != memory.ConsentReadDigest(reads))) {
		return domain.Record{}, domain.ErrConsentSendDenied
	}
	if (derived || control) && r.consentGate == nil {
		return domain.Record{}, domain.ErrConsentSendDenied
	}
	proposals, err := consentProposals(reads)
	if err != nil {
		return domain.Record{}, err
	}
	for _, read := range reads {
		if read.BotID != in.BotID || read.JobID != in.JobID || read.Claim != in.ClaimToken || read.ConversationID != in.ConversationID {
			return domain.Record{}, domain.ErrConsentSendDenied
		}
	}
	encodedProposals, err := json.Marshal(proposals)
	if err != nil {
		return domain.Record{}, err
	}
	if derived || control {
		if err := r.consentGate.LockConsentSend(ctx, tx, in.BotID); err != nil {
			return domain.Record{}, err
		}
	} else if len(localReads) > 0 {
		if err := r.memoryReads.LockDeliveryReads(ctx, tx, in.BotID); err != nil {
			return domain.Record{}, err
		}
	}
	if err := scopecontracts.LockPolicies(ctx, tx, false,
		scopecontracts.PolicyLockKey{BotID: in.BotID, Kind: sourceKind}, scopecontracts.PolicyLockKey{BotID: in.BotID, Kind: in.TargetKind}); err != nil {
		return domain.Record{}, err
	}
	if sourceKind != in.TargetKind || sourceTarget != in.TargetID {
		if _, err := tx.Exec(ctx, `INSERT INTO conversations(id,bot_id,kind,target_id) VALUES(gen_random_uuid(),$1,$2,$3)
 ON CONFLICT(bot_id,kind,target_id) DO NOTHING`, in.BotID, in.TargetKind, in.TargetID); err != nil {
			return domain.Record{}, err
		}
	}
	var sourceLocked bool
	rows, err := tx.Query(ctx, `SELECT id,kind,target_id FROM conversations WHERE bot_id=$1 AND (id=$2 OR (kind=$3 AND target_id=$4) OR id IN (
 SELECT source_conversation_id FROM memory_consent_proposals WHERE bot_id=$1 AND id::text IN (SELECT value FROM jsonb_array_elements_text($5::jsonb))))
 ORDER BY id FOR UPDATE`, in.BotID, in.ConversationID, in.TargetKind, in.TargetID, encodedProposals)
	if err != nil {
		return domain.Record{}, err
	}
	for rows.Next() {
		var id, kind string
		var target int64
		if err := rows.Scan(&id, &kind, &target); err != nil {
			rows.Close()
			return domain.Record{}, err
		}
		if id == in.ConversationID {
			if kind != sourceKind || target != sourceTarget {
				rows.Close()
				return domain.Record{}, errDeliveryScopeChanged
			}
			sourceLocked = true
		}
	}
	if err := rows.Close(); err != nil {
		return domain.Record{}, err
	}
	if err := rows.Err(); err != nil {
		return domain.Record{}, err
	}
	if !sourceLocked {
		return domain.Record{}, domain.ErrRecordNotFound
	}
	var topic int64
	if r.authorize != nil {
		err := tx.QueryRow(ctx, `SELECT t.id FROM message_jobs j
 JOIN group_topic_inputs i ON i.route_id=j.incoming_message_id AND i.conversation_id=$2
 JOIN group_topics t ON (t.id,t.conversation_id)=(i.topic_id,i.conversation_id)
 WHERE j.id=$1 FOR UPDATE OF t`, in.JobID, in.ConversationID).Scan(&topic)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return domain.Record{}, err
		}
	}
	var jobID, inboundID int64
	var source string
	var hasProposal, recalled bool
	if err := tx.QueryRow(ctx, `SELECT j.id,COALESCE(j.incoming_message_id,0),j.source_kind,j.consent_proposal_id IS NOT NULL,j.source_recalled FROM message_jobs j
 LEFT JOIN messages m ON m.id=j.incoming_message_id LEFT JOIN memory_consent_proposals p ON p.id=j.consent_proposal_id
 WHERE j.id=$1 AND COALESCE(m.bot_id,p.bot_id)=$2 AND COALESCE(m.conversation_id,p.source_conversation_id)=$3
 AND j.claim_token=$4::uuid AND j.status='processing' AND NOT j.delivery_continuation AND j.lease_expires_at>clock_timestamp() FOR UPDATE OF j`,
		in.JobID, in.BotID, in.ConversationID, in.ClaimToken).Scan(&jobID, &inboundID, &source, &hasProposal, &recalled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Record{}, fmt.Errorf("outbound: reserve job %d: %w", in.JobID, domain.ErrRecordNotFound)
		}
		return domain.Record{}, fmt.Errorf("outbound: lock job %d: %w", in.JobID, err)
	}
	if recalled {
		return domain.Record{}, &domain.GateError{Reason: ordering.SourceRecalled}
	}
	if control != hasProposal || (control && (source != "memory_consent_prompt" || sourceKind != "group" || in.TargetKind != sourceKind || in.TargetID != sourceTarget)) || (!control && source != "incoming") {
		return domain.Record{}, domain.ErrConsentSendDenied
	}
	strict := derived || control
	currentGroupReply := !strict && sourceKind == "group" && in.TargetKind == sourceKind && in.TargetID == sourceTarget
	var changedSlot bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_outbound_messages old JOIN message_jobs j ON j.id=old.job_id
 WHERE old.job_id=$1 AND old.claim_token IS DISTINCT FROM $2::uuid AND (
 (old.payload @> '{"cross_group_fact":true}'::jsonb AND (NOT $4 OR old.tool_call_id IS DISTINCT FROM $3))
 OR (old.status IN ('sending','sent','unknown') AND $4)
 OR old.error_code='consent_resume_evidence_missing'
 OR ((old.tool_call_id LIKE 'explicit:v1:%' OR old.tool_call_id LIKE 'explicit:consent:v1:%' OR (COALESCE(old.tool_call_id,'') NOT IN ('final','memory_consent_prompt') AND (old.payload ? 'params' OR old.action='qq.send_voice_current')))
  AND NOT ($4 AND old.tool_call_id=$3 AND old.payload @> '{"cross_group_fact":true}'::jsonb)
  AND NOT ($5 AND old.status='cancelled' AND old.error_code=$6 AND old.platform_message_id IS NULL
    AND old.target_kind='group' AND old.target_id=$7 AND old.action IN ('send_msg','send_group_msg')
    AND old.tool_call_id ~ '^explicit:v1:[0-9a-f]{64}(:inputs:[1-9][0-9]*)?$'
    AND old.payload ? 'params' AND NOT (old.payload ? 'cross_group_fact')
    AND NOT (j.reply_input_state @> '{"tool_write":true}')
    AND NOT EXISTS(SELECT 1 FROM messages WHERE outbound_id=old.id)
    AND NOT EXISTS(SELECT 1 FROM agent_outbound_messages written WHERE written.job_id=old.job_id
      AND written.status IN ('sending','sent','unknown','failed'))))))`,
		in.JobID, in.ClaimToken, in.ToolCallID, derived, currentGroupReply, pendingReplyInputCancellation, sourceTarget).Scan(&changedSlot); err != nil {
		return domain.Record{}, err
	}
	if changedSlot {
		return domain.Record{}, domain.ErrConsentSendDenied
	}
	var reusable *domain.Record
	var retryPendingReply, rebindReply bool
	var previousClaim string
	var storedPermit, storedDependencies []byte
	if in.ToolCallID != "" {
		var old domain.Record
		var status, reason string
		var samePayload bool
		err := tx.QueryRow(ctx, `SELECT id::text,sequence,text_content,status,COALESCE(platform_message_id,0),target_kind,target_id,action,payload::text,
 CASE WHEN jsonb_typeof(payload)='object' THEN payload-'lease_recoveries' ELSE payload END=$3::jsonb,
 charge_chars,claim_token::text,COALESCE(error_code,''),send_permit,memory_dependencies FROM agent_outbound_messages
 WHERE job_id=$1 AND tool_call_id=$2 FOR UPDATE`, in.JobID, in.ToolCallID, in.Payload).Scan(&old.ID, &old.Sequence, &old.Text, &status, &old.PlatformMessageID, &old.TargetKind, &old.TargetID, &old.Action, &old.Payload, &samePayload, &old.ChargeChars, &previousClaim, &reason, &storedPermit, &storedDependencies)
		if err == nil {
			retryPendingReply = currentGroupReply && status == string(domain.StatusCancelled) &&
				reason == pendingReplyInputCancellation && old.PlatformMessageID == 0
			rebindReply = retryPendingReply && !explicitPayload
			if old.TargetKind != in.TargetKind || old.TargetID != in.TargetID || old.Action != in.Action ||
				!rebindReply && (old.Text != in.Text || !samePayload || old.ChargeChars != in.ChargeChars) {
				return domain.Record{}, fmt.Errorf("outbound: conflicting tool call")
			}
			if status == string(domain.StatusCancelled) {
				if strict {
					if previousClaim == in.ClaimToken || reason != "lease_expired_prepared_refunded" || old.PlatformMessageID != 0 {
						return domain.Record{}, domain.ErrConsentSendDenied
					}
				} else if reason != "" && reason != "lease_recovered" && !retryPendingReply {
					return domain.Record{}, &domain.TransitionError{RecordID: old.ID, From: domain.StatusCancelled, To: domain.StatusPrepared}
				}
				reusable = &old
			} else {
				if strict && previousClaim != in.ClaimToken {
					return domain.Record{}, domain.ErrConsentSendDenied
				}
				if in.Limits.MinIntervalMS > 0 {
					var last time.Time
					if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(updated_at),'0001-01-01'::timestamptz) FROM agent_outbound_messages WHERE conversation_id=$1 AND id<>$2 AND status IN ('sent','unknown')`, in.ConversationID, old.ID).Scan(&last); err != nil {
						return domain.Record{}, err
					}
					if !last.IsZero() {
						old.NotBefore = last.Add(time.Duration(in.Limits.MinIntervalMS) * time.Millisecond)
					}
				}
				var live bool
				if err := tx.QueryRow(ctx, "SELECT status='processing' AND claim_token=$2::uuid AND lease_expires_at>clock_timestamp() FROM message_jobs WHERE id=$1", in.JobID, in.ClaimToken).Scan(&live); err != nil {
					return domain.Record{}, err
				}
				if !live {
					return domain.Record{}, ErrLeaseLost
				}
				old.ClaimToken = in.ClaimToken
				old.Status = domain.Status(status)
				return old, nil
			}
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return domain.Record{}, err
		}
	}
	var used domain.Usage
	if err := tx.QueryRow(ctx, `SELECT reserved_messages,reserved_chars FROM agent_run_budgets WHERE job_id=$1 FOR UPDATE`, in.JobID).Scan(&used.Messages, &used.Chars); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.Record{}, fmt.Errorf("outbound: read run budget: %w", err)
	}
	if reusable != nil && strict {
		var refunded bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_run_budgets b WHERE b.job_id=$1 AND b.reserved_messages=(SELECT count(*) FROM agent_outbound_messages WHERE job_id=$1 AND status<>'cancelled') AND b.reserved_chars=(SELECT COALESCE(sum(charge_chars),0) FROM agent_outbound_messages WHERE job_id=$1 AND status<>'cancelled')) AND NOT EXISTS(SELECT 1 FROM messages WHERE outbound_id=$2)`, in.JobID, reusable.ID).Scan(&refunded); err != nil {
			return domain.Record{}, err
		}
		if !refunded {
			return domain.Record{}, domain.ErrConsentSendDenied
		}
	}
	if reusable != nil && (control || r.authorize == nil) {
		in.Limits, err = lockCurrentLimits(ctx, tx, in.BotID, sourceKind, sourceTarget, in.Limits)
		if err != nil {
			return domain.Record{}, err
		}
	}
	var permit []byte
	if r.authorize != nil && !control {
		scope := deliveryPolicyScope{botID: in.BotID, sourceID: in.ConversationID, sourceKind: sourceKind, sourceTarget: sourceTarget, targetKind: in.TargetKind, targetID: in.TargetID, hasMemoryReads: len(localReads) > 0, derived: derived}
		if derived {
			if err := lockConsentAuthorization(ctx, tx, scope); err != nil {
				return domain.Record{}, err
			}
		}
		if reusable != nil && !sameReadDependencies(storedDependencies, dependencies) {
			if strict {
				return domain.Record{}, domain.ErrConsentSendDenied
			}
			return denyReservingOriginal(ctx, tx, reusable.ID, in.JobID)
		}
		var limits domain.Limits
		permit, limits, err = r.currentSendingPolicy(ctx, tx, scope, preparedDelivery{topic: topic, input: inboundID, action: in.Action, payload: in.Payload, memoryDependencies: dependencies})
		if err != nil {
			return domain.Record{}, err
		}
		if reusable != nil && !sameSendPermit(storedPermit, permit) {
			if strict {
				return domain.Record{}, domain.ErrConsentSendDenied
			}
			return denyReservingOriginal(ctx, tx, reusable.ID, in.JobID)
		}
		if len(permit) == 0 {
			return domain.Record{}, &domain.GateError{Reason: domain.GateRevoked}
		}
		limits.StopAfterFailure = in.Limits.StopAfterFailure
		in.Limits = limits
	}
	if control {
		in.Limits.MaxMessages = 1
	}
	var stopped bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_outbound_messages WHERE job_id=$1 AND status IN ('failed','unknown','sending')) OR EXISTS(SELECT 1 FROM message_jobs WHERE id=$1 AND delivery_outcome='blocked')`, in.JobID).Scan(&stopped); err != nil {
		return domain.Record{}, err
	}
	if stopped && (in.Limits.StopAfterFailure || sourceKind == "group" && in.TargetKind == "group" && in.TargetID == sourceTarget && in.Action == "send_msg" && !derived) {
		return domain.Record{}, fmt.Errorf("outbound: run stopped after uncertain or failed delivery")
	}
	if in.Limits.MaxPerHour > 0 {
		var hourly int
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM agent_outbound_messages WHERE conversation_id=$1 AND created_at>now()-interval '1 hour' AND status IN ('prepared','sending','sent','unknown')) + (SELECT count(*) FROM messages WHERE conversation_id=$1 AND direction='outgoing' AND outbound_id IS NULL AND sent_status IN ('sent','unknown') AND created_at>now()-interval '1 hour')`, in.ConversationID).Scan(&hourly); err != nil {
			return domain.Record{}, err
		}
		if hourly >= in.Limits.MaxPerHour {
			return domain.Record{}, &domain.BudgetError{Dimension: "hourly_messages", Limit: in.Limits.MaxPerHour, Requested: hourly + 1}
		}
	}
	if err := domain.CheckBudgetChars(in.Limits, used, in.ChargeChars); err != nil {
		return domain.Record{}, err
	}

	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM agent_outbound_messages WHERE job_id = $1`, in.JobID,
	).Scan(&sequence); err != nil {
		return domain.Record{}, fmt.Errorf("outbound: allocate sequence: %w", err)
	}

	record := domain.Record{
		ClaimToken:     in.ClaimToken,
		ID:             uuid.NewString(),
		JobID:          in.JobID,
		ConversationID: in.ConversationID,
		BotID:          in.BotID,
		RunID:          in.RunID,
		Sequence:       sequence,
		ToolCallID:     in.ToolCallID,
		Text:           in.Text,
		TargetKind:     in.TargetKind,
		TargetID:       in.TargetID,
		Action:         in.Action,
		Payload:        in.Payload,
		ChargeChars:    in.ChargeChars,
		Status:         domain.StatusPrepared,
	}
	if reusable != nil {
		record.ID = reusable.ID
		record.Sequence = reusable.Sequence
		updated, err := tx.Exec(ctx, `UPDATE agent_outbound_messages o
 SET status='prepared',platform_message_id=NULL,error_code=NULL,run_id=$2,claim_token=$3::uuid,
     created_at=statement_timestamp(),updated_at=statement_timestamp(),
     text_content=CASE WHEN $6 THEN $7 ELSE o.text_content END,
     charge_chars=CASE WHEN $6 THEN $8 ELSE o.charge_chars END,
     payload=CASE WHEN $6 THEN $9::jsonb WHEN $5 THEN jsonb_set(o.payload,'{lease_recoveries}',
         COALESCE(o.payload->'lease_recoveries','[]'::jsonb) || jsonb_build_array(jsonb_build_object(
             'reason',o.error_code,'refunded_at',o.updated_at,'reserved_at',statement_timestamp(),
             'messages',1,'chars',o.charge_chars,'new_attempt',j.attempts))) ELSE o.payload END
 FROM message_jobs j
 WHERE o.id=$1 AND o.status='cancelled' AND o.claim_token=$4::uuid AND j.id=o.job_id
   AND j.status='processing' AND j.claim_token=$3::uuid AND j.lease_expires_at>clock_timestamp()
   AND (NOT $10 OR (o.error_code=$11 AND o.platform_message_id IS NULL
    AND NOT (j.reply_input_state @> '{"tool_write":true}')
    AND NOT EXISTS(SELECT 1 FROM messages WHERE outbound_id=o.id)
    AND NOT EXISTS(SELECT 1 FROM agent_outbound_messages written WHERE written.job_id=o.job_id
        AND written.status IN ('sending','sent','unknown','failed'))))
   AND (NOT $5 OR (o.error_code='lease_expired_prepared_refunded' AND o.platform_message_id IS NULL
        AND jsonb_typeof(o.payload)='object' AND jsonb_typeof(COALESCE(o.payload->'lease_recoveries','[]'::jsonb))='array'))`,
			record.ID, record.RunID, in.ClaimToken, previousClaim, strict, rebindReply, in.Text, in.ChargeChars, in.Payload, retryPendingReply, pendingReplyInputCancellation)
		if err != nil {
			return domain.Record{}, err
		}
		if updated.RowsAffected() != 1 {
			return domain.Record{}, ErrLeaseLost
		}
		if source == "memory_consent_prompt" {
			if err := r.consentGate.ValidateConsentSend(ctx, tx, in.BotID, record.ID); err != nil {
				return domain.Record{}, err
			}
		}
	} else {
		if _, err := tx.Exec(ctx, `
		INSERT INTO agent_outbound_messages
			(id, job_id, conversation_id, bot_id, run_id, sequence, tool_call_id, text_content, status,claim_token,target_kind,target_id,action,payload,charge_chars,memory_dependencies,send_permit)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, $9,$10::uuid,$11,$12,$13,$14::jsonb,$15,$16::jsonb,$17::jsonb)
	`, record.ID, record.JobID, record.ConversationID, record.BotID, record.RunID,
			record.Sequence, record.ToolCallID, record.Text, string(record.Status), in.ClaimToken, in.TargetKind, in.TargetID, in.Action, in.Payload, in.ChargeChars, string(dependencies), permit,
		); err != nil {
			return domain.Record{}, fmt.Errorf("outbound: insert record: %w", err)
		}

	}

	if derived {
		if err := r.consentGate.ValidateConsentReply(ctx, tx, in.BotID, record.ID, reads); err != nil {
			return domain.Record{}, err
		}
	}
	if record.ToolCallID == "final:part:2" {
		// Only a confirmed first segment permits an independently resumable tail.
		// 仅在首段确认送达后，尾段才能独立续投。
		sealed, err := tx.Exec(ctx, `UPDATE agent_outbound_messages o SET resume_digest=`+resumeDigestSQL+`
 WHERE o.id=$1 AND o.target_kind='group' AND o.action='send_group_msg' AND NOT (o.payload ? 'cross_group_fact')
 AND EXISTS (SELECT 1 FROM agent_outbound_messages first
  JOIN message_jobs j ON j.id=first.job_id
  JOIN messages source ON source.id=j.incoming_message_id
  WHERE first.job_id=o.job_id AND first.tool_call_id='final:part:1'
   AND first.bot_id=o.bot_id AND first.conversation_id=o.conversation_id AND first.target_kind=o.target_kind AND first.target_id=o.target_id
   AND first.action=o.action AND first.status='sent' AND first.platform_message_id<>0
   AND source.platform_message_id<>0
   AND o.payload#>>'{segments,0,type}'='reply' AND first.payload#>>'{segments,0,type}'='reply'
   AND o.payload#>>'{segments,0,data,id}'=source.platform_message_id::text
   AND first.payload#>>'{segments,0,data,id}'=source.platform_message_id::text)`, record.ID)
		if err != nil {
			return domain.Record{}, err
		}
		if sealed.RowsAffected() != 1 {
			return domain.Record{}, domain.ErrInvalidSettlement
		}
	} else if !control && record.ToolCallID != "" && record.ToolCallID != "final" && !strings.HasPrefix(record.ToolCallID, "final:draft:2") {
		if _, err := tx.Exec(ctx, `UPDATE agent_outbound_messages o SET resume_digest=`+resumeDigestSQL+`
 WHERE o.id=$1 AND EXISTS(SELECT 1 FROM message_jobs j JOIN group_topic_inputs i ON i.route_id=j.incoming_message_id WHERE j.id=o.job_id)`, record.ID); err != nil {
			return domain.Record{}, err
		}
	}

	if in.Limits.MinIntervalMS > 0 {
		var last time.Time
		if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(updated_at),'0001-01-01'::timestamptz) FROM agent_outbound_messages WHERE conversation_id=$1 AND id<>$2 AND status IN ('sent','unknown')`, in.ConversationID, record.ID).Scan(&last); err != nil {
			return domain.Record{}, err
		}
		if !last.IsZero() {
			record.NotBefore = last.Add(time.Duration(in.Limits.MinIntervalMS) * time.Millisecond)
		}
	}
	chars := in.ChargeChars
	if _, err := tx.Exec(ctx, `
		INSERT INTO agent_run_budgets (job_id, reserved_messages, reserved_chars)
		VALUES ($1, 1, $2)
		ON CONFLICT (job_id) DO UPDATE SET
			reserved_messages = agent_run_budgets.reserved_messages + 1,
			reserved_chars = agent_run_budgets.reserved_chars + EXCLUDED.reserved_chars,
			updated_at = now()
	`, in.JobID, chars); err != nil {
		return domain.Record{}, fmt.Errorf("outbound: reserve budget: %w", err)
	}

	var live bool
	if err := tx.QueryRow(ctx, "SELECT status='processing' AND claim_token=$2::uuid AND lease_expires_at>clock_timestamp() FROM message_jobs WHERE id=$1", in.JobID, in.ClaimToken).Scan(&live); err != nil {
		return domain.Record{}, err
	}
	if !live {
		return domain.Record{}, ErrLeaseLost
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Record{}, fmt.Errorf("outbound: commit reserve: %w", err)
	}
	return record, nil
}

func sameReadDependencies(stored, current []byte) bool {
	var before, after []memory.ReadDependency
	if len(stored) > 0 && json.Unmarshal(stored, &before) != nil {
		return false
	}
	if json.Unmarshal(current, &after) != nil {
		return false
	}
	if len(before) != len(after) {
		return false
	}
	for i := range before {
		if before[i].ID != after[i].ID || !before[i].UpdatedAt.Equal(after[i].UpdatedAt) || before[i].SourceMessageID != after[i].SourceMessageID {
			return false
		}
	}
	return true
}

func denyReservingOriginal(ctx context.Context, tx *db.Tx, id string, jobID int64) (domain.Record, error) {
	result, err := tx.Exec(ctx, `WITH closed AS (
 UPDATE agent_outbound_messages SET error_code=$3,updated_at=clock_timestamp()
 WHERE id=$1 AND job_id=$2 AND status='cancelled' AND COALESCE(error_code,'') IN ('','lease_recovered') RETURNING job_id
 ) UPDATE message_jobs j SET delivery_outcome='blocked',delivery_reason=$3,denied_count=denied_count+1 FROM closed c WHERE j.id=c.job_id`, id, jobID, domain.GateRevoked)
	if err != nil {
		return domain.Record{}, err
	}
	if result.RowsAffected() != 1 {
		return domain.Record{}, ErrLeaseLost
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Record{}, err
	}
	return domain.Record{}, &domain.GateError{Reason: domain.GateRevoked}
}

// MarkSending advances one prepared record to sending. A record in another
// state reports a transition error so callers never send twice.
// MarkSending 把一条 prepared 记录推进为 sending；状态不符时返回迁移错误，
// 调用方因此不会重复发送。
func (r *Repo) MarkSending(ctx context.Context, id string, claim ...string) error {
	if len(claim) != 1 || claim[0] == "" {
		return ErrLeaseLost
	}
	for {
		err := r.markSending(ctx, id, claim[0])
		if !errors.Is(err, errDeliveryScopeChanged) {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// RememberReceipt persists a known platform result before updating history and the job.
// RememberReceipt 在回写历史和任务前持久保存已知平台回执。
func (r *Repo) RememberReceipt(ctx context.Context, id string, receipt int64, receivedAt time.Time, claim string) error {
	if receipt == 0 || claim == "" {
		return domain.ErrInvalidSettlement
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockDelivery(ctx, tx, id, claim); err != nil {
		return err
	}
	res, err := tx.Exec(ctx, `UPDATE agent_outbound_messages SET platform_message_id=$2,platform_receipt_at=COALESCE(platform_receipt_at,$4) WHERE id=$1 AND status='sending'
 AND claim_token=$3 AND (platform_message_id IS NULL OR platform_message_id=$2)`, id, receipt, claim, receivedAt)
	if err != nil {
		return err
	}
	if res.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return tx.Commit(ctx)
}

// Settle moves one sending record into sent, failed or unknown and stores the
// platform receipt or error code.
// Settle 把一条 sending 记录落定为 sent/failed/unknown，并写入平台回执或错误码。
func (r *Repo) Settle(ctx context.Context, id string, outcome application.Outcome, claim ...string) error {
	if !outcome.Status.Settleable() {
		return domain.ErrInvalidSettlement
	}
	if len(claim) != 1 || claim[0] == "" {
		return ErrLeaseLost
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := r.lockScopedDeliveryConversations(ctx, tx, id); err != nil {
		return err
	}
	if outcome.Status == domain.StatusSent && outcome.PlatformMessageID != 0 {
		var settled bool
		if err := tx.QueryRow(ctx, `SELECT status='sent' AND platform_message_id IS NOT DISTINCT FROM $2::bigint
 AND claim_token=$3::uuid FROM agent_outbound_messages WHERE id=$1`, id, outcome.PlatformMessageID, claim[0]).Scan(&settled); err != nil {
			return err
		}
		if settled {
			return tx.Commit(ctx)
		}
	}
	if err := lockDeliveryJob(ctx, tx, id, claim[0]); err != nil {
		return err
	}
	result, err := tx.Exec(ctx, `UPDATE agent_outbound_messages SET status=$2,platform_message_id=NULLIF($3,0),error_code=NULLIF($4,''),platform_receipt_at=COALESCE(platform_receipt_at,$6),updated_at=clock_timestamp() WHERE id=$1 AND status='sending' AND (platform_message_id IS NULL OR ($2='sent' AND platform_message_id=$3)) AND claim_token=$5::uuid AND EXISTS(SELECT 1 FROM message_jobs j WHERE j.id=agent_outbound_messages.job_id AND j.status='processing' AND j.claim_token=agent_outbound_messages.claim_token AND j.lease_expires_at>clock_timestamp())`, id, string(outcome.Status), outcome.PlatformMessageID, outcome.ErrorCode, claim[0], outcome.ReceiptAt)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		var state string
		if err := tx.QueryRow(ctx, "SELECT status FROM agent_outbound_messages WHERE id=$1", id).Scan(&state); err != nil {
			return err
		}
		return &domain.TransitionError{RecordID: id, From: domain.Status(state), To: outcome.Status}
	}

	// History follows the target conversation's own policy: a disabled or
	// non-storing target must not receive the text or an activity timestamp.
	// 历史写入沿用目标会话自己的策略：停用或不留存的会话不接收正文与活跃时间。
	_, err = tx.Exec(ctx, `INSERT INTO messages(conversation_id,bot_id,direction,platform_message_id,sender_id,text_content,segments,sent_status,outbound_id,created_at,control_kind) SELECT c.id,o.bot_id,'outgoing',o.platform_message_id,o.bot_id,o.text_content,COALESCE(o.payload->'segments','[]'::jsonb),o.status,o.id,o.updated_at,CASE WHEN j.source_kind='memory_consent_prompt' THEN j.source_kind WHEN o.payload @> '{"cross_group_fact":true}'::jsonb THEN 'memory_consent_reply' ELSE '' END FROM agent_outbound_messages o JOIN message_jobs j ON j.id=o.job_id JOIN conversations c ON c.bot_id=o.bot_id AND c.kind=o.target_kind AND c.target_id=o.target_id JOIN LATERAL(SELECT enabled,store_messages FROM scope_policies WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN(c.target_id,0) ORDER BY scope_id DESC LIMIT 1)p ON p.enabled AND p.store_messages WHERE o.id=$1 ON CONFLICT(outbound_id) WHERE outbound_id IS NOT NULL DO NOTHING`, id)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE conversations c SET last_message_at=GREATEST(c.last_message_at,o.updated_at) FROM agent_outbound_messages o JOIN LATERAL(SELECT enabled,store_messages FROM scope_policies WHERE bot_id=o.bot_id AND scope_type=o.target_kind AND scope_id IN(o.target_id,0) ORDER BY scope_id DESC LIMIT 1)p ON p.enabled AND p.store_messages WHERE o.id=$1 AND c.bot_id=o.bot_id AND c.kind=o.target_kind AND c.target_id=o.target_id`, id); err != nil {
		return err
	}

	var job int64
	var continued bool
	if err := tx.QueryRow(ctx, `SELECT j.id,j.delivery_continuation FROM message_jobs j JOIN agent_outbound_messages o ON o.job_id=j.id WHERE o.id=$1 AND j.claim_token=$2::uuid AND j.lease_expires_at>clock_timestamp()`, id, claim[0]).Scan(&job, &continued); err != nil {
		return err
	}
	if outcome.Status == domain.StatusSent && outcome.PlatformMessageID != 0 {
		_, err := tx.Exec(ctx, `UPDATE agent_outbound_messages focus SET focus_consumed_by=sent.id
 FROM agent_outbound_messages sent JOIN messages visible ON visible.outbound_id=sent.id AND visible.control_kind=''
 WHERE sent.id=$1 AND focus.focus_claim_job_id=sent.job_id AND focus.focus_consumed_by IS NULL
 AND visible.conversation_id=focus.conversation_id AND sent.bot_id=focus.bot_id AND sent.target_kind=focus.target_kind AND sent.target_id=focus.target_id
 AND sent.action IN ('send_group_msg','send_msg','qq.send_voice_current')`, id)
		if err != nil {
			return err
		}
	}
	if continued {
		if err := saveContinuationResult(ctx, tx, id); err != nil {
			return err
		}
		if outcome.Status != domain.StatusSent {
			if _, err := tx.Exec(ctx, `UPDATE message_jobs SET delivery_reason=$2 WHERE id=$1 AND delivery_reason<>$3`, job, outcome.ErrorCode, consentEvidenceMissing); err != nil {
				return err
			}
		}
		if err := finishContinuation(ctx, tx, job, claim[0]); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if r.observeConfirmed != nil && outcome.Status == domain.StatusSent && outcome.PlatformMessageID != 0 {
		r.observeConfirmed(ctx, id)
	}
	return nil
}

// HasDelivered reports whether the job already has a sent or unknown record.
// HasDelivered 报告该任务是否已有 sent 或 unknown 记录。
func (r *Repo) HasDelivered(ctx context.Context, jobID int64) (bool, error) {
	return r.pool.Client.AgentOutboundMessage.Query().Where(eo.JobID(jobID), eo.StatusIn("sent", "unknown")).Exist(ctx)
}

// AttachStreamedFocus records a declaration discovered after the first reply
// paragraph was already delivered, under the same scope and source job lease.
// AttachStreamedFocus 将首段已送达后才读到的声明写入原回执，沿用来源会话权限与任务租约。
func (r *Repo) AttachStreamedFocus(ctx context.Context, jobID int64, claim string, focus contracts.InteractionFocus) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var id, text string
	err = tx.QueryRow(ctx, `SELECT id,text_content FROM agent_outbound_messages
 WHERE job_id=$1 AND claim_token=$2::uuid AND tool_call_id='final:part:1' AND status='sent' AND platform_message_id<>0`, jobID, claim).Scan(&id, &text)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	raw, err := json.Marshal(focus)
	if err != nil {
		return err
	}
	if _, ok := contracts.ParseInteractionFocus(raw, text); !ok {
		return nil
	}
	if err := r.lockScopedDelivery(ctx, tx, id, claim); err != nil {
		return err
	}
	result, err := tx.Exec(ctx, `UPDATE agent_outbound_messages o SET payload=jsonb_set(o.payload,'{interaction_focus}',$2::jsonb)
 FROM conversations c JOIN LATERAL (
   SELECT enabled,store_messages,allow_history_read,reply_mode,updated_at FROM scope_policies
   WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id) ORDER BY scope_id DESC LIMIT 1
 ) p ON p.enabled AND p.store_messages AND p.allow_history_read AND p.reply_mode='intent_based'
 JOIN messages h ON h.conversation_id=c.id AND h.bot_id=c.bot_id AND h.sender_id=c.bot_id
  AND h.direction='outgoing' AND h.sent_status='sent' AND h.control_kind=''
 JOIN message_jobs j ON j.id=$4 AND j.source_kind='incoming' AND NOT j.source_recalled
 JOIN messages src ON src.id=j.incoming_message_id AND src.conversation_id=c.id AND src.bot_id=c.bot_id
  AND src.direction='incoming' AND src.control_kind='' AND src.sender_id<>c.bot_id
 WHERE o.id=$1 AND o.conversation_id=c.id AND o.bot_id=c.bot_id AND o.target_kind=c.kind AND o.target_id=c.target_id
  AND (c.kind='group' OR (c.kind='private' AND c.target_id=src.sender_id))
  AND o.status='sent' AND h.outbound_id=o.id AND h.platform_message_id=o.platform_message_id
  AND h.text_content=o.text_content AND h.text_content=$3 AND src.created_at>=p.updated_at
  AND NOT (o.payload ?| ARRAY['interaction_focus','cross_group_fact','consent_read_digest'])
  AND EXISTS(SELECT 1 FROM jsonb_array_elements(h.segments) seg WHERE seg->>'type'='text'
    AND strpos(seg#>>'{data,text}',$2::jsonb->>'anchor')>0)`, id, raw, text, jobID)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if r.observeConfirmed != nil && result.RowsAffected() == 1 {
		r.observeConfirmed(ctx, id)
	}
	return nil
}

// HasDeliveredTo reports whether this job delivered to one conversation target.
// HasDeliveredTo 报告该任务是否已向指定目标会话投递。
func (r *Repo) HasDeliveredTo(ctx context.Context, jobID int64, kind string, targetID int64) (bool, error) {
	return r.pool.Client.AgentOutboundMessage.Query().Where(
		eo.JobID(jobID),
		eo.StatusIn("sent", "unknown"),
		eo.TargetKind(kind),
		eo.TargetID(targetID),
	).Exist(ctx)
}

// ListByJob returns the delivery records of one job in sequence order; the
// admin API uses it to explain what a run actually sent.
// ListByJob 按序号返回某个任务的投递记录；管理 API 用它解释一次运行究竟发了什么。
func (r *Repo) ListByJob(ctx context.Context, jobID int64) ([]domain.Record, error) {
	rows, err := r.pool.Client.AgentOutboundMessage.Query().Where(eo.JobID(jobID)).Order(ent.Asc(eo.FieldSequence)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := []domain.Record{}
	for _, v := range rows {
		record := domain.Record{ID: v.ID.String(), JobID: v.JobID, ConversationID: v.ConversationID.String(), BotID: v.BotID, RunID: v.RunID, Sequence: v.Sequence, Text: v.TextContent, Status: domain.Status(v.Status), ClaimToken: v.ClaimToken.String(), CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt}
		if v.ToolCallID != nil {
			record.ToolCallID = *v.ToolCallID
		}
		if v.PlatformMessageID != nil {
			record.PlatformMessageID = *v.PlatformMessageID
		}
		if v.ErrorCode != nil {
			record.ErrorCode = *v.ErrorCode
		}
		record.PlatformReceiptAt = v.PlatformReceiptAt
		record.TargetKind = v.TargetKind
		record.TargetID = v.TargetID
		record.Action = v.Action
		record.ChargeChars = int(v.ChargeChars)
		raw, err := json.Marshal(v.Payload)
		if err != nil {
			return nil, err
		}
		record.Payload = string(raw)
		out = append(out, record)
	}
	return out, nil
}

// DeliveryError distinguishes successful completion from delivery failure.
// DeliveryError 区分正常完成与投递失败。
func (r *Repo) DeliveryError(ctx context.Context, jobID int64) error {
	var incomplete bool
	if err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_outbound_messages WHERE job_id=$1 AND status NOT IN ('sent','cancelled')) OR EXISTS(SELECT 1 FROM message_jobs WHERE id=$1 AND delivery_outcome='blocked')`, jobID).Scan(&incomplete); err != nil {
		return err
	}
	if incomplete {
		return fmt.Errorf("outbound: incomplete delivery")
	}
	return nil
}

// Cancel atomically cancels a prepared record and releases its run budget.
// Cancel 原子取消 prepared 记录并释放运行预算。
func (r *Repo) Cancel(ctx context.Context, id string, claim ...string) error {
	if len(claim) != 1 || claim[0] == "" {
		return ErrLeaseLost
	}
	return r.cancelPrepared(ctx, id, claim[0], false)
}

const pendingReplyInputCancellation = "reply_inputs_pending"

// CancelPendingReplyInput allows a reply cancelled before writing to be regenerated.
// CancelPendingReplyInput 允许因待处理入站在写入前取消的回复重新生成。
func (r *Repo) CancelPendingReplyInput(ctx context.Context, id, claim string) error {
	return r.cancelPrepared(ctx, id, claim, true)
}

func (r *Repo) cancelPrepared(ctx context.Context, id, claim string, pendingReplyInput bool) error {
	if claim == "" {
		return ErrLeaseLost
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockDelivery(ctx, tx, id, claim); err != nil {
		return err
	}
	var state string
	if err := tx.QueryRow(ctx, "SELECT status FROM agent_outbound_messages WHERE id=$1", id).Scan(&state); err != nil {
		return err
	}
	if state == "cancelled" {
		return nil
	}
	if state != "prepared" {
		return &domain.TransitionError{RecordID: id, From: domain.Status(state), To: domain.StatusCancelled}
	}
	result, err := tx.Exec(ctx, `WITH cancelled AS (
 UPDATE agent_outbound_messages o SET status='cancelled',updated_at=clock_timestamp(),
 error_code=CASE WHEN $3 AND o.platform_message_id IS NULL AND o.target_kind='group' AND NOT (o.payload ? 'cross_group_fact')
  AND (o.action='send_group_msg' AND o.tool_call_id ~ '^final(:part:1|:draft:2)?(:inputs:[1-9][0-9]*)?$' AND NOT (o.payload ? 'params')
   OR o.action IN ('send_msg','send_group_msg') AND o.tool_call_id ~ '^explicit:v1:[0-9a-f]{64}(:inputs:[1-9][0-9]*)?$' AND o.payload ? 'params')
  AND NOT EXISTS(SELECT 1 FROM messages WHERE outbound_id=o.id)
  AND EXISTS(SELECT 1 FROM conversations c WHERE c.id=o.conversation_id AND c.kind='group' AND c.target_id=o.target_id)
  THEN $4 ELSE o.error_code END
 WHERE o.id=$1 AND o.status='prepared' AND o.claim_token=$2::uuid
 AND EXISTS (SELECT 1 FROM message_jobs j WHERE j.id=o.job_id AND j.status='processing' AND j.claim_token=o.claim_token AND j.lease_expires_at>clock_timestamp())
 RETURNING job_id,charge_chars
 ) UPDATE agent_run_budgets b SET reserved_messages=GREATEST(0,reserved_messages-1),reserved_chars=GREATEST(0,reserved_chars-c.charge_chars)
 FROM cancelled c WHERE b.job_id=c.job_id`, id, claim, pendingReplyInput, pendingReplyInputCancellation)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return tx.Commit(ctx)
}

// OwnsJob checks the account boundary before exposing delivery contents.
// OwnsJob 在暴露投递内容前检查账号边界。
func (r *Repo) OwnsJob(ctx context.Context, botID, jobID int64) (bool, error) {
	var owns bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM message_jobs j LEFT JOIN messages m ON m.id=j.incoming_message_id LEFT JOIN memory_consent_proposals p ON p.id=j.consent_proposal_id WHERE j.id=$1 AND COALESCE(m.bot_id,p.bot_id)=$2)`, jobID, botID).Scan(&owns)
	return owns, err
}

// RecordDenied stores an administrative explanation for blocked output.
// RecordDenied 保存输出被阻止时的管理诊断信息。
func (r *Repo) RecordDenied(ctx context.Context, jobID int64, reason string, claim ...string) error {
	if len(claim) != 1 || claim[0] == "" {
		return ErrLeaseLost
	}
	result, err := r.pool.Exec(ctx, `UPDATE message_jobs SET delivery_outcome='blocked',delivery_reason=$2,denied_count=denied_count+1 WHERE id=$1 AND status='processing' AND claim_token=$3::uuid AND lease_expires_at>clock_timestamp()`, jobID, reason, claim[0])
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return nil
}

// RecordRefusal attributes a refused tool call without blocking the job; the
// caller may still answer in the source conversation.
// RecordRefusal 记录被拒绝的工具调用但不阻断任务；调用方仍可回复来源会话。
func (r *Repo) RecordRefusal(ctx context.Context, jobID int64, reason string, claim ...string) error {
	if jobID <= 0 || reason == "" {
		return nil
	}
	if len(claim) != 1 || claim[0] == "" {
		return ErrLeaseLost
	}
	result, err := r.pool.Exec(ctx, `UPDATE message_jobs SET delivery_reason=$2,denied_count=denied_count+1 WHERE id=$1 AND status='processing' AND claim_token=$3::uuid AND lease_expires_at>clock_timestamp()`, jobID, reason, claim[0])
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return nil
}

// RunOutcome reads persisted refusal metadata for the delivery timeline.
// RunOutcome 读取投递时间线所需的持久化拒绝信息。
func (r *Repo) RunOutcome(ctx context.Context, jobID int64) (string, string, int, error) {
	var outcome, reason string
	var count int
	err := r.pool.QueryRow(ctx, `SELECT CASE WHEN delivery_outcome<>'' THEN delivery_outcome WHEN status='failed' THEN 'failed' WHEN status IN ('pending','processing') THEN 'processing' ELSE '' END,CASE WHEN delivery_reason<>'' THEN delivery_reason ELSE COALESCE(last_error_code,'') END,denied_count FROM message_jobs WHERE id=$1`, jobID).Scan(&outcome, &reason, &count)
	return outcome, reason, count, err
}

// ValidateReserved prevents lowered limits from being bypassed during a wait.
// ValidateReserved 防止等待期间下调的额度被旧预留绕过。
func (r *Repo) ValidateReserved(ctx context.Context, id string, limits domain.Limits) error {
	return validateReserved(ctx, r.pool, id, limits)
}

func validateReserved(ctx context.Context, reader interface {
	QueryRow(context.Context, string, ...any) *sql.Row
}, id string, limits domain.Limits) error {
	var sequence, chars, total int
	err := reader.QueryRow(ctx, `SELECT (SELECT count(*) FROM agent_outbound_messages p WHERE p.job_id=o.job_id AND p.sequence<=o.sequence AND p.status<>'cancelled'),o.charge_chars,COALESCE((SELECT sum(p.charge_chars) FROM agent_outbound_messages p WHERE p.job_id=o.job_id AND p.sequence<=o.sequence AND p.status<>'cancelled'),0) FROM agent_outbound_messages o WHERE o.id=$1 AND o.status='prepared'`, id).Scan(&sequence, &chars, &total)
	if err != nil {
		return err
	}
	// Zero means unlimited; only positive limits are enforced.
	// 0 表示不限，只对正数上限做校验。
	if limits.MaxMessages > 0 && sequence > limits.MaxMessages {
		return &domain.BudgetError{Dimension: domain.DimensionMessages, Limit: limits.MaxMessages, Requested: sequence}
	}
	if limits.MaxCharsPerMessage > 0 && chars > limits.MaxCharsPerMessage {
		return &domain.BudgetError{Dimension: domain.DimensionMessageChars, Limit: limits.MaxCharsPerMessage, Requested: chars}
	}
	if limits.MaxTotalChars > 0 && total > limits.MaxTotalChars {
		return &domain.BudgetError{Dimension: domain.DimensionTotalChars, Limit: limits.MaxTotalChars, Requested: total}
	}
	if limits.MaxPerHour > 0 {
		var hourly int
		err := reader.QueryRow(ctx, `SELECT (SELECT count(*) FROM agent_outbound_messages p WHERE p.conversation_id=o.conversation_id AND p.created_at>now()-interval '1 hour' AND p.status IN ('prepared','sending','sent','unknown')) + (SELECT count(*) FROM messages m WHERE m.conversation_id=o.conversation_id AND m.direction='outgoing' AND m.outbound_id IS NULL AND m.sent_status IN ('sent','unknown') AND m.created_at>now()-interval '1 hour') FROM agent_outbound_messages o WHERE o.id=$1`, id).Scan(&hourly)
		if err != nil {
			return err
		}
		if hourly > limits.MaxPerHour {
			return &domain.BudgetError{Dimension: "hourly_messages", Limit: limits.MaxPerHour, Requested: hourly}
		}
	}
	return nil
}
