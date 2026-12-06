// PostgreSQL coordination of wait requests backing the intent scheduler.
// 支撑意图调度的等待请求 PostgreSQL 协调。
package infrastructure

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	conversation "github.com/HappyLadySauceM/Nagi/internal/conversation/contracts"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/intent/domain"
	ob "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	scope "github.com/HappyLadySauceM/Nagi/internal/scope/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

// RequestsRepo persists and coordinates wait requests in intent_requests.
// RequestsRepo 在 intent_requests 中持久化并协调等待请求。
type RequestsRepo struct {
	pool *db.Pool
}

// NewRequestsRepo builds the repository; the pool must not be nil.
// NewRequestsRepo 构建仓库；pool 不能为 nil。
func NewRequestsRepo(pool *db.Pool) (*RequestsRepo, error) {
	if pool == nil {
		return nil, fmt.Errorf("intent: pool required")
	}
	return &RequestsRepo{pool: pool}, nil
}

const requestColumns = `r.id, r.bot_id, r.conversation_id::text, r.scope_type, r.scope_id, r.origin_job_id, r.origin_sender_id,
 r.thread_key, r.evidence_cursor, r.state, r.reason_code, r.scene_id, r.total_score, r.scores, r.merged_message_ids, r.last_message_id,
 r.wait_started_at, r.wait_expires_at, r.reevaluations, r.state_version, r.created_at, r.updated_at`

// requestReturningColumns is the column list for INSERT ... RETURNING where
// the target table carries no alias.
// requestReturningColumns 供 INSERT ... RETURNING 使用，此时目标表没有别名。
var requestReturningColumns = strings.ReplaceAll(requestColumns, "r.", "")

func scanRequest(scanner interface{ Scan(...any) error }) (domain.RequestRecord, error) {
	var record domain.RequestRecord
	var scores, merged []byte
	err := scanner.Scan(&record.ID, &record.BotID, &record.ConversationID, &record.Kind, &record.ScopeID,
		&record.OriginJobID, &record.OriginSenderID, &record.ThreadKey, &record.EvidenceCursor, &record.State, &record.ReasonCode, &record.SceneID, &record.TotalScore,
		&scores, &merged, &record.LastMessageID, &record.WaitStartedAt, &record.WaitExpiresAt,
		&record.Reevaluations, &record.StateVersion, &record.CreatedAt, &record.UpdatedAt)
	if err != nil {
		return record, err
	}
	if len(scores) > 0 {
		_ = json.Unmarshal(scores, &record.Scores)
	}
	if len(merged) > 0 {
		_ = json.Unmarshal(merged, &record.MergedMessageIDs)
	}
	return record, nil
}

// OpenRequest loads the active request for one thread.
// OpenRequest 读取指定话题的未决请求。
func (r *RequestsRepo) OpenRequest(ctx context.Context, botID int64, kind string, scopeID int64, threadKey string, senderID int64) (domain.RequestRecord, bool, error) {
	return readRequest(r.pool.QueryRow(ctx, `SELECT `+requestColumns+` FROM intent_requests r WHERE r.bot_id=$1 AND r.scope_type=$2 AND r.scope_id=$3 AND r.thread_key=$4 AND r.origin_sender_id=$5 AND r.state='open'`, botID, kind, scopeID, threadKey, senderID))
}

// OriginRequest includes terminal requests so a retried job keeps its original outcome.
// OriginRequest 包含终态请求，使重试任务保留原处理结果。
func (r *RequestsRepo) OriginRequest(ctx context.Context, jobID int64) (domain.RequestRecord, bool, error) {
	return readRequest(r.pool.QueryRow(ctx, `SELECT `+requestColumns+` FROM intent_requests r WHERE r.origin_job_id=$1`, jobID))
}

func readRequest(row *sql.Row) (domain.RequestRecord, bool, error) {
	record, err := scanRequest(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.RequestRecord{}, false, nil
	}
	return record, err == nil, err
}

// threadJoins attributes a stored message using routing, quoted input, then the sender's unique open request.
// threadJoins 按路由结果、引用入站以及发起人唯一未决请求的顺序确定归属。
const threadJoins = `
 LEFT JOIN group_topic_inputs route ON route.conversation_id=m.conversation_id AND route.route_id=m.id
 LEFT JOIN LATERAL (
   SELECT r.id,r.thread_key FROM messages quoted JOIN intent_requests r ON r.conversation_id=quoted.conversation_id
     AND r.bot_id=quoted.bot_id
   JOIN message_jobs origin ON origin.id=r.origin_job_id
     AND (origin.incoming_message_id=quoted.id OR r.merged_message_ids @> jsonb_build_array(quoted.id))
   WHERE quoted.conversation_id=m.conversation_id AND quoted.bot_id=m.bot_id AND quoted.id<m.id
     AND quoted.direction='incoming' AND quoted.control_kind='' AND quoted.platform_message_id IS NOT NULL
     AND EXISTS (SELECT 1 FROM jsonb_array_elements(m.segments) seg WHERE seg->>'type'='reply'
                 AND seg->'data'->>'id'=quoted.platform_message_id::text)
   ORDER BY quoted.id DESC LIMIT 1
 ) ref ON true
 LEFT JOIN LATERAL (
   SELECT min(r.thread_key) AS thread_key FROM intent_requests r
   WHERE r.bot_id=m.bot_id AND r.conversation_id=m.conversation_id AND r.state='open' AND r.origin_sender_id=m.sender_id
   HAVING count(*)=1
 ) sender ON true`

const assignedThread = `COALESCE('topic:' || route.topic_id, ref.thread_key, sender.thread_key)`

// LookupThreadKey prefers a routed topic; an unassigned message starts a sender thread.
// LookupThreadKey 优先选用已归属话题，无归属的消息以发起人开题。
func (r *RequestsRepo) LookupThreadKey(ctx context.Context, task domain.Task) (string, error) {
	var key sql.NullString
	err := r.pool.QueryRow(ctx, `SELECT `+assignedThread+` FROM messages m `+threadJoins+`
 WHERE m.conversation_id=$1 AND m.id=$2 AND m.bot_id=$3`, task.ConversationID, task.Message.RowID, task.BotID).Scan(&key)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if key.Valid {
		return key.String, nil
	}
	return "sender:" + strconv.FormatInt(task.Message.SenderID, 10), nil
}

// WaitMessages reads visible later rows in order, excluding evidence attributed to another thread.
// WaitMessages 按行号读取后续可见消息，排除已归属其他话题的证据。
func (r *RequestsRepo) WaitMessages(ctx context.Context, record domain.RequestRecord, afterRow int64, asOf time.Time, limit int) ([]domain.Message, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT m.id,COALESCE(m.platform_message_id,0),m.sender_id,m.direction='outgoing',m.text_content,m.segments,m.created_at
 FROM messages m `+threadJoins+`
 CROSS JOIN LATERAL (SELECT $9 AND m.direction='incoming' AND m.sender_id=$8 AND EXISTS (
   SELECT 1 FROM intent_requests pending WHERE pending.id=$6 AND pending.conversation_id=m.conversation_id
     AND pending.bot_id=m.bot_id AND pending.origin_sender_id=m.sender_id AND pending.state='open'
     AND (pending.reason_code='collect_fragments' OR
       pending.reason_code='observe_human_answer' AND pending.scores->>'participation_wait_recipient'='2')
     AND pending.merged_message_ids @> jsonb_build_array(m.id)
 ) AS retained) material
 WHERE m.conversation_id=$1 AND m.bot_id=$2 AND m.id>$3 AND m.created_at<=$7 AND m.control_kind=''
 AND (m.direction='incoming' OR m.sent_status='sent')
 AND NOT EXISTS (SELECT 1 FROM message_jobs j WHERE j.incoming_message_id=m.id AND j.source_recalled)
 AND (material.retained OR (COALESCE(`+assignedThread+`,$4)=$4
 AND (ref.id IS NULL OR ref.id=$6)
 AND (ref.id=$6 OR (m.sender_id=$8 AND sender.thread_key=$4) OR NOT EXISTS (
    SELECT 1 FROM intent_requests rival JOIN message_jobs job ON job.id=rival.origin_job_id
    WHERE rival.id<>$6 AND rival.bot_id=m.bot_id AND rival.conversation_id=m.conversation_id
      AND job.incoming_message_id<m.id AND (rival.state='open' OR rival.updated_at>=m.created_at)
      AND (route.topic_id IS NULL OR rival.thread_key='topic:' || route.topic_id)))))
 AND NOT EXISTS (SELECT 1 FROM intent_requests other JOIN message_jobs origin ON origin.id=other.origin_job_id
    WHERE other.conversation_id=m.conversation_id AND other.bot_id=m.bot_id
      AND (other.id<>$6 OR other.reason_code='source_recalled')
      AND (origin.incoming_message_id=m.id OR other.merged_message_ids @> jsonb_build_array(m.id)))
 ORDER BY material.retained DESC, ($9 AND m.sender_id=$8) DESC, m.id DESC LIMIT $5`,
		record.ConversationID, record.BotID, afterRow, record.ThreadKey, min(limit, domain.GroupRecentLimit+1), record.ID, asOf,
		record.OriginSenderID, record.Kind == "group" && (record.ReasonCode == string(domain.WaitCollectFragments) ||
			record.ReasonCode == string(domain.WaitObserveHumanAnswer) && record.Scores["participation_wait_recipient"] == 2))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Message
	for rows.Next() {
		var m domain.Message
		var wire []byte
		if err := rows.Scan(&m.RowID, &m.MessageID, &m.SenderID, &m.IsBot, &m.Text, &wire, &m.CreatedAt); err != nil {
			return nil, err
		}
		m.Segments, err = ob.SegmentsFromWire(wire)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b domain.Message) int { return cmp.Compare(a.RowID, b.RowID) })
	return out, rows.Err()
}

// QuietObservation reads the last classification only for a still-current, untouched observation.
// QuietObservation 只在原观察请求仍有效且期间无人发言时读取上次分类。
func (r *RequestsRepo) QuietObservation(ctx context.Context, record domain.RequestRecord, asOf time.Time) (domain.Classification, error) {
	var raw, evidence []byte
	err := r.pool.QueryRow(ctx, `SELECT s.semantic, COALESCE(s.input->'GroupParticipationEvidence','null'::jsonb) FROM intent_requests r CROSS JOIN (SELECT $5::timestamptz AS at) quiet_clock
 JOIN message_jobs j ON j.id=r.origin_job_id
 JOIN group_topic_inputs i ON i.route_id=j.incoming_message_id AND i.conversation_id=r.conversation_id
 JOIN group_topics t ON t.id=i.topic_id AND t.conversation_id=i.conversation_id
 JOIN LATERAL (SELECT id,decision,reason_code FROM intent_decisions WHERE job_id=j.id ORDER BY id DESC LIMIT 1) d ON true
 JOIN intent_decision_snapshots s ON s.decision_id=d.id
 CROSS JOIN LATERAL (SELECT
  COALESCE(NULLIF(s.input#>'{Request,Delta}','null'::jsonb),'[]'::jsonb) ||
  COALESCE(NULLIF(s.input#>'{Request,Accumulated}','null'::jsonb),'[]'::jsonb) AS delta) observed
 WHERE r.id=$1 AND r.bot_id=$2 AND r.conversation_id=$3 AND r.state='open' AND r.state_version=$4
 AND r.reason_code='observe_human_answer' AND r.wait_expires_at<=$5
 AND (r.reevaluations=0 OR (r.scores->>'participation_wait_observe'='1' AND d.reason_code='observe_human_answer'))
 AND r.thread_key='topic:' || t.id AND NOT t.closed AND t.expires_at>$5
 AND d.decision='defer' AND d.reason_code IN ('wait_score','observe_human_answer')
`+conversation.QuietEvidenceSQL,
		record.ID, record.BotID, record.ConversationID, record.StateVersion, asOf).Scan(&raw, &evidence)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Classification{}, nil
	}
	var cls domain.Classification
	if err == nil {
		err = json.Unmarshal(raw, &cls)
	}
	if err == nil {
		err = json.Unmarshal(evidence, &cls.GroupParticipationHistory)
	}
	return cls, err
}

// CreateRequest inserts one open request. When another open request already
// covers the thread for this sender, the existing row wins and is returned instead.
// CreateRequest 插入一个未决请求。若该发起人在此话题已有未决请求，
// 以已有行为准并原样返回。
func (r *RequestsRepo) CreateRequest(ctx context.Context, record domain.RequestRecord, waitExpiresAt time.Time, claim ...string) (domain.RequestRecord, bool, error) {
	scores, _ := json.Marshal(record.Scores)
	if record.MergedMessageIDs == nil {
		record.MergedMessageIDs = []int64{}
	}
	merged, _ := json.Marshal(record.MergedMessageIDs)
	if record.Kind != "group" {
		return readRequest(insertRequestRow(ctx, r.pool.QueryRow, record, waitExpiresAt, scores, merged))
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return domain.RequestRecord{}, false, err
	}
	defer tx.Rollback(ctx)
	if record.Scores["participation_wait_observe"] == 1 {
		if len(claim) != 1 || claim[0] == "" {
			return domain.RequestRecord{}, false, fmt.Errorf("intent: observation requires current job claim")
		}
		if err := assignParticipationTopic(ctx, tx, &record, waitExpiresAt, claim[0]); err != nil {
			return domain.RequestRecord{}, false, err
		}
	} else if _, err := tx.Exec(ctx, `SELECT id FROM conversations WHERE id=$1 FOR UPDATE`, record.ConversationID); err != nil {
		return domain.RequestRecord{}, false, err
	}
	var recalled bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM message_jobs j WHERE j.source_recalled AND
 (j.id=$1 OR EXISTS(SELECT 1 FROM messages m WHERE m.id=j.incoming_message_id AND m.conversation_id=$2 AND $3::jsonb @> jsonb_build_array(m.id))))`,
		record.OriginJobID, record.ConversationID, merged).Scan(&recalled); err != nil || recalled {
		return domain.RequestRecord{}, false, err
	}
	created, found, err := readRequest(insertRequestRow(ctx, tx.QueryRow, record, waitExpiresAt, scores, merged))
	if err != nil {
		return domain.RequestRecord{}, false, err
	}
	return created, found, tx.Commit(ctx)
}

func assignParticipationTopic(ctx context.Context, tx *db.Tx, record *domain.RequestRecord, waitExpiresAt time.Time, claim string) error {
	if err := scope.LockPolicies(ctx, tx, false, scope.PolicyLockKey{BotID: record.BotID, Kind: "group"}); err != nil {
		return err
	}
	var conversationID string
	if err := tx.QueryRow(ctx, `SELECT c.id FROM conversations c
 JOIN LATERAL (SELECT enabled,reply_mode,store_messages,allow_history_read,tool_permissions FROM scope_policies
  WHERE bot_id=c.bot_id AND scope_type='group' AND scope_id IN (0,c.target_id) ORDER BY scope_id DESC LIMIT 1) p
 ON p.enabled AND p.store_messages AND p.allow_history_read AND p.reply_mode='intent_based'
 AND COALESCE(p.tool_permissions->'qq.reply.current','true'::jsonb)='true'::jsonb
 WHERE c.id=$1 AND c.bot_id=$2 AND c.kind='group' AND c.target_id=$3 FOR UPDATE OF c`,
		record.ConversationID, record.BotID, record.ScopeID).Scan(&conversationID); err != nil {
		return fmt.Errorf("intent: lock group for observation: %w", err)
	}
	var input, topic int64
	if err := tx.QueryRow(ctx, `SELECT m.id FROM message_jobs j JOIN messages m ON m.id=j.incoming_message_id
 WHERE j.id=$1 AND j.status='processing' AND NOT j.source_recalled AND j.claim_token=$2::uuid AND j.lease_expires_at>clock_timestamp()
 AND m.conversation_id=$3 AND m.bot_id=$4 AND m.sender_id=$5 AND m.control_kind='' FOR UPDATE OF j`,
		record.OriginJobID, claim, conversationID, record.BotID, record.OriginSenderID).Scan(&input); err != nil {
		return fmt.Errorf("intent: verify observation claim: %w", err)
	}
	err := tx.QueryRow(ctx, `SELECT topic_id FROM group_topic_inputs WHERE route_id=$1 AND conversation_id=$2`, input, conversationID).Scan(&topic)
	if errors.Is(err, sql.ErrNoRows) {
		// The open-question classification supplies the topic when routing found no owner.
		// 路由没有确定归属时，由开放问题的分类结果确立话题。
		action := "opened"
		if record.ReasonCode == string(domain.WaitCollectFragments) {
			action = "waiting"
		}
		err = tx.QueryRow(ctx, `WITH route AS (
 UPDATE group_topic_routes r SET status='resolved',claim_token=NULL,lease_expires_at=NULL
 WHERE r.id=$3 AND r.conversation_id=$2 AND r.status<>'resolved'
 RETURNING r.id
 ), topic AS (
 INSERT INTO group_topics(id,conversation_id,version,expires_at)
 SELECT $1,$2,1,$4 FROM route RETURNING id
 )
 INSERT INTO group_topic_inputs(id,conversation_id,topic_id,version,route_id,action)
 SELECT gen_random_uuid(),$2,t.id,1,r.id,$5 FROM topic t CROSS JOIN route r RETURNING topic_id`,
			record.OriginJobID, conversationID, input, waitExpiresAt.Add(time.Minute), action).Scan(&topic)
	}
	if err != nil {
		return fmt.Errorf("intent: bind observed topic: %w", err)
	}
	record.ThreadKey = "topic:" + strconv.FormatInt(topic, 10)
	return nil
}

func insertRequestRow(ctx context.Context, query func(context.Context, string, ...any) *sql.Row, record domain.RequestRecord, waitExpiresAt time.Time, scores, merged []byte) *sql.Row {
	return query(ctx, `INSERT INTO intent_requests
	 (id, bot_id, conversation_id, origin_job_id, origin_sender_id, scope_type, scope_id, state, scene_id, total_score, scores,
	  merged_message_ids, last_message_id, wait_started_at, wait_expires_at, thread_key, evidence_cursor, reason_code)
	 VALUES (gen_random_uuid(),$1,$2,$3,$4,$5,$6,'open',$7,$8,$9,$10,$11,now(),$12,$13,$14,$15)
	 ON CONFLICT (bot_id, scope_type, scope_id, thread_key, origin_sender_id) WHERE state='open'
	 DO UPDATE SET state_version=intent_requests.state_version
	 RETURNING `+requestReturningColumns,
		record.BotID, record.ConversationID, record.OriginJobID, record.OriginSenderID, record.Kind, record.ScopeID,
		record.SceneID, record.TotalScore, scores, merged, record.LastMessageID, waitExpiresAt, record.ThreadKey, record.EvidenceCursor, record.ReasonCode)
}

// MergeMessage appends one message to the open request and pushes the next
// wait deadline. It fails when the request is no longer open.
// MergeMessage 把一条消息并入未决请求并推进下一个等待期限；
// 请求不再未决时失败。
func (r *RequestsRepo) MergeMessage(ctx context.Context, requestID string, messageID int64, waitExpiresAt time.Time) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT c.id FROM intent_requests r JOIN conversations c ON c.id=r.conversation_id
 WHERE r.id=$1 FOR UPDATE OF c`, requestID); err != nil {
		return err
	}
	var open bool
	err = tx.QueryRow(ctx, `WITH active AS MATERIALIZED (
   SELECT id,merged_message_ids FROM intent_requests WHERE id=$1 AND state='open'
    AND NOT EXISTS(SELECT 1 FROM message_jobs WHERE incoming_message_id=$2 AND source_recalled) FOR UPDATE
 ), merged AS (
   UPDATE intent_requests SET merged_message_ids=COALESCE(NULLIF(a.merged_message_ids,'null'::jsonb),'[]'::jsonb) || to_jsonb($2::bigint),
      last_message_id=$2, wait_expires_at=$3, state_version=state_version+1, updated_at=now()
   FROM active a WHERE intent_requests.id=a.id AND NOT COALESCE(a.merged_message_ids @> jsonb_build_array($2::bigint),false)
   RETURNING origin_job_id,wait_expires_at
 ), parked AS (
   UPDATE message_jobs j SET next_run_at=m.wait_expires_at,updated_at=now() FROM merged m
   WHERE j.id=m.origin_job_id AND j.source_kind='incoming' AND j.status='pending' AND j.last_error_code IS NULL
 ) SELECT EXISTS (SELECT 1 FROM active)`, requestID, messageID, waitExpiresAt).Scan(&open)
	if err != nil {
		return fmt.Errorf("intent: merge message: %w", err)
	}
	if !open {
		return fmt.Errorf("intent: request %s not open", requestID)
	}
	return tx.Commit(ctx)
}

// RescheduleRequest records a finished re-evaluation and the next deadline.
// RescheduleRequest 记录一次完成的重评估与下一个期限。
func (r *RequestsRepo) RescheduleRequest(ctx context.Context, requestID string, reevaluations int, waitExpiresAt time.Time, cursor int64, reason domain.WaitReason) error {
	result, err := r.pool.Client.ExecContext(ctx, `UPDATE intent_requests
	 SET reason_code=$5, reevaluations=$2, wait_expires_at=$3, evidence_cursor=GREATEST(evidence_cursor,$4), state_version=state_version+1, updated_at=now()
	 WHERE id=$1::uuid AND state='open'`, requestID, reevaluations, waitExpiresAt, cursor, reason)
	if err != nil {
		return fmt.Errorf("intent: reschedule request: %w", err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return fmt.Errorf("intent: request %s not open", requestID)
	}
	return nil
}

// FinishRequest closes the request with a terminal state and reason.
// FinishRequest 以终态与原因关闭请求。
func (r *RequestsRepo) FinishRequest(ctx context.Context, requestID, state, reasonCode string) error {
	if state != domain.RequestStateDone && state != domain.RequestStateCancelled {
		return fmt.Errorf("intent: invalid terminal request state %q", state)
	}
	result, err := r.pool.Client.ExecContext(ctx, `UPDATE intent_requests
	 SET state=$2, reason_code=$3, state_version=state_version+1, updated_at=now()
	 WHERE id=$1::uuid AND state='open'`, requestID, state, reasonCode)
	if err != nil {
		return fmt.Errorf("intent: finish request: %w", err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return fmt.Errorf("intent: request %s missing", requestID)
	}
	return nil
}

// CancelStaleForScope cancels the open request whose origin job already
// reached a terminal state without closing it, returning whether a row was
// cancelled. Crashed runs leave this combination behind.
// CancelStaleForScope 在来源任务已终止而请求仍未决时取消该请求，
// 返回是否发生取消。崩溃的运行会留下这种组合。
func (r *RequestsRepo) CancelStaleForScope(ctx context.Context, botID int64, kind string, scopeID int64) (bool, error) {
	result, err := r.pool.Client.ExecContext(ctx, `UPDATE intent_requests r
	 SET state='cancelled', reason_code=$4, state_version=state_version+1, updated_at=now()
	 WHERE r.state='open' AND r.bot_id=$1 AND r.scope_type=$2 AND r.scope_id=$3
	   AND EXISTS (SELECT 1 FROM message_jobs j WHERE j.id=r.origin_job_id AND j.status IN ('done','failed','cancelled'))`,
		botID, kind, scopeID, domain.RequestReasonStale)
	if err != nil {
		return false, fmt.Errorf("intent: cancel stale request: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// CancelByMessageIDs cancels open requests that merged any of the given
// messages and cancels their still-pending origin jobs in one transaction.
// It returns the cancelled request ids.
// CancelByMessageIDs 取消并入了指定消息的未决请求，并在同一事务内取消
// 仍处 pending 的来源任务；返回被取消的请求 id。
func (r *RequestsRepo) CancelByMessageIDs(ctx context.Context, messageIDs []int64, reasonCode string) ([]string, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	tx, err := r.pool.Client.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("intent: cancel by message: %w", err)
	}
	defer tx.Rollback()
	encoded, err := json.Marshal(messageIDs)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `UPDATE intent_requests r
	 SET state='cancelled', reason_code=$2, state_version=state_version+1, updated_at=now()
	 WHERE r.state='open' AND EXISTS (
	   SELECT 1 FROM jsonb_array_elements_text(COALESCE(NULLIF(r.merged_message_ids,'null'::jsonb),'[]'::jsonb)) e(value)
	   WHERE e.value::bigint = ANY(SELECT value::bigint FROM jsonb_array_elements_text($1::jsonb)))
	 RETURNING r.id::text, r.origin_job_id`, encoded, reasonCode)
	if err != nil {
		return nil, fmt.Errorf("intent: cancel by message: %w", err)
	}
	var cancelled []string
	var jobIDs []int64
	for rows.Next() {
		var id string
		var jobID int64
		if err := rows.Scan(&id, &jobID); err != nil {
			rows.Close()
			return nil, err
		}
		cancelled = append(cancelled, id)
		jobIDs = append(jobIDs, jobID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(jobIDs) > 0 {
		jobJSON, _ := json.Marshal(jobIDs)
		if _, err := tx.ExecContext(ctx, `UPDATE message_jobs j SET status='cancelled', updated_at=now()
		 WHERE j.status='pending' AND j.id = ANY(SELECT value::bigint FROM jsonb_array_elements_text($1::jsonb))`, jobJSON); err != nil {
			return nil, fmt.Errorf("intent: cancel origin jobs: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return cancelled, nil
}
