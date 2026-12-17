package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"

	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

// ListAuthorizedScopes returns conversations whose effective policy currently
// authorizes extraction and whose stamped messages still need jobs.
// ListAuthorizedScopes 返回当前有效策略仍授权提取、且带授权戳消息尚未建任务的会话。
func (r *Repo) ListAuthorizedScopes(ctx context.Context, limit int) ([]domain.ExtractionScope, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("memory: extraction scan limit must be positive")
	}
	// The event expression mirrors ResolveMemoryAuthorization: an independent
	// policy wins; without one, the deleted policy's removed generation
	// participates before falling back to the template generation.
	// 事件表达式与 ResolveMemoryAuthorization 一致：独立策略优先；没有独立策略时，
	// 被删除策略的 removed 代际先参与比较，再回落到模板代际。
	rows, err := r.pool.Query(ctx, `
		SELECT resolved.bot_id, resolved.conversation_id, resolved.scope_type, resolved.scope_id, resolved.event_id
		FROM (
			SELECT c.bot_id, c.id::text AS conversation_id, c.kind AS scope_type, c.target_id AS scope_id,
				c.last_message_at,
				CASE
					WHEN dp.bot_id IS NOT NULL THEN
						CASE WHEN dp.memory_authorization_event_id > 0 THEN dp.memory_authorization_event_id
							ELSE COALESCE((SELECT MAX(de.id) FROM scope_memory_authorization_events de WHERE de.bot_id=c.bot_id AND de.scope_type=c.kind AND de.scope_id=c.target_id), 0)
						END
					ELSE GREATEST(
						COALESCE((SELECT MAX(dr.id) FROM scope_memory_authorization_events dr WHERE dr.bot_id=c.bot_id AND dr.scope_type=c.kind AND dr.scope_id=c.target_id AND dr.event_kind='removed'), 0),
						CASE
							WHEN tp.bot_id IS NOT NULL AND tp.memory_authorization_event_id > 0 THEN tp.memory_authorization_event_id
							WHEN tp.bot_id IS NOT NULL THEN COALESCE((SELECT MAX(te.id) FROM scope_memory_authorization_events te WHERE te.bot_id=c.bot_id AND te.scope_type=c.kind AND te.scope_id=0), 0)
							ELSE COALESCE((SELECT MAX(tr.id) FROM scope_memory_authorization_events tr WHERE tr.bot_id=c.bot_id AND tr.scope_type=c.kind AND tr.scope_id=0 AND tr.event_kind='removed'), 0)
						END
					)
				END AS event_id,
				COALESCE(dp.enabled, tp.enabled, false) AS enabled,
				COALESCE(dp.store_messages, tp.store_messages, true) AS store_messages,
				COALESCE(dp.allow_memory_write, tp.allow_memory_write, false) AS allow_memory_write
			FROM conversations c
			LEFT JOIN scope_policies dp
				ON dp.bot_id=c.bot_id AND dp.scope_type=c.kind AND dp.scope_id=c.target_id
			LEFT JOIN scope_policies tp
				ON tp.bot_id=c.bot_id AND tp.scope_type=c.kind AND tp.scope_id=0
		) resolved
		JOIN scope_memory_authorization_events e ON e.id=resolved.event_id
		WHERE resolved.enabled AND resolved.store_messages AND resolved.allow_memory_write
			AND e.authorized=true
			AND EXISTS (
				SELECT 1 FROM messages m JOIN conversations c ON c.id=m.conversation_id
				WHERE m.bot_id=resolved.bot_id AND m.conversation_id=resolved.conversation_id::uuid AND `+eligibleExtractionMessageSQL+`
					AND m.memory_authorization_event_id=e.id
					AND NOT EXISTS (SELECT 1 FROM memory_extraction_jobs j WHERE j.message_id=m.id)
			)
		ORDER BY COALESCE(resolved.last_message_at<(SELECT applied_at FROM schema_migrations WHERE version=20261214190000),true),
			COALESCE(resolved.last_message_at>=statement_timestamp()-interval '5 minutes',false) DESC,
			resolved.last_message_at NULLS LAST, resolved.conversation_id
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.ExtractionScope, 0)
	for rows.Next() {
		var item domain.ExtractionScope
		if err := rows.Scan(&item.BotID, &item.ConversationID, &item.ScopeType, &item.ScopeID, &item.AuthorizationEventID); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// CreateExtractionJobs creates one durable job per message under the current
// authorization generation. Jobs wait MaxWait before becoming claimable so
// nearby messages can be coalesced into one model call.
// CreateExtractionJobs 在当前授权代际下为每条消息建立持久任务。任务等待
// MaxWait 后才可认领，使相邻消息能合并为一次模型调用。
func (r *Repo) CreateExtractionJobs(ctx context.Context, scope domain.ExtractionScope, messages []domain.ExtractionSourceMessage, maxWait time.Duration, schedule ...domain.ExtractionSchedule) (int, error) {
	var settings domain.ExtractionSchedule
	if len(schedule) > 0 {
		settings = schedule[0]
	}
	if len(messages) == 0 {
		return 0, nil
	}
	if maxWait < 0 {
		return 0, fmt.Errorf("memory: extraction max wait must not be negative")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if allowed, err := lockExtractionSettings(ctx, tx, settings.Revision); err != nil || !allowed {
		return 0, err
	}
	// Lock the conversation row before the authorization lock. Ingest upserts
	// the conversation and then stamps authorization in the same transaction, so
	// both paths must use conversation -> authorization order to avoid a
	// cross-transaction deadlock.
	// 先锁会话行再取授权锁；Ingest 在同一事务内先锁会话、后盖章，
	// 两条路径保持 conversation -> authorization 的统一顺序以避免死锁。
	var lockedBotID, lockedTargetID int64
	var lockedScopeType string
	if err := tx.QueryRow(ctx, `SELECT bot_id, kind, target_id FROM conversations WHERE id=$1::uuid FOR UPDATE`, scope.ConversationID).Scan(&lockedBotID, &lockedScopeType, &lockedTargetID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	if lockedBotID != scope.BotID || lockedScopeType != scope.ScopeType || lockedTargetID != scope.ScopeID {
		return 0, nil
	}
	if err := scopeinfra.LockMemoryAuthorization(ctx, tx, scope.BotID, scope.ScopeType, scope.ScopeID); err != nil {
		return 0, err
	}
	currentEventID, authorized, err := scopeinfra.ResolveMemoryAuthorizationInTx(ctx, tx, scope.BotID, scope.ScopeType, scope.ScopeID)
	if err != nil {
		return 0, err
	}
	if !authorized || currentEventID != scope.AuthorizationEventID {
		return 0, nil
	}
	created := 0
	maxMessageID := int64(0)
	for _, message := range messages {
		if message.AuthorizationEventID != currentEventID || message.BotID != scope.BotID {
			continue
		}
		if message.ID > maxMessageID {
			maxMessageID = message.ID
		}
		result, err := tx.Exec(ctx, `
			INSERT INTO memory_extraction_jobs
				(id, bot_id, conversation_id, scope_type, scope_id, message_id,
				 authorization_event_id, status, next_run_at)
			SELECT $1,$2,$3::uuid,$4,$5,m.id,$7,'pending',clock_timestamp()+make_interval(secs=>$8)
			FROM messages m JOIN conversations c ON c.id=m.conversation_id
			WHERE m.id=$6 AND m.bot_id=$2 AND m.conversation_id=$3::uuid
				AND m.memory_authorization_event_id=$7 AND `+eligibleExtractionMessageSQL+`
			ON CONFLICT DO NOTHING`,
			uuid.NewString(), scope.BotID, scope.ConversationID, scope.ScopeType, scope.ScopeID,
			message.ID, currentEventID, maxWait.Seconds())
		if err != nil {
			return 0, err
		}
		created += int(result.RowsAffected())
	}
	if created > 0 && maxWait >= time.Minute {
		if err := scheduleTopic(ctx, tx, scope, maxWait, settings.Prompt); err != nil {
			return 0, err
		}
	}
	if maxMessageID > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO memory_extraction_cursors
				(bot_id, conversation_id, last_message_id, last_authorization_event_id, last_scanned_at)
			VALUES ($1,$2::uuid,$3,$4,clock_timestamp())
			ON CONFLICT (bot_id, conversation_id) DO UPDATE SET
				last_message_id=GREATEST(memory_extraction_cursors.last_message_id, EXCLUDED.last_message_id),
				last_authorization_event_id=EXCLUDED.last_authorization_event_id,
				last_scanned_at=clock_timestamp(),
				updated_at=clock_timestamp()`,
			scope.BotID, scope.ConversationID, maxMessageID, currentEventID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return created, nil
}

var extractionPriorAuthorTextSQL = `to_jsonb(ARRAY(
	SELECT left(prior.text_content,160) FROM messages prior
	WHERE prior.bot_id=m.bot_id AND prior.conversation_id=m.conversation_id AND prior.sender_id=m.sender_id
	AND prior.memory_authorization_event_id=m.memory_authorization_event_id
	AND (prior.created_at,prior.id)<(m.created_at,m.id) AND prior.created_at>=m.created_at-interval '2 minutes'
	AND ` + strings.ReplaceAll(eligibleExtractionMessageSQL, "m.", "prior.") + `
	ORDER BY prior.created_at DESC,prior.id DESC LIMIT 2
))`

// ClaimReadyExtractionBatch claims one bounded, per-conversation batch. The
// authorization lock is acquired before the conversation/job locks; when the
// effective generation changed, pending jobs are cancelled instead of run.
// ClaimReadyExtractionBatch 认领一个有界、按会话隔离的批次。先取得授权锁，
// 再锁定会话与任务；有效代际变化时取消待处理任务而不是继续执行。
func (r *Repo) ClaimReadyExtractionBatch(ctx context.Context, options domain.ExtractionClaimOptions) (domain.ExtractionBatch, bool, error) {
	if options.Lease <= 0 {
		return domain.ExtractionBatch{}, false, fmt.Errorf("memory: invalid extraction claim options")
	}
	if allowed, err := r.prepareExtractionClaim(ctx, options); err != nil || !allowed {
		return domain.ExtractionBatch{}, false, err
	}
	var conversationID string
	var botID, targetID int64
	var scopeType string
	var historical bool
	var headSnapshot []byte
	err := r.pool.QueryRow(ctx, `
		WITH historical_active AS MATERIALIZED (
			SELECT EXISTS(
				SELECT 1 FROM memory_extraction_jobs j JOIN messages m ON m.id=j.message_id
				WHERE j.status='processing' AND j.lease_expires_at>clock_timestamp()
					AND `+historicalExtractionMessageSQL+`
			) AS busy
		)
		SELECT c.id::text, c.bot_id, c.kind, c.target_id, ready.historical,ready.extraction_payload
		FROM conversations c
		JOIN LATERAL (
			SELECT j.extraction_payload,j.expedited, `+historicalExtractionMessageSQL+` AS historical, m.created_at>=statement_timestamp()-interval '5 minutes' AND j.manual_retries=0 AS recent,
				j.next_run_at
			FROM memory_extraction_jobs j
			JOIN messages m ON m.id=j.message_id
			WHERE j.conversation_id=c.id AND j.status='pending' AND j.next_run_at<=clock_timestamp()
				AND `+eligibleExtractionMessageSQL+`
				AND (NOT `+historicalExtractionMessageSQL+` OR NOT (SELECT busy FROM historical_active))
				AND ($1<=0 OR (CASE WHEN j.learning_report->>'mode'='social' THEN j.round_attempts ELSE j.attempts END)<$1 OR ((j.manual_retries>0 OR j.last_error_code IN ('legacy_recovery','social_backfill')) AND j.round_attempts=0))
			ORDER BY historical, j.expedited DESC, recent DESC, j.next_run_at, j.id
			LIMIT 1
		) ready ON true
		WHERE NOT EXISTS (
			SELECT 1 FROM memory_extraction_jobs busy
			WHERE busy.conversation_id=c.id AND busy.status='processing'
		)
		ORDER BY ready.historical, ready.expedited DESC, ready.recent DESC, ready.next_run_at, c.id
		LIMIT 1`, options.MaxAttempts).Scan(&conversationID, &botID, &scopeType, &targetID, &historical, &headSnapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ExtractionBatch{}, false, nil
	}
	if err != nil {
		return domain.ExtractionBatch{}, false, err
	}

	scope := domain.ExtractionScope{BotID: botID, ConversationID: conversationID, ScopeType: scopeType, ScopeID: targetID}
	var planned *domain.ExtractionPrompt
	if options.ResolvePrompt != nil {
		var snapshot *domain.PromptSnapshot
		if len(headSnapshot) > 0 {
			decoded, err := decodePromptSnapshot(headSnapshot)
			if err != nil {
				return domain.ExtractionBatch{}, false, err
			}
			snapshot = &decoded
		}
		// Resolve before locking the queue. The provider may need another database connection.
		// 提示词服务可能需要数据库连接，在队列加锁前解析。
		if prompt, err := options.ResolvePrompt(ctx, domain.ExtractionRequest{Scope: scope, BotName: options.BotName, PromptSnapshot: snapshot}); err == nil {
			planned = &prompt
		}
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.ExtractionBatch{}, false, err
	}
	defer tx.Rollback(ctx)
	if allowed, err := lockExtractionSettings(ctx, tx, options.SettingsRevision); err != nil || !allowed {
		return domain.ExtractionBatch{}, false, err
	}
	// Serialize claims for the single historical slot across worker processes.
	// 跨进程串行化历史批次的认领，确保同一时间最多处理一个历史批次。
	if historical {
		var locked, active bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('nagi:memory:historical-extraction',0))`).Scan(&locked); err != nil || !locked {
			return domain.ExtractionBatch{}, false, err
		}
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM memory_extraction_jobs j JOIN messages m ON m.id=j.message_id
				WHERE j.status='processing' AND j.lease_expires_at>clock_timestamp()
					AND `+historicalExtractionMessageSQL+`
			)`).Scan(&active); err != nil || active {
			return domain.ExtractionBatch{}, false, err
		}
	}
	// Lock the conversation row before the authorization lock. Ingest upserts
	// the conversation and then stamps authorization in the same transaction, so
	// both paths must use conversation -> authorization order to avoid a
	// cross-transaction deadlock.
	// 先锁会话行再取授权锁；Ingest 在同一事务内先锁会话、后盖章，
	// 两条路径保持 conversation -> authorization 的统一顺序以避免死锁。
	var lockedBotID, lockedTargetID int64
	var lockedScopeType string
	err = tx.QueryRow(ctx, `SELECT bot_id, kind, target_id FROM conversations WHERE id=$1::uuid FOR UPDATE`, conversationID).Scan(&lockedBotID, &lockedScopeType, &lockedTargetID)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ExtractionBatch{}, false, nil
	}
	if err != nil {
		return domain.ExtractionBatch{}, false, err
	}
	if lockedBotID != botID || lockedScopeType != scopeType || lockedTargetID != targetID {
		return domain.ExtractionBatch{}, false, nil
	}
	if err := scopeinfra.LockMemoryAuthorization(ctx, tx, botID, scopeType, targetID); err != nil {
		return domain.ExtractionBatch{}, false, err
	}
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM memory_extraction_jobs WHERE conversation_id=$1::uuid AND status='processing')`, conversationID).Scan(&busy); err != nil {
		return domain.ExtractionBatch{}, false, err
	}
	if busy {
		return domain.ExtractionBatch{}, false, nil
	}
	if lockedBotID != botID || lockedScopeType != scopeType || lockedTargetID != targetID {
		return domain.ExtractionBatch{}, false, nil
	}
	currentEventID, authorized, err := scopeinfra.ResolveMemoryAuthorizationInTx(ctx, tx, botID, scopeType, targetID)
	if err != nil {
		return domain.ExtractionBatch{}, false, err
	}
	if !authorized || currentEventID == 0 {
		if _, err := tx.Exec(ctx, `UPDATE memory_extraction_jobs SET status='cancelled', claim_token=NULL, lease_expires_at=NULL, last_error_code='authorization_changed', updated_at=clock_timestamp() WHERE conversation_id=$1::uuid AND status='pending'`, conversationID); err != nil {
			return domain.ExtractionBatch{}, false, err
		}
		if err := tx.Commit(ctx); err != nil {
			return domain.ExtractionBatch{}, false, err
		}
		return domain.ExtractionBatch{}, false, nil
	}
	// A stale pending job from an older authorization generation must not make
	// this conversation the permanent head of the claim queue.
	// 旧授权代际的待处理任务不能沉淀为认领队列的永久队首。
	if _, err := tx.Exec(ctx, `UPDATE memory_extraction_jobs SET status='cancelled', claim_token=NULL, lease_expires_at=NULL, last_error_code='authorization_changed', updated_at=clock_timestamp() WHERE conversation_id=$1::uuid AND status='pending' AND authorization_event_id<>$2`, conversationID, currentEventID); err != nil {
		return domain.ExtractionBatch{}, false, err
	}

	scope.AuthorizationEventID = currentEventID
	if options.TokenBudget <= 0 {
		options.TokenBudget = 4096
	}
	budget, profile, err := learningBudget(ctx, tx, scope, options.TokenBudget)
	if err != nil {
		return domain.ExtractionBatch{}, false, err
	}
	// Keep one claimed batch homogeneous: jobs with a stored prompt snapshot and
	// newly created jobs without one must never be mixed, otherwise a retried
	// job and a fresh job in the same conversation would block each other on
	// every claim. The highest-priority ready job defines the batch.
	// 同一批任务必须保持快照同质：已固定快照的重试任务与新建无快照任务不能混批，
	// 否则同一会话中的两者会反复互相卡住；由优先级最高的就绪任务确定本批。
	rows, err := tx.Query(ctx, `
		WITH head AS (
			SELECT j.expedited,j.extraction_payload, j.manual_retries>0 AS manual,coalesce(j.learning_report->>'mode','') AS mode,`+historicalExtractionMessageSQL+` AS historical
			FROM memory_extraction_jobs j JOIN messages m ON m.id=j.message_id AND m.memory_authorization_event_id=$2
			JOIN conversations c ON c.id=m.conversation_id
			WHERE j.conversation_id=$1::uuid AND j.authorization_event_id=$2 AND j.status='pending'
				AND j.next_run_at<=clock_timestamp() AND `+eligibleExtractionMessageSQL+`
				AND `+historicalExtractionMessageSQL+`=$5
				AND ($4<=0 OR (CASE WHEN j.learning_report->>'mode'='social' THEN j.round_attempts ELSE j.attempts END)<$4 OR ((j.manual_retries>0 OR j.last_error_code IN ('legacy_recovery','social_backfill')) AND j.round_attempts=0))
			ORDER BY historical, j.expedited DESC, (m.created_at>=statement_timestamp()-interval '5 minutes' AND j.manual_retries=0) DESC,
				j.next_run_at,j.id
			LIMIT 1
		)
		SELECT j.id::text, j.bot_id, j.conversation_id::text, j.scope_type, j.scope_id,
			j.message_id, j.authorization_event_id, j.status, j.attempts, j.round_attempts,
			j.next_run_at, COALESCE(j.last_error_code, ''), j.manual_retries,
			j.created_at, j.updated_at, j.extraction_payload,head.mode='social', coalesce((j.learning_report->>'retry_tokens')::int,0),
			m.id, m.sender_id, m.text_content, m.created_at,coalesce(m.platform_message_id,0),
 `+learningMetadataSQL+`,
			m.created_at >= (SELECT applied_at FROM schema_migrations WHERE version=20261206170000),
			j.scope_type='group' AND EXISTS (
				SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(m.segments)='array' THEN m.segments ELSE '[]'::jsonb END) part
				WHERE part->>'type'='at' AND part#>>'{data,qq}' NOT IN (m.bot_id::text,m.sender_id::text,'all')
			), `+extractionPriorAuthorTextSQL+`
		FROM memory_extraction_jobs j
		JOIN messages m ON m.id=j.message_id
		JOIN conversations c ON c.id=m.conversation_id
		JOIN head ON head.manual=(j.manual_retries>0) AND head.mode=coalesce(j.learning_report->>'mode','') AND head.expedited=j.expedited AND head.extraction_payload IS NOT DISTINCT FROM j.extraction_payload
			AND head.historical=`+historicalExtractionMessageSQL+`
		WHERE j.conversation_id=$1::uuid
			AND j.authorization_event_id=$2
			AND j.status='pending' AND j.next_run_at<=clock_timestamp()
			AND ($4<=0 OR (CASE WHEN j.learning_report->>'mode'='social' THEN j.round_attempts ELSE j.attempts END)<$4 OR ((j.manual_retries>0 OR j.last_error_code IN ('legacy_recovery','social_backfill')) AND j.round_attempts=0))
			AND m.memory_authorization_event_id=$2 AND `+eligibleExtractionMessageSQL+`
		ORDER BY (m.created_at>=statement_timestamp()-interval '5 minutes' AND j.manual_retries=0) DESC, m.created_at, m.id
		LIMIT $3
		FOR UPDATE OF j`, conversationID, currentEventID, budget, options.MaxAttempts, historical)
	if err != nil {
		return domain.ExtractionBatch{}, false, err
	}
	var jobs []domain.ExtractionJob
	var messages []domain.ExtractionSourceMessage
	input := sourceInput(scope)
	var plan learningInput
	var base, sourceTokens int
	for rows.Next() {
		var job domain.ExtractionJob
		var retryTokens int
		var message domain.ExtractionSourceMessage
		var messageID sql.NullInt64
		var promptPayload []byte
		if err := rows.Scan(&job.ID, &job.BotID, &job.ConversationID, &job.ScopeType, &job.ScopeID,
			&messageID, &job.AuthorizationEventID, &job.Status, &job.Attempts, &job.RoundAttempts,
			&job.NextRunAt, &job.LastErrorCode, &job.ManualRetries, &job.CreatedAt, &job.UpdatedAt,
			&promptPayload, &job.SocialOnly, &retryTokens, &message.ID, &message.SenderID, &message.Text, &message.CreatedAt, &message.PlatformID, &message.Images, &message.References, &message.ProfileLearning, &message.HasForeignMention, db.JSON(&message.PriorAuthorText)); err != nil {
			rows.Close()
			return domain.ExtractionBatch{}, false, err
		}
		if !messageID.Valid {
			continue
		}
		job.MessageID = messageID.Int64
		if len(promptPayload) > 0 {
			snapshot, err := decodePromptSnapshot(promptPayload)
			if err != nil {
				rows.Close()
				return domain.ExtractionBatch{}, false, err
			}
			job.PromptSnapshot = &snapshot
		}
		message.BotID = botID
		message.ConversationID = conversationID
		message.ScopeType = scopeType
		message.ScopeID = targetID
		message.AuthorizationEventID = currentEventID
		if len(jobs) == 0 {
			var prompt domain.ExtractionPrompt
			if !reflect.DeepEqual(headSnapshot, promptPayload) {
				planned = nil
			}
			if planned != nil {
				prompt = *planned
			}
			plan = newLearningInput(profile.Model, prompt, job.SocialOnly, budget)
			base = plan.count(input)
		}
		limit := budget
		if retryTokens > 0 {
			limit = min(limit, base+retryTokens)
		}
		input.Messages = append(input.Messages, inputMessage(message))
		size := plan.count(input)
		if len(jobs) > 0 && size > limit {
			break
		}
		if len(jobs) == 0 {
			limit = min(budget, max(limit, size))
		}
		budget = limit
		sourceTokens = size - base
		jobs = append(jobs, job)
		messages = append(messages, message)
		if size >= budget {
			break
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return domain.ExtractionBatch{}, false, err
	}
	rows.Close()
	if len(jobs) == 0 {
		return domain.ExtractionBatch{}, false, nil
	}
	var batchSnapshot *domain.PromptSnapshot
	for index := range jobs {
		if jobs[index].PromptSnapshot == nil {
			if batchSnapshot != nil {
				rows.Close()
				return domain.ExtractionBatch{}, false, fmt.Errorf("memory extraction: mixed prompt snapshots in batch")
			}
			continue
		}
		if batchSnapshot == nil {
			batchSnapshot = jobs[index].PromptSnapshot
			continue
		}
		if !reflect.DeepEqual(batchSnapshot, jobs[index].PromptSnapshot) {
			rows.Close()
			return domain.ExtractionBatch{}, false, fmt.Errorf("memory extraction: mixed prompt snapshots in batch")
		}
	}
	claimToken := uuid.NewString()
	// Allow for routing, image descriptions and per-topic extraction and verification.
	// 租约覆盖话题梳理、图片描述以及各话题的提取和核验。
	if profile.Usage == "generation" {
		calls := 1
		if !jobs[0].SocialOnly {
			calls++
		}
		options.Lease = max(options.Lease, time.Duration(1+calls*len(messages)+imageCalls(messages))*profile.RequestTimeout()+20*time.Second)
	}
	leaseExpiresAt := time.Now().Add(options.Lease)
	for _, job := range jobs {
		result, err := tx.Exec(ctx, `
			UPDATE memory_extraction_jobs
			SET status='processing', claim_token=$1::uuid, lease_expires_at=$2, updated_at=clock_timestamp()
			WHERE id=$3::uuid AND status='pending' AND next_run_at<=clock_timestamp()`, claimToken, leaseExpiresAt, job.ID)
		if err != nil {
			return domain.ExtractionBatch{}, false, err
		}
		if result.RowsAffected() != 1 {
			return domain.ExtractionBatch{}, false, memoryapp.ErrExtractionLeaseLost
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.ExtractionBatch{}, false, err
	}
	return domain.ExtractionBatch{
		Scope:        domain.ExtractionScope{BotID: botID, ConversationID: conversationID, ScopeType: scopeType, ScopeID: targetID, AuthorizationEventID: currentEventID},
		OutputTokens: profile.MaxOutputTokens, SourceTokens: sourceTokens, TokenBudget: budget, Prompt: planned, Jobs: jobs, Messages: messages, PromptSnapshot: batchSnapshot, ClaimToken: claimToken, LeaseExpiresAt: leaseExpiresAt,
	}, true, nil
}

// ValidateExtractionBatch rechecks the epoch, lease and source and refreshes author context before a model call.
// ValidateExtractionBatch 在调用模型前重新校验授权代际、租约和来源，并刷新同一人的近期发言。
func (r *Repo) ValidateExtractionBatch(ctx context.Context, batch domain.ExtractionBatch) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := scopeinfra.LockMemoryAuthorization(ctx, tx, batch.Scope.BotID, batch.Scope.ScopeType, batch.Scope.ScopeID); err != nil {
		return err
	}
	current, authorized, err := scopeinfra.ResolveMemoryAuthorizationInTx(ctx, tx, batch.Scope.BotID, batch.Scope.ScopeType, batch.Scope.ScopeID)
	if err != nil {
		return err
	}
	if !authorized || current != batch.Scope.AuthorizationEventID {
		return memoryapp.ErrExtractionAuthorizationChanged
	}
	if err := r.lockClaimedJobs(ctx, tx, batch); err != nil {
		return err
	}
	if batch.Analysis != nil {
		if err := loadTopic(ctx, tx, batch); err != nil {
			return err
		}
	}
	for i := range batch.Messages {
		message := &batch.Messages[i]
		err := tx.QueryRow(ctx, `SELECT `+extractionPriorAuthorTextSQL+` FROM messages m
			JOIN conversations c ON c.id=m.conversation_id WHERE m.id=$1`, message.ID).
			Scan(db.JSON(&message.PriorAuthorText))
		if err != nil {
			return err
		}
	}
	return nil
}

// FinalizeExtractionBatch writes all candidate memories and marks every job
// done in one transaction after rechecking authorization and lease ownership.
// FinalizeExtractionBatch 在重新核对授权与租约归属后，于同一事务写入全部候选并
// 将所有任务标为完成。
func (r *Repo) FinalizeExtractionBatch(ctx context.Context, batch domain.ExtractionBatch, candidates []domain.Memory) (domain.FinalizeResult, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.FinalizeResult{}, err
	}
	defer tx.Rollback(ctx)
	// Memory row writes take the per-bot mutation lock before the existing
	// memory-authorization locks; claim/scan paths keep conversation ->
	// authorization and do not take this lock, so the two orders cannot form
	// an ABBA cycle. The memory rows are then written under this transaction.
	// 记忆行写入先取按 bot 的记忆变更锁，再取既有记忆授权锁；认领/扫描路径
	// 保持 conversation -> authorization 且不取该锁，因此不会形成 ABBA 环。
	if err := LockMemoryMutation(ctx, tx, batch.Scope.BotID); err != nil {
		return domain.FinalizeResult{}, err
	}
	if err := scopeinfra.LockMemoryAuthorization(ctx, tx, batch.Scope.BotID, batch.Scope.ScopeType, batch.Scope.ScopeID); err != nil {
		return domain.FinalizeResult{}, err
	}
	currentEventID, authorized, err := scopeinfra.ResolveMemoryAuthorizationInTx(ctx, tx, batch.Scope.BotID, batch.Scope.ScopeType, batch.Scope.ScopeID)
	if err != nil {
		return domain.FinalizeResult{}, err
	}
	if !authorized || currentEventID != batch.Scope.AuthorizationEventID {
		if err := cancelClaimedBatchTx(ctx, tx, batch, "authorization_changed"); err != nil {
			return domain.FinalizeResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return domain.FinalizeResult{}, err
		}
		return domain.FinalizeResult{}, memoryapp.ErrExtractionAuthorizationChanged
	}
	if err := r.lockClaimedJobs(ctx, tx, batch); err != nil {
		return domain.FinalizeResult{}, err
	}
	if err := verifyLearningReviews(ctx, tx, batch.Scope, candidates); err != nil {
		return domain.FinalizeResult{}, err
	}
	sources := make(map[int64]domain.ExtractionSourceMessage, len(batch.Messages))
	for _, message := range batch.Messages {
		sources[message.ID] = message
	}
	result := domain.FinalizeResult{}
	if batch.Analysis != nil {
		if err := loadTopic(ctx, tx, batch); err != nil {
			return result, err
		}
		if err := publishTopic(ctx, tx, batch); err != nil {
			return result, err
		}
	}
	ids := make([]string, len(candidates))
	for index, candidate := range candidates {
		source, ok := sources[candidate.SourceMessageID]
		if !ok {
			return domain.FinalizeResult{}, fmt.Errorf("memory: extraction candidate source %d is outside the batch", candidate.SourceMessageID)
		}
		if candidate.BotID != batch.Scope.BotID || candidate.Status != domain.StatusCandidate {
			return domain.FinalizeResult{}, fmt.Errorf("memory: extraction candidate is not owned by this batch")
		}
		if candidate.SourceSenderID != source.SenderID {
			return domain.FinalizeResult{}, fmt.Errorf("memory: extraction candidate source sender does not match")
		}
		if candidate.SubjectType == "" || candidate.SubjectType == domain.SubjectUnknown {
			candidate.SubjectType = domain.SubjectUnknown
			candidate.SubjectID = domain.ExtractionUnknownSubjectID(candidate.SourceMessageID, candidate.SourceSenderID)
		}
		if err := candidate.Validate(); err != nil {
			return domain.FinalizeResult{}, err
		}
		// 群聊中的外人提及可能是事实主体，不能直接归给发言人或群。
		if source.HasForeignMention {
			result.Suppressed++
			continue
		}
		if candidate.Learning == nil {
			result.Suppressed++
			continue
		}
		category := strings.TrimSpace(candidate.Learning.Category)
		var previouslyForgotten bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM forgotten_memory_origins
 WHERE message_id=$1 AND (category='' OR category=$2) AND (subject_type='' OR subject_type=$3) AND (subject_id='' OR subject_id=$4))`,
			candidate.SourceMessageID, category, candidate.SubjectType, candidate.SubjectID).Scan(&previouslyForgotten); err != nil {
			return domain.FinalizeResult{}, err
		}
		if previouslyForgotten {
			result.Suppressed++
			continue
		}
		candidate.SourceConversationID = batch.Scope.ConversationID
		if review := candidate.LearningReview; review != nil && review.Match != nil && review.Match.Fact.BatchItem > 0 {
			peer := ids[review.Match.Fact.BatchItem-1]
			candidate.LearningReview = nil
			if peer != "" {
				candidate.LearningReview = &domain.LearningReview{Match: &domain.LearningMatch{
					Relation: review.Match.Relation, MoreSpecific: review.Match.MoreSpecific, Fact: domain.LearningFact{ID: peer},
				}}
			}
		}
		created, duplicate, id, err := r.storeLearnedMemory(ctx, tx, batch.Scope, source, candidate)
		ids[index] = id
		if created || duplicate {
			result.LearnedIndices = append(result.LearnedIndices, index)
		}
		if err != nil {
			return domain.FinalizeResult{}, err
		}
		switch {
		case created:
			result.Created++
		case duplicate:
			result.Duplicates++
		default:
			result.Suppressed++
		}
	}
	for _, job := range batch.Jobs {
		affected, err := tx.Exec(ctx, `
			UPDATE memory_extraction_jobs
			SET status='done', attempts=attempts+1, round_attempts=0,
				claim_token=NULL, lease_expires_at=NULL, last_error_code=NULL, updated_at=clock_timestamp(),
                extraction_payload=extraction_payload-'LearningCompareResume'
			WHERE id=$1::uuid AND status='processing' AND claim_token=$2::uuid AND lease_expires_at>clock_timestamp()`,
			job.ID, batch.ClaimToken)
		if err != nil {
			return domain.FinalizeResult{}, err
		}
		if affected.RowsAffected() != 1 {
			return domain.FinalizeResult{}, memoryapp.ErrExtractionLeaseLost
		}
	}
	if result.Created > 0 || result.Suppressed > 0 {
		if err := r.scheduleDreamAfterLearning(ctx, tx, batch.Scope); err != nil {
			return domain.FinalizeResult{}, err
		}
	}
	return result, tx.Commit(ctx)
}

// FailExtractionBatch records a retryable failure for every still-owned job.
// It rechecks authorization under the same lock, cancelling the batch when the
// generation has changed instead of retrying stale work.
// FailExtractionBatch 记录批次失败；在相同授权锁下重新核对代际，已变化时取消批次
// 而不重试过期任务。
func (r *Repo) FailExtractionBatch(ctx context.Context, batch domain.ExtractionBatch, code string, retryDelays []time.Duration, maxAttempts int) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := scopeinfra.LockMemoryAuthorization(ctx, tx, batch.Scope.BotID, batch.Scope.ScopeType, batch.Scope.ScopeID); err != nil {
		return err
	}
	currentEventID, authorized, err := scopeinfra.ResolveMemoryAuthorizationInTx(ctx, tx, batch.Scope.BotID, batch.Scope.ScopeType, batch.Scope.ScopeID)
	if err != nil {
		return err
	}
	var resume any
	var progress map[string]domain.LearningComparisonProgress
	if code == "learning_comparison_incomplete" && batch.PromptSnapshot != nil {
		progress = batch.PromptSnapshot.LearningCompareResume
		raw, err := json.Marshal(progress)
		if err != nil {
			return err
		}
		resume = raw
	}
	retryBudget := 0
	if code == "thread_partition_invalid" || code == string(domain.ExtractionOutputStructure) || code == "extract_timeout" || code == "attribution_timeout" || code == string(domain.ExtractionOutputTruncated) || code == "extract_context_limit" {
		retryBudget = max(1, batch.SourceTokens/2)
	}
	for _, job := range batch.Jobs {
		var attempts, roundAttempts int
		var claimToken sql.NullString
		var leaseExpiresAt sql.NullTime
		var payload []byte
		err := tx.QueryRow(ctx, `SELECT attempts, round_attempts, claim_token::text, lease_expires_at, extraction_payload
			FROM memory_extraction_jobs WHERE id=$1::uuid FOR UPDATE`, job.ID).
			Scan(&attempts, &roundAttempts, &claimToken, &leaseExpiresAt, &payload)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if !claimToken.Valid || claimToken.String != batch.ClaimToken || !leaseExpiresAt.Valid || !leaseExpiresAt.Time.After(time.Now()) {
			continue
		}
		if !authorized || currentEventID != batch.Scope.AuthorizationEventID {
			if _, err := tx.Exec(ctx, `UPDATE memory_extraction_jobs SET status='cancelled', claim_token=NULL, lease_expires_at=NULL, last_error_code='authorization_changed', updated_at=clock_timestamp() WHERE id=$1::uuid`, job.ID); err != nil {
				return err
			}
			continue
		}
		nextAttempts, nextRound := attempts+1, roundAttempts+1
		advanced := false
		if len(progress) > 0 && len(payload) > 0 {
			previous, err := decodePromptSnapshot(payload)
			if err != nil {
				return err
			}
			advanced = learningComparisonAdvanced(previous.LearningCompareResume, progress)
			if advanced {
				nextAttempts, nextRound = attempts, roundAttempts
			}
		}
		status := "pending"
		used := nextAttempts
		if job.SocialOnly {
			used = nextRound
		}
		if (used >= maxAttempts && !advanced) || strings.HasPrefix(code, "extract_http_4") || strings.HasPrefix(code, "attribution_http_4") {
			status = "failed"
		}
		nextRun := time.Now().Add(retryDelayForAttempt(retryDelays, max(1, used)))
		if _, err := tx.Exec(ctx, `
			UPDATE memory_extraction_jobs
			SET status=$1, attempts=$2, round_attempts=$3, next_run_at=$4,
				claim_token=NULL, lease_expires_at=NULL, last_error_code=$5, updated_at=clock_timestamp(),
				learning_report=CASE WHEN $8::int>0 THEN coalesce(learning_report,'{}'::jsonb)||jsonb_build_object('retry_tokens',$8::int) ELSE learning_report END,
    extraction_payload=CASE WHEN $7::jsonb IS NULL THEN extraction_payload
				  ELSE jsonb_set(extraction_payload,'{LearningCompareResume}',$7::jsonb,true) END
			WHERE id=$6::uuid`, status, nextAttempts, nextRound, nextRun, code, job.ID, resume, retryBudget); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func learningComparisonAdvanced(previous, current map[string]domain.LearningComparisonProgress) bool {
	for key, next := range current {
		last, found := previous[key]
		if next.Cursor == nil || next.Done || found && last.HistoryRevision != next.HistoryRevision {
			continue
		}
		if len(previous) == 0 || found && (last.Cursor == nil || *last.Cursor != *next.Cursor) {
			return true
		}
	}
	return false
}

// CancelExtractionBatch releases a claimed batch without candidates.
// CancelExtractionBatch 不产生候选地释放一个已认领批次。
func (r *Repo) CancelExtractionBatch(ctx context.Context, batch domain.ExtractionBatch, code string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, job := range batch.Jobs {
		if _, err := tx.Exec(ctx, `
			UPDATE memory_extraction_jobs
			SET status='cancelled', claim_token=NULL, lease_expires_at=NULL,
				last_error_code=$1, updated_at=clock_timestamp()
			WHERE id=$2::uuid AND status='processing' AND claim_token=$3::uuid`, code, job.ID, batch.ClaimToken); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// RecoverStaleExtractionJobs returns expired processing jobs to pending or
// fails them once their cumulative attempts are exhausted.
// RecoverStaleExtractionJobs 让过期 processing 任务回到 pending；累计尝试耗尽时置失败。
func (r *Repo) RecoverStaleExtractionJobs(ctx context.Context, maxAttempts int, retryDelays []time.Duration, revision ...int64) error {
	if maxAttempts <= 0 {
		return fmt.Errorf("memory: extraction recovery max attempts must be positive")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if allowed, err := lockExtractionSettings(ctx, tx, revision...); err != nil || !allowed {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE memory_extraction_jobs
		SET status='failed', claim_token=NULL, lease_expires_at=NULL,
			last_error_code='source_missing', updated_at=clock_timestamp()
		WHERE message_id IS NULL AND status IN ('pending','processing')`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		WITH blocked AS (
			SELECT j.id FROM memory_extraction_jobs j
			JOIN messages m ON m.id=j.message_id
			JOIN conversations c ON c.id=m.conversation_id
			WHERE j.status='pending' AND NOT (`+eligibleExtractionMessageSQL+`)
			ORDER BY j.next_run_at,j.id LIMIT 100
			FOR UPDATE OF j SKIP LOCKED
		) UPDATE memory_extraction_jobs j SET status='cancelled',
			last_error_code='source_ineligible', updated_at=clock_timestamp()
		FROM blocked WHERE j.id=blocked.id`); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT id::text, attempts,CASE WHEN learning_report->>'mode'='social' THEN round_attempts ELSE attempts END FROM memory_extraction_jobs WHERE status='processing' AND lease_expires_at<=clock_timestamp() FOR UPDATE SKIP LOCKED`)
	if err != nil {
		return err
	}
	type stale struct {
		id             string
		attempts, used int
	}
	var items []stale
	for rows.Next() {
		var item stale
		if err := rows.Scan(&item.id, &item.attempts, &item.used); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, item := range items {
		nextAttempts := item.attempts + 1
		status := "pending"
		if item.used+1 >= maxAttempts {
			status = "failed"
		}
		if _, err := tx.Exec(ctx, `UPDATE memory_extraction_jobs SET status=$1, attempts=$2, round_attempts=round_attempts+1, next_run_at=clock_timestamp()+make_interval(secs=>$3), claim_token=NULL, lease_expires_at=NULL, last_error_code='lease_expired', updated_at=clock_timestamp() WHERE id=$4::uuid`, status, nextAttempts, retryDelayForAttempt(retryDelays, item.used+1).Seconds(), item.id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (r *Repo) prepareExtractionClaim(ctx context.Context, options domain.ExtractionClaimOptions) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if allowed, err := lockExtractionSettings(ctx, tx, options.SettingsRevision); err != nil || !allowed {
		return false, err
	}
	// Recover legacy failures once, keeping the lifetime attempt count and manual retry allowance.
	// 仅给旧版未分类的失败一次补学机会，保留累计尝试次数和手动重试额度。
	if options.SettingsRevision > 0 {
		if _, err := tx.Exec(ctx, `WITH recovery AS (
 SELECT j.id FROM memory_extraction_jobs j
 JOIN (`+socialSources+`) s ON s.id=j.message_id AND s.event_id=j.authorization_event_id AND s.bot_id=j.bot_id AND s.conversation_id=j.conversation_id
 WHERE j.status='failed' AND j.last_error_code='extractor_model_call_failed'
 ORDER BY j.message_id FOR UPDATE OF j SKIP LOCKED)
 UPDATE memory_extraction_jobs j SET status='pending',last_error_code='legacy_recovery',
 round_attempts=0,next_run_at=clock_timestamp(),updated_at=clock_timestamp()
 FROM recovery WHERE j.id=recovery.id`); err != nil {
			return false, err
		}
		// Rebuild social evidence separately, once per completed source.
		// 每个旧来源只重建一次互动证据，与普通学习任务分批。
		if _, err := tx.Exec(ctx, `WITH todo AS (
 SELECT j.id FROM memory_extraction_jobs j JOIN (`+socialSources+`) s
 ON s.id=j.message_id AND s.event_id=j.authorization_event_id AND s.bot_id=j.bot_id AND s.conversation_id=j.conversation_id
 WHERE ((j.status='done' AND coalesce((j.learning_report->>'version')::int,0)<6)
 OR (j.status='failed' AND j.learning_report->>'mode'='social' AND NOT (j.learning_report ? 'budgeted')
 AND j.last_error_code IN ('extract_timeout','lease_expired','extractor_output_truncated')))
 ORDER BY j.message_id FOR UPDATE OF j SKIP LOCKED)
 UPDATE memory_extraction_jobs j SET status='pending',last_error_code='social_backfill',round_attempts=0,
 learning_report=jsonb_build_object('mode','social','budgeted',true),extraction_payload=NULL,next_run_at=clock_timestamp(),updated_at=clock_timestamp()
 FROM todo WHERE j.id=todo.id`); err != nil {
			return false, err
		}
	}
	// A source message can disappear through retention after the job was
	// created. Mark such jobs failed here so they cannot hold the head of the
	// claim queue or block other conversations in the same worker loop.
	// 来源消息可能在任务创建后被留存清理；这里先把无来源任务置为失败，
	// 避免它占住认领队首并阻塞同一轮其它会话。
	if _, err := tx.Exec(ctx, `
		UPDATE memory_extraction_jobs
		SET status='failed', claim_token=NULL, lease_expires_at=NULL,
			last_error_code='source_missing', updated_at=clock_timestamp()
		WHERE status='pending' AND message_id IS NULL`); err != nil {
		return false, err
	}
	if options.MaxAttempts > 0 {
		if _, err := tx.Exec(ctx, `
			UPDATE memory_extraction_jobs
			SET status='failed', last_error_code='attempts_exhausted', updated_at=clock_timestamp()
			WHERE status='pending' AND (CASE WHEN learning_report->>'mode'='social' THEN round_attempts ELSE attempts END) >= $1 AND ((manual_retries=0 AND coalesce(last_error_code,'') NOT IN ('legacy_recovery','social_backfill')) OR round_attempts>0)`, options.MaxAttempts); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// lockExtractionSettings orders scheduling transactions with console saves.
// lockExtractionSettings 使调度事务与控制台保存按版本顺序生效。
func lockExtractionSettings(ctx context.Context, tx *db.Tx, revision ...int64) (bool, error) {
	if len(revision) == 0 || revision[0] == 0 {
		return true, nil
	}
	var enabled bool
	err := tx.QueryRow(ctx, `
		SELECT COALESCE((payload->'Extraction'->>'Enabled')::boolean, true)
		FROM system_settings WHERE id=1 AND version=$1 FOR SHARE`, revision[0]).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return enabled, err
}

func retryDelayForAttempt(delays []time.Duration, attempt int) time.Duration {
	if len(delays) == 0 {
		return 30 * time.Second
	}
	index := attempt - 1
	if index < 0 {
		index = 0
	}
	if index >= len(delays) {
		index = len(delays) - 1
	}
	return delays[index]
}

func (r *Repo) lockClaimedJobs(ctx context.Context, tx *db.Tx, batch domain.ExtractionBatch) error {
	sources := make(map[int64]domain.ExtractionSourceMessage, len(batch.Messages))
	for _, message := range batch.Messages {
		sources[message.ID] = message
	}
	for _, job := range batch.Jobs {
		var status string
		var claimToken sql.NullString
		var leaseExpiresAt sql.NullTime
		var messageID, messageBotID, messageSenderID int64
		var messageConversationID string
		var messageEventID sql.NullInt64
		err := tx.QueryRow(ctx, `
			SELECT j.status, j.claim_token::text, j.lease_expires_at,
				m.id, m.bot_id, m.conversation_id::text, m.sender_id,
				m.memory_authorization_event_id
			FROM memory_extraction_jobs j
			JOIN messages m ON m.id=j.message_id
			JOIN conversations c ON c.id=m.conversation_id
			WHERE j.id=$1::uuid AND `+eligibleExtractionMessageSQL+`
			FOR UPDATE OF j, m`, job.ID).Scan(
			&status, &claimToken, &leaseExpiresAt, &messageID, &messageBotID,
			&messageConversationID, &messageSenderID, &messageEventID)
		if errors.Is(err, sql.ErrNoRows) {
			return memoryapp.ErrExtractionSourceMissing
		}
		if err != nil {
			return err
		}
		if status != "processing" || !claimToken.Valid || claimToken.String != batch.ClaimToken || !leaseExpiresAt.Valid || !leaseExpiresAt.Time.After(time.Now()) {
			return memoryapp.ErrExtractionLeaseLost
		}
		source, ok := sources[messageID]
		if !ok || messageBotID != batch.Scope.BotID || messageConversationID != batch.Scope.ConversationID ||
			messageSenderID != source.SenderID || !messageEventID.Valid || messageEventID.Int64 != batch.Scope.AuthorizationEventID ||
			source.AuthorizationEventID != batch.Scope.AuthorizationEventID {
			return memoryapp.ErrExtractionAuthorizationChanged
		}
	}
	return nil
}

func cancelClaimedBatchTx(ctx context.Context, tx *db.Tx, batch domain.ExtractionBatch, code string) error {
	for _, job := range batch.Jobs {
		if _, err := tx.Exec(ctx, `
			UPDATE memory_extraction_jobs
			SET status='cancelled', claim_token=NULL, lease_expires_at=NULL,
				last_error_code=$1, updated_at=clock_timestamp()
			WHERE id=$2::uuid AND status='processing' AND claim_token=$3::uuid`,
			code, job.ID, batch.ClaimToken); err != nil {
			return err
		}
	}
	return nil
}
