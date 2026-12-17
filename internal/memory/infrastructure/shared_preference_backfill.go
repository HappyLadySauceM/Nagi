package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

func (r *Repo) ClaimSharedPreferenceReview(ctx context.Context, revision int64) (domain.SharedPreferenceReview, bool, error) {
	var item domain.SharedPreferenceReview
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return item, false, err
	}
	defer tx.Rollback(ctx)
	if allowed, err := lockExtractionSettings(ctx, tx, revision); err != nil || !allowed {
		return item, false, err
	}
	// Claim by fact revision so concurrent workers cannot review the same fact.
	// 按事实版本认领，避免多工作器重复审核同一事实。
	prior := strings.ReplaceAll(extractionPriorAuthorTextSQL, "m.", "s.")
	err = tx.QueryRow(ctx, `WITH candidate AS MATERIALIZED (
    SELECT m.memory_id,m.authorization_version,c.bot_id,c.id AS conversation_id,c.target_id,s.id AS source_id,
           s.sender_id,s.text_content,s.created_at,f.authorization_event_id,m.content,
           m.structured_content->>'value' AS value,
           COALESCE(`+learningSourceDetail+`->>'evidence',m.structured_content->>'evidence') AS evidence,
           `+prior+` AS prior
    FROM memories m JOIN memory_fact_sources f ON f.memory_id=m.memory_id `+factSourceJoins+`
    LEFT JOIN memory_shared_preferences p ON p.memory_id=m.memory_id
    WHERE `+sharedPreferenceCandidate+`
      AND COALESCE(m.structured_content->>'value','')<>''
      AND char_length(s.text_content)<=200
      AND (m.structured_content ? 'evidence' OR `+learningSourceDetail+` ? 'evidence')
      AND NOT COALESCE(p.disabled,false)
      AND (p.retry_after IS NULL OR p.retry_after<=clock_timestamp())
      AND (p.fact_version IS DISTINCT FROM m.authorization_version OR p.authorization_event_id IS DISTINCT FROM f.authorization_event_id
        OR p.verification_version IS DISTINCT FROM $1::int)
    ORDER BY COALESCE(p.retry_after,'-infinity'::timestamptz),m.updated_at,m.memory_id,
         (f.message_id=m.source_message_id) DESC,f.message_id
    LIMIT 1 FOR UPDATE OF m SKIP LOCKED
 ), claim AS (
    INSERT INTO memory_shared_preferences(id,memory_id,fact_version,source_message_id,authorization_event_id,retry_after)
    SELECT $2,memory_id,authorization_version,source_id,authorization_event_id,statement_timestamp()+interval '5 minutes' FROM candidate
    ON CONFLICT(memory_id) DO UPDATE SET retry_after=EXCLUDED.retry_after
    WHERE NOT memory_shared_preferences.disabled AND memory_shared_preferences.retry_after<=clock_timestamp()
    RETURNING memory_id,retry_after
 )
 SELECT candidate.memory_id::text,authorization_version,bot_id,conversation_id::text,target_id,source_id,sender_id,
        text_content,created_at,authorization_event_id,content,value,evidence,prior,claim.retry_after
 FROM candidate JOIN claim USING (memory_id)`, domain.SharedPreferenceVerificationVersion, uuid.New()).
		Scan(&item.ID, &item.Version, &item.Scope.BotID, &item.Scope.ConversationID, &item.Scope.ScopeID,
			&item.Source.ID, &item.Source.SenderID, &item.Source.Text, &item.Source.CreatedAt, &item.Scope.AuthorizationEventID,
			&item.Content, &item.Value, &item.Evidence, db.JSON(&item.Source.PriorAuthorText), &item.ClaimedUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return item, false, nil
	}
	if err != nil {
		return item, false, err
	}
	item.Scope.ScopeType, item.Source.ScopeType = "group", "group"
	item.Source.BotID, item.Source.ScopeID, item.Source.ConversationID = item.Scope.BotID, item.Scope.ScopeID, item.Scope.ConversationID
	item.Source.AuthorizationEventID, item.Source.ProfileLearning = item.Scope.AuthorizationEventID, true
	return item, true, tx.Commit(ctx)
}

func (r *Repo) SharedPreferenceReviewCurrent(ctx context.Context, item domain.SharedPreferenceReview) (bool, error) {
	var current bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS (
 SELECT 1 FROM memories m JOIN memory_fact_sources f ON f.memory_id=m.memory_id `+factSourceJoins+`
 JOIN memory_shared_preferences p ON p.memory_id=m.memory_id AND NOT p.disabled
 WHERE m.memory_id=$1::uuid AND m.authorization_version=$2 AND s.id=$3 AND s.text_content=$4
 AND f.authorization_event_id=$5 AND p.retry_after=$6 AND p.retry_after>clock_timestamp()
 AND `+sharedPreferenceCandidate+`)`, item.ID, item.Version, item.Source.ID, item.Source.Text, item.Scope.AuthorizationEventID, item.ClaimedUntil).Scan(&current)
	return current, err
}

func (r *Repo) FinishSharedPreferenceReview(ctx context.Context, revision int64, item domain.SharedPreferenceReview, decision domain.SharedPreferenceReviewDecision) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := LockMemoryMutation(ctx, tx, item.Scope.BotID); err != nil {
		return err
	}
	if err := scopeinfra.LockMemoryAuthorization(ctx, tx, item.Scope.BotID, item.Scope.ScopeType, item.Scope.ScopeID); err != nil {
		return err
	}
	if allowed, err := lockExtractionSettings(ctx, tx, revision); err != nil || !allowed {
		return err
	}
	if !domain.PreferenceValueMatchesFact(decision.Value, item.Value) ||
		!domain.VerifiedPreferenceStatement(decision.Category, decision.Value, item.Evidence, item.Source.Text) {
		decision = domain.SharedPreferenceReviewDecision{}
	}
	if err := storeSharedPreference(ctx, tx, item.ID, item.Source.ID, item.Version, decision.Category, decision.Value, item.Source.Text, item.ClaimedUntil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (e *ModelExtractor) ReviewSharedPreference(ctx context.Context, item domain.SharedPreferenceReview, refresh func(context.Context) error) (domain.SharedPreferenceReviewDecision, error) {
	var decision domain.SharedPreferenceReviewDecision
	if !domain.ShareablePreferenceEvidence(item.Evidence, item.Source.Text) {
		return decision, nil
	}
	resolved, err := e.resolver.ResolveModel(ctx, "generation", item.Scope.BotID, item.Scope.ScopeType, item.Scope.ScopeID)
	if err != nil {
		return decision, err
	}
	model, err := newExtractionChatModel(ctx, resolved)
	if err != nil {
		return decision, err
	}
	payload, err := json.Marshal(extractionInput{
		BotID: item.Scope.BotID, ConversationID: item.Scope.ConversationID, ScopeType: item.Scope.ScopeType, ScopeID: item.Scope.ScopeID,
		Messages: []extractionInputMessage{{MessageID: item.Source.ID, SenderID: item.Source.SenderID, Text: item.Source.Text, ProfileLearning: true}},
	})
	if err != nil {
		return decision, err
	}
	items, err := verifyPersonalAttributions(ctx, model, resolved.Profile.Model, 4096, payload, []domain.ExtractionSourceMessage{item.Source},
		[]domain.ExtractionCandidate{{Subject: "sender", SourceMessageID: item.Source.ID, Content: item.Content,
			Learning: &domain.LearningProposal{Kind: domain.EvidenceSelfReport, Action: "remember", Evidence: item.Evidence}}}, refresh)
	if err != nil || len(items) != 1 {
		return decision, err
	}
	sharing := items[0].Learning.SharingReview
	if sharing != nil && domain.PreferenceValueMatchesFact(sharing.Value, item.Value) {
		decision = *sharing
	}
	return decision, nil
}
