package infrastructure

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

var sharedPreferenceProjectionForConsole = strings.ReplaceAll(sharedPreferenceProjection, "$5", strconv.Itoa(domain.SharedPreferenceVerificationVersion))

var consolePersonalEntries = `
 SELECT
 f.user_id::text AS profile_id, f.id::text AS id, CASE WHEN f.status='candidate' THEN '' ELSE f.content END AS content,
 CASE WHEN f.status='candidate' THEN '' ELSE f.predicate END AS category,
 c.kind AS source_kind, c.target_id::text AS source_id, CASE WHEN f.status='candidate' THEN '' ELSE c.id::text END AS source_conversation_id,
 f.portable AND c.kind='group' AS portable,
 CASE WHEN f.status='candidate' THEN '' ELSE COALESCE(m.evidence_kind,'') END AS evidence_kind,
 CASE WHEN f.disputed THEN 'disputed' ELSE f.status END AS state, f.status='active' AS editable,
 f.status='active' AND EXISTS(SELECT 1 FROM memory_replacements x WHERE x.bot_id=m.bot_id AND x.new_memory_id=m.memory_id
    AND x.reason IN ('subject_correction','profile_correction')) AS corrected,
 CASE WHEN f.status='candidate' THEN '[]'::jsonb ELSE COALESCE((SELECT jsonb_agg(jsonb_build_object('message_id',s.id::text,
   'explicit_request',` + profileExplicitEvidence + `,
   'snippet',CASE WHEN COALESCE(direct.allow_history_read,template.allow_history_read,false) THEN left(s.text_content,240) END) ORDER BY s.id)
    FROM memory_fact_sources f` + factSourceJoins + `
    WHERE f.memory_id=m.memory_id AND c.bot_id=m.bot_id AND c.id=m.source_conversation_id
    AND s.sender_id=m.source_sender_id` + factSourceConditions + `),'[]'::jsonb) END AS evidence,
 CASE WHEN EXISTS(
  SELECT 1 FROM memory_shared_preferences disabled WHERE disabled.memory_id=m.memory_id AND disabled.disabled) THEN 'disabled'
  WHEN EXISTS(SELECT 1 FROM memories m ` + sharedPreferenceProjectionForConsole + `
    WHERE m.memory_id=entry_key.memory_id AND ` + sharedPreferenceCandidate + `) THEN 'shared'
  WHEN f.status='active' AND NOT f.protected AND f.evidence_kind='self_report' AND NOT f.disputed
    AND EXISTS(SELECT FROM (` + memorySources + `) src WHERE src.id=f.source_message_id AND src.event_id=f.authorization_event_id)
    THEN 'eligible'
  ELSE 'unavailable' END AS sharing_state,
 f.pinned, f.protected, f.archived_at IS NOT NULL AS archived,
 '' AS archive_previous_status, COALESCE(f.purge_after>statement_timestamp(),false) AS restorable, COALESCE(f.archive_reason,'') AS archive_reason, f.purge_after, GREATEST(f.created_at,f.lifecycle_at) AS updated_at
 FROM ` + allProfileRows + ` f JOIN memories m ON m.memory_id=f.id` + profileEvidenceJoins + `
 CROSS JOIN LATERAL (SELECT m.memory_id) entry_key
 WHERE f.bot_id=$1 AND ($2::bigint=0 OR f.user_id=$2)
 AND s.bot_id=f.bot_id AND s.sender_id=f.user_id
 AND (c.kind='group' OR (c.kind='private' AND c.target_id=f.user_id))
 AND (f.status='candidate' OR (f.status IN ('active','archived') AND NOT f.disputed AND NOT f.observation_only))
 AND (f.purge_after IS NULL OR f.purge_after>statement_timestamp())
 ` + factSourceConditions + `
 ORDER BY f.user_id,c.id,f.predicate,lower(btrim(f.value)),f.portable,(f.archived_at IS NOT NULL),updated_at DESC,f.id`

var consoleGroupEntries = `
 SELECT m.owner_key AS profile_id, m.memory_id::text AS id, CASE WHEN m.status='candidate' THEN '' ELSE m.content END AS content,
 CASE WHEN m.status='candidate' THEN '' ELSE COALESCE(m.category,'') END AS category,
 'group' AS source_kind, m.owner_key AS source_id, CASE WHEN m.status='candidate' THEN '' ELSE COALESCE(m.source_conversation_id::text,'') END AS source_conversation_id,
 false AS portable, CASE WHEN m.status='candidate' THEN '' ELSE COALESCE(m.evidence_kind,'') END AS evidence_kind,
 CASE WHEN m.status='candidate' AND m.structured_content->>'confirmation'='pending' THEN 'disputed' ELSE m.status END AS state,
 m.status='active' AND EXISTS(SELECT 1 FROM memory_replacements x WHERE x.bot_id=m.bot_id AND x.new_memory_id=m.memory_id
    AND x.reason='profile_correction') AS corrected,
 COALESCE(m.status='active' AND m.subject_type='group' AND m.subject_id=m.owner_key AND m.source_conversation_id IS NOT NULL,false) AS editable,
 CASE WHEN m.status='candidate' THEN '[]'::jsonb ELSE COALESCE((SELECT jsonb_agg(jsonb_build_object('message_id',s.id::text,
   'snippet',CASE WHEN COALESCE(direct.allow_history_read,template.allow_history_read,false) THEN left(s.text_content,240) END) ORDER BY s.id)
    FROM memory_fact_sources f` + factSourceJoins + `
    WHERE f.memory_id=m.memory_id AND c.bot_id=m.bot_id AND c.kind='group' AND c.target_id=g.group_id
    AND (m.source_conversation_id IS NULL OR c.id=m.source_conversation_id)` + factSourceConditions + `),'[]'::jsonb) END AS evidence,
 m.pinned, false AS protected, m.status='archived' AS archived,
 COALESCE(m.archive_previous_status,'') AS archive_previous_status,
 COALESCE(m.archive_previous_status IN ('active','candidate','superseded') AND
    (m.expires_at IS NULL OR m.expires_at>statement_timestamp()),false) AS restorable,
 COALESCE(m.archive_reason,'') AS archive_reason, m.purge_after, m.updated_at
 FROM memories m
 CROSS JOIN LATERAL (SELECT m.bot_id,
    CASE WHEN m.owner_key ~ '^[1-9][0-9]*$' AND pg_input_is_valid(m.owner_key,'bigint')
         THEN m.owner_key::bigint END AS group_id) g
 ` + groupMaintenancePolicies + `
 WHERE m.bot_id=$1 AND g.group_id IS NOT NULL AND ($2::bigint=0 OR g.group_id=$2)
 AND m.visibility='group' AND (m.status='archived' OR (m.status='candidate' AND m.subject_type='group' AND m.subject_id=m.owner_key)
 OR (m.status='active' AND (m.approved_by<>''
    OR (m.subject_type='group' AND m.category IS NOT NULL AND m.evidence_kind='fact'))))
 AND (m.purge_after IS NULL OR m.purge_after>statement_timestamp())
 AND (m.status='archived' OR m.expires_at IS NULL OR m.expires_at>statement_timestamp())
 AND ` + groupMaintenanceReadable + ` AND ` + groupMemorySourceAllowed("m")

func profileConsoleEntries(kind string) string {
	if kind == "group" {
		return consoleGroupEntries
	}
	return consolePersonalEntries
}

func (r *Repo) ListProfiles(ctx context.Context, request domain.ProfileConsoleQuery) (domain.ProfileConsolePage[domain.ProfileConsoleRecord], error) {
	var result domain.ProfileConsolePage[domain.ProfileConsoleRecord]
	var items []byte
	err := r.pool.QueryRow(ctx, `WITH eligible AS (`+profileConsoleEntries(request.Kind)+`
 ), matched AS (
    SELECT profile_id AS id, COUNT(*) FILTER (WHERE state='active') AS active, COUNT(*) FILTER (WHERE archived) AS archived,
           COUNT(*) FILTER (WHERE state IN ('candidate','disputed')) AS candidate,
           MAX(updated_at) AS latest
    FROM eligible
    GROUP BY profile_id
    HAVING bool_or($3='' OR strpos(profile_id,$3)>0 OR strpos(lower(content),lower($3))>0)
 ), paged AS (
    SELECT id, active, archived, candidate, latest FROM matched ORDER BY latest DESC, id LIMIT $4 OFFSET $5
 )
 SELECT (SELECT COUNT(*) FROM matched), COALESCE(jsonb_agg(to_jsonb(paged)-'latest' ORDER BY latest DESC,id),'[]'::jsonb)
 FROM paged`, request.BotID, int64(0), request.Query, request.Limit, (request.Page-1)*request.Limit).Scan(&result.Total, &items)
	if err != nil {
		return result, err
	}
	err = json.Unmarshal(items, &result.Items)
	return result, err
}

func (r *Repo) ProfileDetail(ctx context.Context, request domain.ProfileConsoleQuery) (domain.ProfileConsoleDetail, error) {
	var result domain.ProfileConsoleDetail
	var payload []byte
	err := r.pool.QueryRow(ctx, `WITH eligible AS (`+profileConsoleEntries(request.Kind)+`
 ), totals AS (
    SELECT COUNT(*) FILTER (WHERE state='active') AS active, COUNT(*) FILTER (WHERE archived) AS archived,
           COUNT(*) FILTER (WHERE state IN ('candidate','disputed')) AS candidate
    FROM eligible
 ), paged AS (
    SELECT * FROM eligible WHERE archived=($5::text='archived') AND $5 NOT IN ('portrait','observations') ORDER BY archived, (state='active') DESC, pinned DESC, updated_at DESC, id LIMIT $3 OFFSET $4
 )
 SELECT active,archived,candidate, COALESCE((SELECT jsonb_agg(to_jsonb(paged)-'profile_id' ORDER BY archived,pinned DESC,updated_at DESC,id) FROM paged),'[]'::jsonb)
 FROM totals WHERE active+archived+candidate>0`, request.BotID, request.ID, request.Limit, (request.Page-1)*request.Limit, request.View).Scan(&result.Active, &result.Archived, &result.Candidate, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return result, domain.ErrProfileEntryMissing
	}
	if err != nil {
		return result, err
	}
	switch request.View {
	case "archived":
		result.Total = result.Archived
	case "portrait", "observations":
	default:
		result.Total = result.Active + result.Candidate
	}
	capacityKind := request.Kind
	if capacityKind == "personal" {
		capacityKind = "profile"
	}
	result.Capacity = r.MaintenanceCapacity(capacityKind)
	if err = json.Unmarshal(payload, &result.Items); err != nil || result.Active == 0 || request.View == "archived" || request.View == "observations" || request.View == "current" {
		return result, err
	}
	facts, err := r.PortraitFacts(ctx, request)
	if err != nil || len(facts) == 0 {
		return result, err
	}
	result.Portrait, err = r.CurrentPortrait(ctx, request, facts)
	return result, err
}

// PortraitFacts applies the same live source restrictions as the entry list, independent of pagination.
// PortraitFacts 与条目列表共用实时来源约束，独立于当前分页。
func (r *Repo) PortraitFacts(ctx context.Context, q domain.ProfileConsoleQuery) ([]domain.PortraitFact, error) {
	return readPortraitFacts(ctx, r.pool, q)
}

func readPortraitFacts(ctx context.Context, reader factSourceQueryer, q domain.ProfileConsoleQuery) ([]domain.PortraitFact, error) {
	rows, err := reader.Query(ctx, `SELECT id,COALESCE(category,''),content FROM (`+profileConsoleEntries(q.Kind)+`) eligible
 WHERE state='active' AND NOT archived AND NOT protected AND btrim(content)<>''
 ORDER BY pinned DESC,updated_at DESC,id LIMIT 500`, q.BotID, q.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var facts []domain.PortraitFact
	for rows.Next() {
		var f domain.PortraitFact
		if err := rows.Scan(&f.ID, &f.Category, &f.Content); err != nil {
			return nil, err
		}
		facts = append(facts, f)
	}
	return facts, rows.Err()
}

// Bind each summary to the exact set of readable facts. Revocation, edits and
// deletion invalidate the entire derived text, even across different groups.
// 摘要绑定完整可读事实集合，跨群撤权、修改或删除后均不再返回旧文本。
func portraitHash(facts []domain.PortraitFact) []byte {
	payload, _ := json.Marshal(facts)
	digest := sha256.Sum256(payload)
	return digest[:]
}

func (r *Repo) CurrentPortrait(ctx context.Context, q domain.ProfileConsoleQuery, facts []domain.PortraitFact) (domain.Portrait, error) {
	var p domain.Portrait
	err := r.pool.QueryRow(ctx, `SELECT summary,fact_count FROM memory_portraits
 WHERE bot_id=$1 AND kind=$2 AND subject_id=$3 AND facts_hash=$4`, q.BotID, q.Kind, q.ID, portraitHash(facts)).Scan(&p.Summary, &p.Count)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	return p, err
}

func (r *Repo) SavePortrait(ctx context.Context, q domain.ProfileConsoleQuery, facts []domain.PortraitFact, p domain.Portrait) error {
	_, err := r.pool.Exec(ctx, `INSERT INTO memory_portraits(id,bot_id,kind,subject_id,facts_hash,summary,fact_count)
 VALUES($1,$2,$3,$4,$5,$6,$7)
 ON CONFLICT(bot_id,kind,subject_id) DO UPDATE SET facts_hash=excluded.facts_hash,summary=excluded.summary,fact_count=excluded.fact_count`,
		uuid.New(), q.BotID, q.Kind, q.ID, portraitHash(facts), p.Summary, p.Count)
	return err
}
