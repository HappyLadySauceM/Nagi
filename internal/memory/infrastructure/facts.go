package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

const factSourceJoins = `
 JOIN messages s ON s.id=f.message_id AND s.memory_authorization_event_id=f.authorization_event_id` + memoryEvidenceScopeJoins

const memoryEvidenceScopeJoins = `
 JOIN conversations c ON c.id=s.conversation_id
 LEFT JOIN scope_policies direct ON direct.bot_id=c.bot_id AND direct.scope_type=c.kind AND direct.scope_id=c.target_id
 LEFT JOIN scope_policies template ON template.bot_id=c.bot_id AND template.scope_type=c.kind AND template.scope_id=0`

const currentFactSourceConditions = `
 AND s.direction='incoming' AND s.control_kind='' AND s.bot_id=c.bot_id
 AND jsonb_typeof(s.segments)='array' AND jsonb_array_length(s.segments)>0
 AND NOT EXISTS(SELECT 1 FROM jsonb_array_elements(s.segments) part WHERE part->>'type' IS DISTINCT FROM 'text')
 AND s.sender_id>0 AND s.sender_id<>s.bot_id
 AND (c.kind<>'group' OR NOT EXISTS(SELECT 1 FROM group_source_recalls recall
   WHERE recall.bot_id=c.bot_id AND recall.group_id=c.target_id AND recall.platform_message_id=s.platform_message_id AND recall.sender_id=s.sender_id))
 AND (f.expires_at IS NULL OR f.expires_at>statement_timestamp())
 AND COALESCE(direct.enabled,template.enabled,false)
 AND COALESCE(direct.store_messages,template.store_messages,false)
 AND COALESCE(direct.allow_memory_write,template.allow_memory_write,false)
 AND COALESCE(direct.reply_mode,template.reply_mode,'observe_only')<>'observe_only'
 AND f.authorization_event_id=CASE WHEN direct.bot_id IS NOT NULL THEN direct.memory_authorization_event_id ELSE
 GREATEST(template.memory_authorization_event_id, (SELECT max(e.id) FROM scope_memory_authorization_events e
 WHERE e.bot_id=c.bot_id AND e.scope_type=c.kind AND e.scope_id=c.target_id AND e.event_kind='removed')) END
 AND (COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0)=0
 OR s.created_at>statement_timestamp()-make_interval(days=>COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0)))`

const factSourceConditions = currentFactSourceConditions + `
 AND COALESCE(direct.allow_memory_read,template.allow_memory_read,false)`

func FactSupportPredicate(memoryAlias string) string {
	return FactSupportsMessage(memoryAlias, "")
}

func FactSupportsMessage(memoryAlias, messageExpression string) string {
	return factSupportPredicate(memoryAlias, messageExpression, "")
}

func factSupportPredicate(memoryAlias, messageExpression, conversationExpression string) string {
	return factSupportPredicateWhere(memoryAlias, messageExpression, conversationExpression, factSourceConditions)
}

func factSupportPredicateWhere(memoryAlias, messageExpression, conversationExpression, sourceConditions string) string {
	messageConstraint := ""
	if messageExpression != "" {
		messageConstraint = " AND s.id=" + messageExpression
	}
	if conversationExpression != "" {
		messageConstraint += " AND c.id=" + conversationExpression
	}
	return `EXISTS(SELECT 1 FROM memory_fact_sources f` + factSourceJoins + ` WHERE f.memory_id=` + memoryAlias + `.memory_id` + messageConstraint + `
 AND (` + memoryAlias + `.source_conversation_id IS NULL OR ` + memoryAlias + `.source_conversation_id=c.id)
 AND s.bot_id=` + memoryAlias + `.bot_id AND ` + memoryAlias + `.subject_type='user' AND ` + memoryAlias + `.subject_id=s.sender_id::text
 AND ((` + memoryAlias + `.visibility='group' AND c.kind='group' AND ` + memoryAlias + `.owner_key=c.target_id::text)
 OR (` + memoryAlias + `.visibility='private_user' AND c.kind='private' AND ` + memoryAlias + `.owner_key=c.target_id::text AND c.target_id=s.sender_id)
 OR (` + memoryAlias + `.visibility='conversation' AND ` + memoryAlias + `.owner_key=c.id::text))` + sourceConditions + `)`
}

func localExtractionSourceAllowed(alias string) string {
	return `((` + alias + `.origin<>'extraction' AND ` + alias + `.source<>'` + profileConsoleSource + `') OR ` + alias + `.visibility='group' OR ` + alias + `.fact_key IS NOT NULL OR EXISTS (
 SELECT 1 FROM (SELECT id message_id,memory_authorization_event_id authorization_event_id,NULL::timestamptz expires_at FROM messages) f` + factSourceJoins + `
 WHERE s.id=` + alias + `.source_message_id AND s.bot_id=` + alias + `.bot_id AND s.sender_id=` + alias + `.source_sender_id
 AND c.id=` + alias + `.source_conversation_id
 AND ((` + alias + `.visibility='private_user' AND c.kind='private' AND c.target_id::text=` + alias + `.owner_key AND c.target_id=s.sender_id)
 OR (` + alias + `.visibility='conversation' AND c.id::text=` + alias + `.owner_key))` + factSourceConditions + `))`
}

type factSourceQueryer interface {
	Query(context.Context, string, ...any) (*sql.Rows, error)
}

func readFactSources(ctx context.Context, q factSourceQueryer, memory domain.Memory) ([]domain.FactSource, error) {
	return readFactSourcesInConversation(ctx, q, memory, "")
}

func readFactSourcesInConversation(ctx context.Context, q factSourceQueryer, memory domain.Memory, conversationID string) ([]domain.FactSource, error) {
	args := []any{memory.ID, memory.BotID, memory.SubjectID, memory.Visibility, memory.OwnerKey}
	conversationFilter := ""
	if conversationID != "" {
		args = append(args, conversationID)
		conversationFilter = " AND c.id=$6::uuid"
	}
	rows, err := q.Query(ctx, `SELECT s.id,s.sender_id,s.text_content,c.id::text,c.kind,c.target_id,f.authorization_event_id FROM memory_fact_sources f`+factSourceJoins+`
 WHERE f.memory_id=$1::uuid AND s.bot_id=$2 AND s.sender_id::text=$3
 AND (($4='group' AND c.kind='group' AND $5=c.target_id::text)
 OR ($4='private_user' AND c.kind='private' AND $5=c.target_id::text AND c.target_id=s.sender_id)
 OR ($4='conversation' AND $5=c.id::text))`+factSourceConditions+conversationFilter+` ORDER BY s.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sources []domain.FactSource
	fact, valid := domain.FactFromContent(memory.Content)
	for rows.Next() {
		var source domain.FactSource
		var text string
		scope := domain.ExtractionScope{BotID: memory.BotID}
		if err := rows.Scan(&source.MessageID, &source.SenderID, &text, &scope.ConversationID, &scope.ScopeType, &scope.ScopeID, &scope.AuthorizationEventID); err != nil {
			return nil, err
		}
		if valid && sourceMatchesFactScope(memory, scope, source.SenderID) && fact.Key(memory, scope) == memory.FactKey && domain.FactSupportedBy(fact, text) {
			sources = append(sources, source)
		}
	}
	return sources, rows.Err()
}

func projectFactSources(memory *domain.Memory, sources []domain.FactSource) {
	memory.FactSources = sources
	memory.Source = ""
	memory.SourceMessageID = 0
	memory.SourceSenderID = 0
	if len(sources) > 0 {
		memory.SourceMessageID = sources[0].MessageID
		memory.SourceSenderID = sources[0].SenderID
		memory.Source = fmt.Sprintf("message:%d", memory.SourceMessageID)
	}
}

func factSourceState(ctx context.Context, tx *db.Tx, botID, messageID int64) (domain.ExtractionScope, int64, string, time.Time, error) {
	scope := domain.ExtractionScope{BotID: botID}
	var sender int64
	var text string
	var expires sql.NullTime
	err := tx.QueryRow(ctx, `SELECT c.id::text,c.kind,c.target_id,s.memory_authorization_event_id,s.sender_id,s.text_content,
 CASE WHEN COALESCE(cfg.days,0)>0 THEN s.created_at+make_interval(days=>cfg.days) END
 FROM messages s JOIN conversations c ON c.id=s.conversation_id AND c.bot_id=s.bot_id
 LEFT JOIN LATERAL(SELECT (payload #>> '{Messages,RetentionDays}')::int days FROM system_settings WHERE id=1) cfg ON true
 WHERE s.id=$1 AND s.bot_id=$2 AND s.direction='incoming' AND s.control_kind='' AND s.sender_id>0 AND s.sender_id<>s.bot_id
 AND s.memory_authorization_event_id IS NOT NULL AND (c.kind<>'private' OR c.target_id=s.sender_id)
 AND jsonb_typeof(s.segments)='array' AND jsonb_array_length(s.segments)>0
 AND NOT EXISTS(SELECT 1 FROM jsonb_array_elements(s.segments) part WHERE part->>'type' IS DISTINCT FROM 'text')
 AND (COALESCE(cfg.days,0)=0 OR s.created_at+make_interval(days=>cfg.days)>statement_timestamp())`+profileRecallCheck, messageID, botID).Scan(&scope.ConversationID, &scope.ScopeType, &scope.ScopeID, &scope.AuthorizationEventID, &sender, &text, &expires)
	return scope, sender, text, expires.Time, err
}

func insertFactSource(ctx context.Context, tx *db.Tx, id string, messageID, eventID int64, expires time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO memory_fact_sources(id,memory_id,message_id,authorization_event_id,expires_at)
 VALUES($1::uuid,$2::uuid,$3,$4,$5) ON CONFLICT(memory_id,message_id) DO NOTHING`, uuid.NewString(), id, messageID, eventID, memoryNullableTime(expires))
	return err
}

func sourceMatchesFactScope(memory domain.Memory, scope domain.ExtractionScope, sender int64) bool {
	return memory.SubjectType == domain.SubjectUser && memory.SubjectID == strconv.FormatInt(sender, 10) && memory.VisibleTo(scope.ScopeType, scope.ScopeID, scope.ConversationID)
}

func sourceMatchesExtractionScope(memory domain.Memory, scope domain.ExtractionScope, sender int64) bool {
	if sender <= 0 || memory.SourceSenderID != sender || !memory.VisibleTo(scope.ScopeType, scope.ScopeID, scope.ConversationID) {
		return false
	}
	switch memory.SubjectType {
	case domain.SubjectUser:
		return memory.SubjectID == strconv.FormatInt(sender, 10)
	case domain.SubjectGroup:
		return scope.ScopeType == "group" && memory.SubjectID == strconv.FormatInt(scope.ScopeID, 10)
	}
	return false
}

func unverifiedFactCandidate(memory *domain.Memory) {
	memory.SubjectType = domain.SubjectUnknown
	memory.SubjectID = domain.ExtractionUnknownSubjectID(memory.SourceMessageID, memory.SourceSenderID)
	memory.Content = "待核对来源"
	memory.ReviewReason = "evidence_insufficient"
}

func (r *Repo) finalizeFactCandidate(ctx context.Context, tx *db.Tx, batch domain.ExtractionBatch, memory *domain.Memory) (handled bool, created bool, suppressed bool, err error) {
	if memory.FactProposal == nil {
		return false, false, false, nil
	}
	scope, sender, text, expires, err := factSourceState(ctx, tx, memory.BotID, memory.SourceMessageID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, false, false, err
	}
	if err != nil || scope != batch.Scope || !sourceMatchesExtractionScope(*memory, scope, sender) || memory.ReviewReason != "" {
		unverifiedFactCandidate(memory)
		return false, false, false, nil
	}
	proposal := *memory.FactProposal
	fact, supported := domain.FactFromEvidence(text, proposal)
	if memory.SubjectType != domain.SubjectUser || !supported {
		evidence := strings.TrimSpace(proposal.Evidence)
		if evidence == "" {
			evidence = memory.Content
		}
		if (memory.SubjectType == domain.SubjectUser && domain.SupportsFactPredicate(proposal.Predicate)) ||
			evidence != memory.Content || !domain.DirectFactEvidence(text, evidence, memory.SubjectType) {
			unverifiedFactCandidate(memory)
		}
		return false, false, false, nil
	}
	memory.Content = fact.Content()
	if observation, profileCopy := legacyProfileIdentity(*memory); profileCopy {
		observation.Portable = observation.Portable && scope.ScopeType == "group"
		blocked, err := profileCopyBlocked(ctx, tx, scope, memory.SourceMessageID, memory.SourceSenderID, observation)
		if err != nil || blocked {
			return true, false, blocked, err
		}
	}
	memory.FactKey = fact.Key(*memory, scope)
	memory.DedupeKey = factExactKey(*memory, scope.AuthorizationEventID)
	var id string
	var status domain.Status
	err = tx.QueryRow(ctx, `SELECT memory_id::text,status FROM memories WHERE bot_id=$1 AND visibility=$2 AND owner_key=$3 AND fact_key=$4
 ORDER BY CASE status WHEN 'active' THEN 0 WHEN 'candidate' THEN 1 ELSE 2 END,created_at,memory_id LIMIT 1`, memory.BotID, memory.Visibility, memory.OwnerKey, memory.FactKey).Scan(&id, &status)
	if err == nil {
		if status == domain.StatusCandidate || status == domain.StatusActive {
			return true, false, false, insertFactSource(ctx, tx, id, memory.SourceMessageID, scope.AuthorizationEventID, expires)
		}
		return true, false, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, false, false, err
	}
	if allowed, err := r.memoryStorageAllows(ctx, tx, memory.BotID, scope.ConversationID, memory.Content); err != nil || !allowed {
		return true, false, !allowed, err
	}
	admitted, err := groupMaintenanceAdmission(ctx, tx, *memory, r.maintenance.GroupCapacity)
	if err != nil {
		return false, false, false, err
	}
	if !admitted {
		return true, false, true, nil
	}
	id = uuid.NewString()
	if _, err = tx.Exec(ctx, `INSERT INTO memories(memory_id,bot_id,visibility,owner_key,content,source,source_message_id,source_sender_id,origin,subject_type,subject_id,fact_key,dedupe_key,confidence,status,source_conversation_id)
 VALUES($1::uuid,$2,$3,$4,$5,$6,$7,$8,'extraction',$9,$10,$11,$12,$13,'candidate',$14::uuid)`, id, memory.BotID, memory.Visibility, memory.OwnerKey, memory.Content, memory.Source, memory.SourceMessageID, memory.SourceSenderID, memory.SubjectType, memory.SubjectID, memory.FactKey, memory.DedupeKey, memory.Confidence, scope.ConversationID); err != nil {
		return false, false, false, err
	}
	return true, true, false, insertFactSource(ctx, tx, id, memory.SourceMessageID, scope.AuthorizationEventID, expires)
}

func factExactKey(memory domain.Memory, eventID int64) string {
	return domain.ComputeDedupeKey(memory.BotID, memory.Visibility, memory.OwnerKey, memory.SubjectType, memory.SubjectID, memory.Content) + ":" + strconv.FormatInt(eventID, 10)
}

func validateFactMutation(ctx context.Context, tx *db.Tx, memory *domain.Memory, previous domain.Memory, except string) error {
	if memory.Origin != domain.OriginExtraction {
		return nil
	}
	if previous.FactKey != "" {
		fact, ok := domain.FactFromContent(memory.Content)
		if !ok || memory.Visibility != previous.Visibility || memory.OwnerKey != previous.OwnerKey {
			return memoryapp.ErrFactEvidenceRequired
		}
		scope, err := lockFactScope(ctx, tx, *memory)
		if err != nil {
			return err
		}
		memory.FactKey = fact.Key(*memory, scope)
		if memory.FactKey != previous.FactKey {
			return memoryapp.ErrFactEvidenceRequired
		}
		memory.Content = fact.Content()
		memory.DedupeKey = factExactKey(*memory, scope.AuthorizationEventID)
		sources, err := readFactSources(ctx, tx, *memory)
		if err != nil {
			return err
		}
		if len(sources) == 0 {
			return memoryapp.ErrFactEvidenceRequired
		}
	} else {
		if memory.SourceMessageID <= 0 || previous.ReviewReason != "" {
			return memoryapp.ErrFactEvidenceRequired
		}
		scope, sender, text, expires, err := factSourceState(ctx, tx, memory.BotID, memory.SourceMessageID)
		if errors.Is(err, sql.ErrNoRows) {
			return memoryapp.ErrFactEvidenceRequired
		}
		if err != nil {
			return err
		}
		if !sourceMatchesExtractionScope(*memory, scope, sender) {
			return memoryapp.ErrFactEvidenceRequired
		}
		if err := scopeinfra.LockMemoryAuthorization(ctx, tx, memory.BotID, scope.ScopeType, scope.ScopeID); err != nil {
			return err
		}
		event, authorized, err := scopeinfra.ResolveMemoryAuthorizationInTx(ctx, tx, memory.BotID, scope.ScopeType, scope.ScopeID)
		if err != nil {
			return err
		}
		if !authorized || event != scope.AuthorizationEventID {
			return memoryapp.ErrFactEvidenceRequired
		}
		fact, structured := domain.FactFromContent(memory.Content)
		if memory.SubjectType != domain.SubjectUser || !structured {
			if !domain.DirectFactEvidence(text, previous.Content, memory.SubjectType) &&
				(previous.Status != domain.StatusActive || !domain.HasDirectFactEvidence(text, memory.SubjectType)) {
				return memoryapp.ErrFactEvidenceRequired
			}
			return checkExactFactCollision(ctx, tx, *memory, except)
		}
		if !domain.FactSupportedBy(fact, text) {
			return memoryapp.ErrFactEvidenceRequired
		}
		memory.FactKey = fact.Key(*memory, scope)
		memory.Content = fact.Content()
		memory.DedupeKey = factExactKey(*memory, scope.AuthorizationEventID)
		if err := insertFactSource(ctx, tx, memory.ID, memory.SourceMessageID, scope.AuthorizationEventID, expires); err != nil {
			return err
		}
		if support, err := readFactSources(ctx, tx, *memory); err != nil || len(support) == 0 {
			if err != nil {
				return err
			}
			return memoryapp.ErrFactEvidenceRequired
		}
	}
	return checkFactCollision(ctx, tx, *memory, except)
}

func checkExactFactCollision(ctx context.Context, tx *db.Tx, memory domain.Memory, except string) error {
	if memory.DedupeKey == "" {
		return nil
	}
	var id, status string
	err := tx.QueryRow(ctx, `SELECT memory_id::text,status FROM memories WHERE dedupe_key=$1
 AND memory_id::text<>$2 AND memory_id::text<>$3 AND status IN ('active','candidate')`, memory.DedupeKey, memory.ID, except).Scan(&id, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status != string(domain.StatusActive) {
		id = ""
	}
	return &memoryapp.FactConflict{ExistingID: id}
}

func lockFactScope(ctx context.Context, tx *db.Tx, memory domain.Memory) (domain.ExtractionScope, error) {
	scope := domain.ExtractionScope{BotID: memory.BotID}
	err := tx.QueryRow(ctx, `SELECT c.id::text,c.kind,c.target_id,f.authorization_event_id FROM memory_fact_sources f JOIN messages s ON s.id=f.message_id JOIN conversations c ON c.id=s.conversation_id WHERE f.memory_id=$1::uuid AND c.bot_id=$2 ORDER BY f.message_id LIMIT 1`, memory.ID, memory.BotID).Scan(&scope.ConversationID, &scope.ScopeType, &scope.ScopeID, &scope.AuthorizationEventID)
	if errors.Is(err, sql.ErrNoRows) {
		return scope, memoryapp.ErrFactEvidenceRequired
	}
	if err != nil {
		return scope, err
	}
	return scope, scopeinfra.LockMemoryAuthorization(ctx, tx, memory.BotID, scope.ScopeType, scope.ScopeID)
}

func checkFactCollision(ctx context.Context, tx *db.Tx, memory domain.Memory, except string) error {
	var existing string
	var visible bool
	err := tx.QueryRow(ctx, `SELECT m.memory_id::text,(m.status='active' AND m.approved_by<>'' AND (m.expires_at IS NULL OR m.expires_at>statement_timestamp()) AND `+FactSupportPredicate("m")+`) FROM memories m WHERE m.bot_id=$1 AND m.visibility=$2 AND m.owner_key=$3 AND m.fact_key=$4
 AND m.memory_id::text<>$5 AND m.memory_id::text<>$6 AND m.status IN ('active','candidate')
 ORDER BY CASE m.status WHEN 'active' THEN 0 ELSE 1 END,m.created_at,m.memory_id LIMIT 1`, memory.BotID, memory.Visibility, memory.OwnerKey, memory.FactKey, memory.ID, except).Scan(&existing, &visible)
	if err == nil {
		if visible {
			return &memoryapp.FactConflict{ExistingID: existing}
		}
		return &memoryapp.FactConflict{}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	fact, ok := domain.FactFromContent(memory.Content)
	if !ok {
		return memoryapp.ErrFactEvidenceRequired
	}
	rows, err := tx.Query(ctx, `SELECT m.memory_id::text,m.content,m.origin,m.source_message_id
 FROM memories m WHERE m.bot_id=$1 AND m.visibility=$2 AND m.owner_key=$3 AND m.subject_type=$4 AND m.subject_id=$5
 AND m.memory_id::text<>$6 AND m.memory_id::text<>$7 AND m.fact_key IS NULL AND m.status='active'
 AND (m.expires_at IS NULL OR m.expires_at>statement_timestamp()) ORDER BY m.created_at,m.memory_id`, memory.BotID, memory.Visibility, memory.OwnerKey, memory.SubjectType, memory.SubjectID, memory.ID, except)
	if err != nil {
		return err
	}
	type legacy struct {
		id, content, origin string
		source              sql.NullInt64
	}
	var matches []legacy
	for rows.Next() {
		var item legacy
		if err := rows.Scan(&item.id, &item.content, &item.origin, &item.source); err != nil {
			rows.Close()
			return err
		}
		matches = append(matches, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range matches {
		if item.origin == string(domain.OriginManual) {
			if other, ok := domain.FactFromContent(item.content); ok && other == fact {
				return &memoryapp.FactConflict{ExistingID: item.id}
			}
			continue
		}
		if !item.source.Valid {
			continue
		}
		scope, sender, text, _, err := factSourceState(ctx, tx, memory.BotID, item.source.Int64)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if other, ok := domain.FactFromContent(item.content); ok && other == fact && domain.FactSupportedBy(fact, text) && sourceMatchesFactScope(memory, scope, sender) && fact.Key(memory, scope) == memory.FactKey {
			return &memoryapp.FactConflict{ExistingID: item.id}
		}
	}
	return nil
}

func (r *Repo) LockDeliveryReads(ctx context.Context, tx contracts.DeliveryTransaction, botID int64) error {
	return LockMemoryMutation(ctx, tx, botID)
}

func (r *Repo) ValidateDeliveryReads(ctx context.Context, tx contracts.DeliveryTransaction, scope contracts.DeliveryScope, reads []contracts.ReadDependency) (bool, error) {
	visibility := string(domain.VisibilityGroup)
	switch scope.Kind {
	case "group":
	case "private":
		visibility = string(domain.VisibilityPrivateUser)
	default:
		return false, nil
	}
	if tx == nil || scope.BotID <= 0 || scope.TargetID <= 0 || len(reads) == 0 {
		return false, nil
	}
	local := make([]contracts.ReadDependency, 0, len(reads))
	for _, read := range reads {
		if read.ProfileUserID == 0 {
			local = append(local, read)
			continue
		}
		valid, err := validateDeliveryProfile(ctx, tx, scope, read)
		if err != nil || !valid {
			return false, err
		}
	}
	if len(local) == 0 {
		return true, nil
	}
	raw, err := json.Marshal(local)
	if err != nil {
		return false, err
	}
	var valid bool
	err = tx.QueryRowContext(ctx, `SELECT NOT EXISTS (
 SELECT 1 FROM jsonb_to_recordset($1::jsonb) ref(id uuid,updated_at timestamptz,source_message_id bigint)
 WHERE NOT EXISTS (
 SELECT 1 FROM memories m LEFT JOIN messages source ON source.id=m.source_message_id
 WHERE m.memory_id=ref.id AND m.bot_id=$2 AND m.updated_at=ref.updated_at AND m.status='active'
 AND (m.subject_type IS NULL OR m.subject_type NOT IN ('user','relationship')
 OR ($3='private_user' AND m.subject_id=CASE WHEN m.subject_type='relationship' THEN concat($2::bigint,':',$4::bigint) ELSE $4::bigint::text END)
 OR EXISTS(SELECT 1 FROM messages inbound WHERE inbound.id=$7 AND inbound.conversation_id=$5::uuid
     AND inbound.bot_id=$2 AND inbound.direction='incoming' AND inbound.control_kind=''
     AND m.subject_id=CASE WHEN m.subject_type='relationship' THEN concat(inbound.bot_id,':',inbound.sender_id) ELSE inbound.sender_id::text END))
 AND (m.expires_at IS NULL OR m.expires_at>clock_timestamp())
 AND ((m.visibility=$3 AND m.owner_key=$4::bigint::text)
   OR (m.visibility='conversation' AND m.owner_key=$5::uuid::text)
   OR (m.visibility='bot_shared' AND m.approved_by<>'' AND source.conversation_id=$5::uuid
       AND source.bot_id=$2 AND source.direction='incoming' AND source.sender_id>0 AND source.sender_id<>$2
       AND (m.source_sender_id IS NULL OR source.sender_id=m.source_sender_id)
       AND ($3<>'private_user' OR source.sender_id=$4::bigint)))
 AND (m.visibility<>'group' OR `+groupMemorySourceAllowed("m")+`)
 AND `+localExtractionSourceAllowed("m")+`
 AND (m.fact_key IS NULL OR (m.approved_by<>'' AND `+FactSupportPredicate("m")+`))
 AND (ref.source_message_id IS NULL OR ($6 AND ((m.fact_key IS NULL AND source.id=ref.source_message_id AND source.bot_id=$2 AND source.conversation_id=$5::uuid)
 OR (m.fact_key IS NOT NULL AND `+FactSupportsMessage("m", "ref.source_message_id")+`))))
 ))`, raw, scope.BotID, visibility, scope.TargetID, scope.ConversationID, scope.AllowHistoryRead, scope.InboundMessageID).Scan(&valid)
	return valid, err
}
