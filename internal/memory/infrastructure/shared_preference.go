package infrastructure

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/google/uuid"

	intentcontracts "github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

const sharedPreferenceCandidate = `
 m.status='active' AND m.subject_type='user' AND m.subject_id=s.sender_id::text
 AND m.source_sender_id=s.sender_id AND m.bot_id=c.bot_id AND m.origin='extraction'
 AND m.visibility='conversation' AND m.owner_key=c.id::text AND c.kind='group'
 AND m.source_conversation_id=c.id AND m.evidence_kind='self_report' AND COALESCE(m.review_reason,'')=''
 AND m.structured_content @> '{"profile":true}'
 AND COALESCE(m.structured_content->>'protected','false')='false'
 AND COALESCE(m.structured_content->>'confirmation','')<>'pending'
 AND COALESCE(m.category,'') NOT IN ('address','reply_style')
 AND (m.expires_at IS NULL OR m.expires_at>statement_timestamp())
 ` + learningDisplayPredicate + factSourceConditions

const sharedPreferenceSourceDigest = `encode(sha256(convert_to(s.text_content,'UTF8')),'hex')`

const sharedPreferenceProjection = `
 JOIN memory_fact_sources f ON f.memory_id=m.memory_id
 ` + factSourceJoins + `
 JOIN memory_shared_preferences p ON p.memory_id=m.memory_id
	AND p.fact_version=m.authorization_version AND p.source_message_id=s.id
	AND p.authorization_event_id=f.authorization_event_id AND p.source_digest=` + sharedPreferenceSourceDigest + `
	AND NOT p.disabled AND p.verification_version=$5
	AND p.category IN ('game','hobby','food','drink') AND p.value<>''
`

// sharedPreferenceProof binds the searched subject to stored platform message segments.
// sharedPreferenceProof 根据已存平台消息段核对检索主体。
const sharedPreferenceProof = `
 origin.conversation_id=scope.id AND origin.bot_id=scope.bot_id
 AND origin.platform_message_id=subject.evidence_trigger_message_id
 AND origin.direction='incoming' AND origin.control_kind=''
 AND origin.sender_id=scope.sender_id AND origin.sender_id>0 AND origin.sender_id<>scope.bot_id
 AND (subject.evidence_kind IN ('mention','quote','self') AND (
      origin.id=scope.trigger_id OR scope.allow_history_read AND origin.id>scope.trigger_id
      AND origin.created_at BETWEEN scope.trigger_at AND scope.trigger_at+interval '90 seconds'
      AND EXISTS(
        SELECT 1 FROM message_jobs original
        JOIN message_jobs member ON member.incoming_message_id=origin.id AND member.source_kind='incoming'
          AND NOT member.source_recalled AND member.reply_input_state @> jsonb_build_object('merged_into',original.id)
        WHERE original.incoming_message_id=scope.trigger_id AND original.source_kind='incoming' AND NOT original.source_recalled
          AND original.reply_input_state->'members' @> jsonb_build_array(member.id)
          AND original.reply_input_state @> jsonb_build_object('policy_instance',scope.policy_instance,'policy_version',scope.policy_version)
      ))
    OR subject.evidence_kind='continuation' AND scope.allow_history_read AND origin.id<scope.trigger_id
       AND origin.created_at<=scope.trigger_at AND EXISTS (
       SELECT 1 FROM intent_interactions i
       JOIN intent_interaction_turns turn ON turn.interaction_id=i.id
       JOIN (` + intentcontracts.InteractionReceiptSQL + `) receipt ON receipt.source_message_id=turn.source_message_id
       JOIN messages prior ON prior.id=receipt.source_message_id AND prior.bot_id=scope.bot_id AND prior.conversation_id=scope.id
         AND prior.sender_id=scope.sender_id AND prior.direction='incoming' AND prior.control_kind='' AND prior.platform_message_id<>0
       JOIN messages anchor ON anchor.id=receipt.reply_message_id AND anchor.bot_id=scope.bot_id AND anchor.conversation_id=scope.id
         AND anchor.sender_id=scope.bot_id AND anchor.direction='outgoing' AND anchor.control_kind='' AND anchor.sent_status='sent'
         AND anchor.platform_message_id<>0 AND anchor.created_at=receipt.replied_at
       JOIN agent_outbound_messages sent ON sent.id=anchor.outbound_id AND sent.bot_id=scope.bot_id AND sent.conversation_id=scope.id
         AND sent.target_kind='group' AND sent.target_id=scope.target_id AND sent.status='sent'
         AND sent.platform_message_id=anchor.platform_message_id
       JOIN message_jobs original_job ON original_job.id=sent.job_id AND original_job.incoming_message_id=prior.id
         AND original_job.source_kind='incoming' AND NOT original_job.source_recalled
       WHERE i.id::text=subject.continuation_interaction_id AND i.conversation_id=scope.id AND i.owner_sender_id=scope.sender_id
         AND (i.state='open' AND turn.state IN ('open','collecting','claimed','consumed')
           OR i.state='expired' AND turn.state='expired' AND turn.kind NOT IN ('invitation','social'))
         AND (turn.source_message_id=i.current_source_message_id OR i.current_source_message_id=scope.trigger_id)
         AND turn.policy_version=scope.policy_version AND turn.policy_instance=scope.policy_instance
         AND GREATEST(scope.trigger_at,statement_timestamp())<i.hard_deadline
         AND GREATEST(scope.trigger_at,statement_timestamp())<i.last_activity_at+
           CASE WHEN turn.kind IN ('invitation','social') THEN interval '5 minutes' ELSE interval '30 minutes' END
         AND anchor.id=subject.continuation_reply_row_id AND origin.id<=prior.id AND prior.id<anchor.id AND anchor.id<scope.trigger_id
         AND origin.created_at<=prior.created_at AND prior.created_at<=anchor.created_at AND anchor.created_at<=scope.trigger_at
         AND EXISTS(SELECT 1 FROM intent_interaction_turns root_turn WHERE root_turn.interaction_id=i.id
            AND root_turn.source_message_id=origin.id AND root_turn.policy_version=scope.policy_version AND root_turn.policy_instance=scope.policy_instance)
         AND NOT EXISTS(SELECT 1 FROM group_source_recalls x WHERE x.bot_id=scope.bot_id AND x.group_id=scope.target_id
           AND (x.platform_message_id,x.sender_id) IN ((prior.platform_message_id,prior.sender_id),(anchor.platform_message_id,anchor.sender_id)))
         AND NOT EXISTS(SELECT 1 FROM messages duplicate WHERE duplicate.bot_id=scope.bot_id AND duplicate.conversation_id=scope.id
           AND duplicate.platform_message_id IN (prior.platform_message_id,anchor.platform_message_id)
           AND duplicate.id NOT IN (prior.id,anchor.id))
       ))
 AND NOT EXISTS(SELECT 1 FROM group_source_recalls x WHERE x.bot_id=scope.bot_id AND x.group_id=scope.target_id
      AND x.platform_message_id=origin.platform_message_id AND x.sender_id=origin.sender_id)
 AND NOT EXISTS(SELECT 1 FROM message_jobs x WHERE x.incoming_message_id=origin.id AND x.source_recalled)
 AND evidence.conversation_id=scope.id AND evidence.bot_id=scope.bot_id AND evidence.direction='incoming' AND evidence.control_kind=''
 AND evidence.platform_message_id=subject.evidence_message_id
 AND (evidence.id=origin.id OR evidence.platform_message_id<>origin.platform_message_id)
 AND NOT EXISTS(SELECT 1 FROM messages duplicate WHERE duplicate.conversation_id=scope.id AND duplicate.bot_id=scope.bot_id
      AND duplicate.platform_message_id IN (evidence.platform_message_id,origin.platform_message_id)
      AND duplicate.id NOT IN (evidence.id,origin.id))
 AND NOT EXISTS(SELECT 1 FROM group_source_recalls x WHERE x.bot_id=scope.bot_id AND x.group_id=scope.target_id
      AND x.platform_message_id=evidence.platform_message_id AND x.sender_id=evidence.sender_id)
 AND NOT EXISTS(SELECT 1 FROM message_jobs x WHERE x.incoming_message_id=evidence.id AND x.source_recalled)
 AND (scope.retention_days=0 OR (evidence.created_at>statement_timestamp()-make_interval(days=>scope.retention_days)
   AND origin.created_at>statement_timestamp()-make_interval(days=>scope.retention_days)))
 AND CASE (CASE WHEN subject.evidence_kind='continuation' THEN subject.original_evidence_kind ELSE subject.evidence_kind END)
 WHEN 'mention' THEN evidence.id=origin.id AND EXISTS(SELECT 1 FROM jsonb_array_elements(origin.segments) seg
      WHERE seg->>'type'='at' AND seg#>>'{data,qq}'=subject.user_id::text)
 WHEN 'quote' THEN scope.allow_history_read AND evidence.id<origin.id AND evidence.created_at<=origin.created_at
      AND evidence.sender_id=subject.user_id AND EXISTS(SELECT 1 FROM jsonb_array_elements(origin.segments) seg
      WHERE seg->>'type'='reply' AND seg#>>'{data,id}'=evidence.platform_message_id::text)
 WHEN 'self' THEN evidence.id=origin.id AND scope.sender_id=subject.user_id
 ELSE false END
`

const sharedPreferenceReadScope = `
 SELECT c.id,c.bot_id,c.target_id,inbound.id AS trigger_id,inbound.created_at AS trigger_at,inbound.sender_id,
        policy.allow_history_read,policy.version AS policy_version,policy.send_permit_instance AS policy_instance,
        COALESCE((SELECT (payload #>> '{Messages,RetentionDays}')::int FROM system_settings WHERE id=1),0) AS retention_days
 FROM conversations c JOIN messages inbound ON inbound.conversation_id=c.id AND inbound.bot_id=c.bot_id
 JOIN LATERAL (SELECT enabled,store_messages,allow_memory_read,allow_history_read,reply_mode,version,send_permit_instance FROM scope_policies
   WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id) ORDER BY scope_id DESC LIMIT 1) policy
   ON policy.enabled AND policy.store_messages AND policy.allow_memory_read AND policy.reply_mode<>'observe_only'
 WHERE c.id=$1 AND c.bot_id=$2 AND c.target_id=$3 AND c.kind='group'
 AND inbound.id=$4 AND inbound.direction='incoming' AND inbound.control_kind='' AND inbound.sender_id>0 AND inbound.sender_id<>c.bot_id
 AND NOT EXISTS(SELECT 1 FROM group_source_recalls x WHERE x.bot_id=c.bot_id AND x.group_id=c.target_id
     AND x.platform_message_id=inbound.platform_message_id AND x.sender_id=inbound.sender_id)
 AND NOT EXISTS(SELECT 1 FROM message_jobs x WHERE x.incoming_message_id=inbound.id AND x.source_recalled)
`

const sharedPreferenceCategoryMatch = `(subject.category='general' OR p.category=subject.category
 OR (subject.category='leisure' AND p.category IN ('game','hobby')))`

const sharedPreferenceSubjectColumns = `user_id bigint,category text,evidence_kind text,original_evidence_kind text,
 evidence_row_id bigint,evidence_message_id bigint,evidence_trigger_row_id bigint,evidence_trigger_message_id bigint,continuation_interaction_id text,continuation_reply_row_id bigint`

func (r *Repo) SharedPreferences(ctx context.Context, in contracts.SharedPreferenceRequest) (contracts.SharedPreferenceResult, error) {
	return r.readSharedPreferences(ctx, in, false)
}

func (r *Repo) PreviewSharedPreferences(ctx context.Context, in contracts.SharedPreferenceRequest) (contracts.SharedPreferenceResult, error) {
	return r.readSharedPreferences(ctx, in, true)
}

func (r *Repo) readSharedPreferences(ctx context.Context, in contracts.SharedPreferenceRequest, preview bool) (contracts.SharedPreferenceResult, error) {
	out := contracts.SharedPreferenceResult{Statuses: make([]contracts.SharedPreferenceStatus, 0, len(in.Subjects))}
	conversation, err := uuid.Parse(in.ConversationID)
	if err != nil || in.Kind != "group" || in.BotID <= 0 || in.TargetID <= 0 || in.TriggerRowID <= 0 || len(in.Subjects) == 0 || len(in.Subjects) > 3 {
		return out, nil
	}
	job := contracts.ReplyJobFrom(ctx)
	claim, claimErr := uuid.Parse(job.Claim)
	if !preview && (claimErr != nil || job.ID <= 0) {
		return out, contracts.ErrReadChanged
	}
	subjects := make([]contracts.SharedPreferenceSubject, 0, len(in.Subjects))
	seen := make(map[int64]bool, len(in.Subjects))
	for _, subject := range in.Subjects {
		if subject.UserID <= 0 || subject.UserID == in.BotID || seen[subject.UserID] {
			continue
		}
		seen[subject.UserID] = true
		subjects = append(subjects, subject)
	}
	raw, err := json.Marshal(subjects)
	if err != nil {
		return out, err
	}
	rows, err := r.pool.Query(ctx, `WITH scope AS (`+sharedPreferenceReadScope+`
   AND ($8::boolean OR EXISTS(SELECT 1 FROM message_jobs j WHERE j.id=$6 AND j.claim_token=$7 AND j.status='processing'
     AND j.source_kind='incoming' AND j.incoming_message_id=inbound.id AND j.lease_expires_at>clock_timestamp()))
 ), subjects AS (
  SELECT * FROM jsonb_to_recordset($9::jsonb) AS r(`+sharedPreferenceSubjectColumns+`)
 ), checked AS (
   SELECT subject.*,scope.id AS conversation_id,
     COALESCE((`+sharedPreferenceProof+`),false) AND subject.category IN ('game','hobby','food','drink','general','leisure') AS proven
   FROM subjects subject LEFT JOIN scope ON true
   LEFT JOIN messages origin ON origin.id=subject.evidence_trigger_row_id
   LEFT JOIN messages evidence ON evidence.id=subject.evidence_row_id
 )
 SELECT subject.user_id,subject.category,
    CASE WHEN subject.conversation_id IS NULL THEN 'no_permission'
      WHEN NOT subject.proven THEN 'unverified_subject'
      WHEN chosen.id IS NULL THEN 'no_match' ELSE 'matched' END,
    COALESCE(chosen.id,''),COALESCE(chosen.category,''),COALESCE(chosen.value,''),COALESCE(chosen.fact_version,0),
    COALESCE(chosen.source_message_id,0),COALESCE(chosen.authorization_event_id,0),COALESCE(chosen.verification_version,0)
 FROM checked subject LEFT JOIN LATERAL (
   SELECT * FROM (SELECT DISTINCT ON (p.category,p.value) m.memory_id::text AS id,p.category,p.value,p.fact_version,p.source_message_id,
         p.authorization_event_id,p.verification_version,m.updated_at
   FROM memories m `+sharedPreferenceProjection+`
   WHERE subject.proven AND m.bot_id=$2 AND m.source_conversation_id=subject.conversation_id
     AND m.subject_id=subject.user_id::text
     AND `+sharedPreferenceCategoryMatch+` AND `+sharedPreferenceCandidate+`
   ORDER BY p.category,p.value,m.updated_at DESC,m.memory_id
   ) distinct_facts ORDER BY updated_at DESC,id LIMIT 3
 ) chosen ON true
 ORDER BY subject.user_id,chosen.updated_at DESC,chosen.id`, conversation, in.BotID, in.TargetID, in.TriggerRowID,
		domain.SharedPreferenceVerificationVersion, job.ID, claim, preview, string(raw))
	if err != nil {
		return out, err
	}
	defer rows.Close()
	perUser := make(map[int64]int, len(subjects))
	for rows.Next() {
		var item contracts.SharedPreference
		var status contracts.SharedPreferenceStatus
		if err := rows.Scan(&status.UserID, &status.Category, &status.Reason, &item.ID, &item.Category, &item.Value,
			&item.FactVersion, &item.SourceMessageID, &item.AuthorizationEventID, &item.VerificationVersion); err != nil {
			return contracts.SharedPreferenceResult{}, err
		}
		item.UserID = status.UserID
		if perUser[status.UserID] == 0 {
			out.Statuses = append(out.Statuses, status)
		}
		if item.ID != "" && perUser[status.UserID] < 3 {
			out.Items = append(out.Items, item)
		}
		perUser[status.UserID]++
	}
	if err := rows.Err(); err != nil {
		return contracts.SharedPreferenceResult{}, err
	}
	return out, nil
}

func (r *Repo) ValidateSharedPreferences(ctx context.Context, request contracts.SharedPreferenceRequest, items []contracts.SharedPreference) error {
	current, err := r.SharedPreferences(ctx, request)
	if err != nil {
		return contracts.ErrReadChanged
	}
	for _, item := range items {
		if !slices.Contains(current.Items, item) {
			return contracts.ErrReadChanged
		}
	}
	return nil
}

func validateDeliverySharedPreference(ctx context.Context, tx contracts.DeliveryTransaction, scope contracts.DeliveryScope, read contracts.ReadDependency) (bool, error) {
	if scope.Kind != "group" || read.SharedPreference.VerificationVersion != domain.SharedPreferenceVerificationVersion {
		return false, nil
	}
	proof := read.SharedPreference
	raw, err := json.Marshal(proof.Subject)
	if err != nil {
		return false, err
	}
	var valid bool
	err = tx.QueryRowContext(ctx, `WITH scope AS (`+sharedPreferenceReadScope+`)
 SELECT EXISTS(SELECT 1 FROM scope CROSS JOIN jsonb_to_record($6::jsonb) subject(`+sharedPreferenceSubjectColumns+`)
 JOIN messages origin ON origin.id=subject.evidence_trigger_row_id
 JOIN messages evidence ON evidence.id=subject.evidence_row_id
 JOIN memories m ON m.memory_id=$7::uuid AND m.bot_id=scope.bot_id AND m.source_conversation_id=scope.id
 `+sharedPreferenceProjection+`
 WHERE m.subject_id=subject.user_id::text AND subject.user_id>0 AND subject.user_id<>scope.bot_id
 AND `+sharedPreferenceCategoryMatch+`
 AND p.fact_version=$8 AND p.source_message_id=$9 AND p.authorization_event_id=$10
 AND `+sharedPreferenceCandidate+` AND `+sharedPreferenceProof+`)`, scope.ConversationID, scope.BotID, scope.TargetID, scope.InboundMessageID,
		proof.VerificationVersion, string(raw), read.ID, proof.FactVersion, proof.SourceMessageID, proof.AuthorizationEventID).Scan(&valid)
	return valid, err
}

func storeSharedPreference(ctx context.Context, tx *db.Tx, id string, sourceID, version int64, category, value, sourceText string, claimUntil any) error {
	_, err := tx.Exec(ctx, `INSERT INTO memory_shared_preferences(id,memory_id,fact_version,source_message_id,
 authorization_event_id,verification_version,category,value,source_digest,retry_after)
 SELECT $1,m.memory_id,m.authorization_version,s.id,f.authorization_event_id,$5,$6,$7,`+sharedPreferenceSourceDigest+`,CURRENT_TIMESTAMP
 FROM memories m JOIN memory_fact_sources f ON f.memory_id=m.memory_id `+factSourceJoins+`
 WHERE m.memory_id=$2::uuid AND s.id=$3 AND ($4=0 OR m.authorization_version=$4)
 AND s.text_content=$8 AND ($6='' OR position(lower($7) in lower(m.structured_content->>'value'))>0) AND `+sharedPreferenceCandidate+`
 ON CONFLICT(memory_id) DO UPDATE SET fact_version=EXCLUDED.fact_version,source_message_id=EXCLUDED.source_message_id,
 authorization_event_id=EXCLUDED.authorization_event_id,verification_version=EXCLUDED.verification_version,
 category=EXCLUDED.category,value=EXCLUDED.value,source_digest=EXCLUDED.source_digest,retry_after=EXCLUDED.retry_after
 WHERE NOT memory_shared_preferences.disabled
 AND ($9::timestamptz IS NULL OR memory_shared_preferences.retry_after=$9)
 AND (EXCLUDED.category<>'' OR memory_shared_preferences.category=''
   OR memory_shared_preferences.fact_version<>EXCLUDED.fact_version
   OR memory_shared_preferences.verification_version<>EXCLUDED.verification_version)`, uuid.New(), id, sourceID, version, domain.SharedPreferenceVerificationVersion, category, value, sourceText, claimUntil)
	return err
}

func (r *Repo) DisableSharedPreference(ctx context.Context, change domain.ProfileConsoleChange) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := LockMemoryMutation(ctx, tx, change.BotID); err != nil {
		return err
	}
	result, err := tx.Exec(ctx, `INSERT INTO memory_shared_preferences(id,memory_id,disabled)
 SELECT $1,m.memory_id,true FROM memories m JOIN conversations c ON c.id=m.source_conversation_id AND c.bot_id=m.bot_id
 WHERE m.memory_id=$2::uuid AND m.bot_id=$3 AND c.kind=$7 AND c.target_id=$4 AND m.subject_type='user'
 AND m.subject_id=$5::bigint::text AND m.structured_content @> '{"profile":true}' AND GREATEST(m.created_at,m.updated_at)=$6
 ON CONFLICT(memory_id) DO UPDATE SET disabled=true,category='',value='',source_digest=''`,
		uuid.New(), change.EntryID, change.BotID, change.SourceID, change.ProfileID, change.ExpectedUpdatedAt, change.SourceKind)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return domain.ErrProfileEntryMissing
	}
	return tx.Commit(ctx)
}
