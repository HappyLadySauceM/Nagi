package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
)

// Export only fully readable evidence chains, never the surrounding conversation.
// 只带走所有来源仍可读的证据链，不包含周边聊天。
const knowledgeExport = `WITH live AS MATERIALIZED (SELECT v.*,m.platform_message_id,m.text_content FROM (` + socialSources + `) v JOIN messages m ON m.id=v.id
 WHERE v.bot_id=$1 AND m.platform_message_id IS NOT NULL),
 facts AS (
 SELECT m.*,src.ids,coalesce(p.disabled,false) AS disabled FROM memories m
 JOIN LATERAL (SELECT array_agg(f.message_id ORDER BY f.message_id) ids,
 bool_and(l.id IS NOT NULL AND (f.expires_at IS NULL OR f.expires_at>now())) valid
 FROM memory_fact_sources f LEFT JOIN live l ON l.id=f.message_id AND l.event_id=f.authorization_event_id
 AND l.conversation_id=m.source_conversation_id AND l.sender_id=m.source_sender_id
 WHERE f.memory_id=m.memory_id) src ON src.valid AND m.source_message_id=ANY(src.ids)
 LEFT JOIN memory_shared_preferences p ON p.memory_id=m.memory_id
 WHERE m.bot_id=$1 AND m.status='active' AND coalesce(m.review_reason,'')=''
 AND (m.expires_at IS NULL OR m.expires_at>now()) AND m.structured_content->>'confirmation' IS DISTINCT FROM 'pending'
 AND ((m.visibility='conversation' AND m.subject_type='user' AND m.subject_id=m.source_sender_id::text AND m.structured_content @> '{"profile":true}')
 OR (m.visibility='group' AND m.subject_type IN ('group','user')))),
 obs AS (SELECT o.*,array_agg(x.message_id ORDER BY x.message_id) ids FROM memory_observations o
 JOIN memory_observation_sources x ON x.observation_id=o.id LEFT JOIN live l ON l.id=x.message_id AND l.event_id=o.event_id AND l.sender_id=o.user_id AND l.conversation_id=o.conversation_id
 WHERE o.bot_id=$1 AND o.state='active' AND (o.dimension<>'阶段状态' OR o.observed_at>now()-interval '14 days')
 GROUP BY o.id HAVING bool_and(l.id IS NOT NULL)),
 links AS (SELECT r.* FROM memory_relationships r JOIN live l ON l.id=r.message_id AND l.event_id=r.event_id AND l.conversation_id=r.conversation_id AND l.sender_id=r.sender_id
 WHERE r.bot_id=$1 AND r.observed_at>now()-interval '90 days' AND (r.target_message_id=0 OR EXISTS(SELECT FROM live t WHERE t.id=r.target_message_id AND t.conversation_id=l.conversation_id AND t.sender_id=r.peer_id))),
 used AS (SELECT unnest(ids) FROM facts UNION SELECT unnest(ids) FROM obs UNION SELECT message_id FROM links UNION SELECT target_message_id FROM links)
 SELECT jsonb_build_object('Version',1,'Bot',$1::bigint,
 'Messages',(SELECT jsonb_agg(jsonb_build_object('ID',id,'Platform',platform_message_id,'Sender',sender_id,'Target',target_id,'Kind',kind,'Text',text_content,'At',created_at) ORDER BY id) FROM live WHERE id IN (SELECT * FROM used)),
 'Facts',(SELECT jsonb_agg(jsonb_build_object('ID',memory_id,'Visibility',visibility,'Subject',subject_type,'Content',content,'Category',category,'Evidence',evidence_kind,'Origin',origin,'Value',structured_content->>'value','Created',created_at,'Updated',updated_at,'Expires',expires_at,'Pinned',pinned,'Protected',structured_content->'protected','Disabled',disabled,'Portable',structured_content->'portable','Confidence',confidence,'Primary',source_message_id,'Sources',ids,'Explicit',structured_content->'explicit_request_sources') ORDER BY memory_id) FROM facts),
 'Observations',(SELECT jsonb_agg(jsonb_build_object('ID',id,'Dimension',dimension,'Trait',trait,'Detail',detail,'At',observed_at,'Sources',ids) ORDER BY observed_at DESC,id) FROM obs),
 'Relations',(SELECT jsonb_agg(jsonb_build_object('Message',message_id,'Target',target_message_id,'Peer',peer_id,'Kind',kind) ORDER BY message_id,peer_id) FROM links),
 'Portraits',(SELECT jsonb_agg(jsonb_build_object('Kind',kind,'Subject',subject_id,'Summary',summary,'Hash',encode(facts_hash,'hex'),'Count',fact_count)) FROM memory_portraits WHERE bot_id=$1))`

func (r *Repo) ExportKnowledge(ctx context.Context, bot int64) (domain.Transfer, error) {
	var data domain.Transfer
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return data, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY"); err != nil {
		return data, err
	}
	var raw []byte
	if err = tx.QueryRow(ctx, knowledgeExport, bot).Scan(&raw); err != nil {
		return data, err
	}
	if err = json.Unmarshal(raw, &data); err != nil {
		return data, err
	}
	exported := map[string]bool{}
	for _, f := range data.Facts {
		exported[f.ID] = true
	}
	valid := data.Portraits[:0]
	for _, p := range data.Portraits {
		facts, err := readPortraitFacts(ctx, tx, domain.ProfileConsoleQuery{BotID: bot, Kind: p.Kind, ID: p.Subject})
		if err != nil {
			return data, err
		}
		if len(facts) > 0 && fmt.Sprintf("%x", portraitHash(facts)) == p.Hash && !slices.ContainsFunc(facts, func(f domain.PortraitFact) bool { return !exported[f.ID] }) {
			valid = append(valid, p)
		}
	}
	data.Portraits = valid
	return data, nil
}

type transferredSource struct {
	domain.TransferMessage
	scope domain.ExtractionScope
	row   int64
	added bool
}

func restoreSource(ctx context.Context, tx *db.Tx, bot int64, m domain.TransferMessage, apply bool) (transferredSource, error) {
	s := transferredSource{TransferMessage: m}
	if m.ID <= 0 || m.Sender <= 0 || m.Sender == bot || m.Target <= 0 || m.Platform == 0 || m.At.IsZero() || m.At.After(time.Now().Add(time.Minute)) || (m.Kind != "private" && m.Kind != "group") || m.Kind == "private" && m.Sender != m.Target {
		return s, memoryapp.ErrMemoryInvalid
	}
	if err := scopeinfra.LockMemoryAuthorization(ctx, tx, bot, m.Kind, m.Target); err != nil {
		return s, err
	}
	event, ok, err := scopeinfra.ResolveMemoryAuthorizationInTx(ctx, tx, bot, m.Kind, m.Target)
	if err != nil || !ok || event <= 0 {
		return s, err
	}
	scope := domain.ExtractionScope{BotID: bot, ScopeType: m.Kind, ScopeID: m.Target, AuthorizationEventID: event}
	_, err = tx.Exec(ctx, `INSERT INTO conversations(id,bot_id,kind,target_id,last_message_at) VALUES(gen_random_uuid(),$1,$2,$3,$4) ON CONFLICT DO NOTHING`, bot, m.Kind, m.Target, m.At)
	if err != nil {
		return s, err
	}
	if err = tx.QueryRow(ctx, "SELECT id FROM conversations WHERE bot_id=$1 AND kind=$2 AND target_id=$3", bot, m.Kind, m.Target).Scan(&scope.ConversationID); err != nil {
		return s, err
	}
	s.scope = scope
	// Sequence increments survive rollback. Preview uses file-local negative IDs.
	// 序列递增不会随事务回滚，预览改用文件内编号的负值。
	id := "DEFAULT"
	if !apply {
		id = fmt.Sprint(-m.ID)
	}
	res, err := tx.Exec(ctx, `INSERT INTO messages(id,conversation_id,bot_id,direction,platform_message_id,sender_id,text_content,segments,memory_authorization_event_id,created_at)
 OVERRIDING SYSTEM VALUE VALUES(`+id+`,$1,$2,'incoming',$3,$4,$5,jsonb_build_array(jsonb_build_object('type','text','data',jsonb_build_object('text',$5::text))),$6,$7)
 ON CONFLICT DO NOTHING`, scope.ConversationID, bot, m.Platform, m.Sender, m.Text, event, m.At)
	if err != nil {
		return s, err
	}
	s.added = res.RowsAffected() > 0
	err = tx.QueryRow(ctx, `SELECT l.id FROM (`+socialSources+`) l JOIN messages src ON src.id=l.id
 WHERE l.bot_id=$1 AND l.conversation_id=$2 AND src.platform_message_id=$3 AND l.sender_id=$4 AND src.text_content=$5 AND l.event_id=$6`, bot, scope.ConversationID, m.Platform, m.Sender, m.Text, event).Scan(&s.row)
	if err == sql.ErrNoRows {
		s.row = 0
		return s, nil
	}
	return s, err
}

// ImportKnowledge rechecks destination policies and uses the same transaction for preview and apply.
// 在目标库重新核验权限。预览执行相同事务并回滚，确认才提交。
func (r *Repo) ImportKnowledge(ctx context.Context, data domain.Transfer, apply bool) (report domain.TransferReport, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return report, err
	}
	defer tx.Rollback(ctx)
	if err = LockMemoryMutation(ctx, tx, data.Bot); err != nil {
		return report, err
	}
	raw := map[int64]domain.TransferMessage{}
	for _, m := range data.Messages {
		if _, exists := raw[m.ID]; exists || m.ID <= 0 {
			return report, memoryapp.ErrMemoryInvalid
		}
		raw[m.ID] = m
	}
	saved := map[int64]transferredSource{}
	// Each skipped entry also rolls back any evidence created just for it.
	// 单项跳过时一并撤销仅为该项写入的证据。
	add := func(ids []int64, count *int, write func([]transferredSource) (bool, error)) error {
		if len(ids) == 0 || len(ids) > 128 {
			return memoryapp.ErrMemoryInvalid
		}
		if _, err := tx.Exec(ctx, "SAVEPOINT knowledge_item"); err != nil {
			return err
		}
		sources := make([]transferredSource, 0, len(ids))
		for _, id := range ids {
			m, exists := raw[id]
			if !exists {
				return memoryapp.ErrMemoryInvalid
			}
			src, found := saved[id]
			if !found {
				var err error
				src, err = restoreSource(ctx, tx, data.Bot, m, apply)
				if err != nil {
					return err
				}
			}
			if src.row == 0 {
				report.Unavailable++
				break
			}
			if len(sources) > 0 && src.scope != sources[0].scope {
				return memoryapp.ErrMemoryInvalid
			}
			sources = append(sources, src)
		}
		ok := false
		if len(sources) == len(ids) {
			var err error
			ok, err = write(sources)
			if err != nil {
				return err
			}
		}
		if !ok {
			report.Skipped++
			if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT knowledge_item"); err != nil {
				return err
			}
		} else {
			*count++
			for _, s := range sources {
				if _, exists := saved[s.ID]; exists {
					continue
				}
				saved[s.ID] = s
				if s.added {
					report.Messages++
					if _, err := tx.Exec(ctx, `INSERT INTO memory_extraction_jobs(id,bot_id,conversation_id,scope_type,scope_id,authorization_event_id,message_id,status)
 VALUES(gen_random_uuid(),$1,$2,$3,$4,$5,$6,'done')`, data.Bot, s.scope.ConversationID, s.Kind, s.Target, s.scope.AuthorizationEventID, s.row); err != nil {
						return err
					}
				}
			}
		}
		_, err := tx.Exec(ctx, "RELEASE SAVEPOINT knowledge_item")
		return err
	}
	for _, f := range data.Facts {
		err = add(f.Sources, &report.Facts, func(s []transferredSource) (bool, error) { return r.restoreFact(ctx, tx, f, s) })
		if err != nil {
			return report, err
		}
	}
	for _, o := range data.Observations {
		err = add(o.Sources, &report.Observations, func(s []transferredSource) (bool, error) {
			a := s[0]
			if o.Trait == "" || o.Dimension == "" || o.At.IsZero() || o.At.After(time.Now().Add(time.Minute)) {
				return false, memoryapp.ErrMemoryInvalid
			}
			for _, v := range s {
				if v.Sender != a.Sender {
					return false, memoryapp.ErrMemoryInvalid
				}
			}
			res, err := tx.Exec(ctx, `INSERT INTO memory_observations(id,bot_id,conversation_id,event_id,user_id,dimension,trait,detail,observed_at,state,revision)
 SELECT $1,$2,$3,$4,$5,$6::text,$7::text,$8,$9,'active',1
 WHERE NOT EXISTS(SELECT FROM memory_observations o JOIN memory_observation_sources x ON x.observation_id=o.id
 WHERE (x.message_id=$10 AND (o.state<>'active' OR o.revision>1 OR o.trait=$7))
 OR ($6='阶段状态' AND o.conversation_id=$3 AND o.user_id=$5 AND o.dimension=$6 AND o.trait=$7 AND o.state='active'))
 AND ($6<>'阶段状态' OR $9>now()-interval '14 days') ON CONFLICT DO NOTHING`, o.ID, data.Bot, a.scope.ConversationID, a.scope.AuthorizationEventID, a.Sender, o.Dimension, o.Trait, o.Detail, o.At, a.row)
			if err != nil || res.RowsAffected() == 0 {
				return false, err
			}
			for _, v := range s {
				if _, err = tx.Exec(ctx, "INSERT INTO memory_observation_sources(id,observation_id,message_id) VALUES(gen_random_uuid(),$1,$2)", o.ID, v.row); err != nil {
					return false, err
				}
			}
			return true, nil
		})
		if err != nil {
			return report, err
		}
	}
	for _, rel := range data.Relations {
		ids := []int64{rel.Message}
		if rel.Target != 0 {
			ids = append(ids, rel.Target)
		}
		err = add(ids, &report.Relations, func(s []transferredSource) (bool, error) {
			a := s[0]
			if a.At.Before(time.Now().AddDate(0, 0, -90)) {
				return false, nil
			}
			var target int64
			if len(s) == 2 {
				target = s[1].row
				if s[1].Sender != rel.Peer {
					return false, memoryapp.ErrMemoryInvalid
				}
			}
			if a.Kind != "group" || rel.Peer <= 0 || rel.Peer == a.Sender || (rel.Kind != "at" && rel.Kind != "reply") {
				return false, memoryapp.ErrMemoryInvalid
			}
			res, err := tx.Exec(ctx, `INSERT INTO memory_relationships(id,bot_id,conversation_id,event_id,sender_id,peer_id,message_id,target_message_id,kind,observed_at)
 VALUES(gen_random_uuid(),$1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT DO NOTHING`, data.Bot, a.scope.ConversationID, a.scope.AuthorizationEventID, a.Sender, rel.Peer, a.row, target, rel.Kind, a.At)
			return res.RowsAffected() > 0, err
		})
		if err != nil {
			return report, err
		}
	}
	for _, p := range data.Portraits {
		if p.Subject <= 0 || (p.Kind != "personal" && p.Kind != "group") || strings.TrimSpace(p.Summary) == "" {
			return report, memoryapp.ErrMemoryInvalid
		}
		facts, e := readPortraitFacts(ctx, tx, domain.ProfileConsoleQuery{BotID: data.Bot, Kind: p.Kind, ID: p.Subject})
		if e != nil {
			return report, e
		}
		hash := portraitHash(facts)
		if len(facts) == 0 || len(facts) != p.Count || fmt.Sprintf("%x", hash) != p.Hash {
			report.Skipped++
			continue
		}
		res, e := tx.Exec(ctx, `INSERT INTO memory_portraits(id,bot_id,kind,subject_id,facts_hash,summary,fact_count)
 VALUES(gen_random_uuid(),$1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, data.Bot, p.Kind, p.Subject, hash, p.Summary, p.Count)
		if e != nil {
			return report, e
		}
		if res.RowsAffected() > 0 {
			report.Portraits++
		} else {
			report.Skipped++
		}
	}
	if apply {
		err = tx.Commit(ctx)
	}
	return report, err
}

func (r *Repo) restoreFact(ctx context.Context, tx *db.Tx, f domain.TransferFact, sources []transferredSource) (bool, error) {
	i := slices.IndexFunc(sources, func(s transferredSource) bool { return s.ID == f.Primary })
	if i < 0 || strings.TrimSpace(f.Content) == "" || !domain.EvidenceKind(f.Evidence).Valid() || (f.Origin != "manual" && f.Origin != "extraction") {
		return false, memoryapp.ErrMemoryInvalid
	}
	if !f.Expires.IsZero() && !f.Expires.After(time.Now()) {
		return false, nil
	}
	a := sources[i]
	scope := a.scope
	item := domain.Memory{BotID: scope.BotID, SourceMessageID: a.row, SubjectType: domain.SubjectType(f.Subject), Visibility: domain.Visibility(f.Visibility), Content: f.Content, SubjectID: fmt.Sprint(a.Sender), OwnerKey: scope.ConversationID}
	if f.Subject == "user" {
		value := f.Value
		if value == "" {
			value = f.Content
		}
		blocked, err := profileCopyBlocked(ctx, tx, scope, a.row, a.Sender, domain.ProfileObservation{Predicate: f.Category, Value: value, EvidenceKind: domain.EvidenceKind(f.Evidence)}, false)
		if err != nil || blocked {
			return false, err
		}
	} else if f.Subject != "group" || f.Visibility != "group" {
		return false, memoryapp.ErrMemoryInvalid
	}
	if f.Visibility == "group" && a.Kind == "group" {
		item.OwnerKey = fmt.Sprint(a.Target)
		if f.Subject == "group" {
			item.SubjectID = item.OwnerKey
		}
		allowed, err := groupMaintenanceAdmission(ctx, tx, item, r.maintenance.GroupCapacity)
		if err != nil || !allowed {
			return false, err
		}
	} else if f.Visibility == "conversation" {
		allowed, err := profileHasCapacity(ctx, tx, item.BotID, a.Sender, r.maintenance.ProfileCapacity)
		if err != nil || !allowed {
			return false, err
		}
	} else {
		return false, memoryapp.ErrMemoryInvalid
	}
	var explicit []int64
	for _, s := range sources {
		if s.Sender != a.Sender {
			return false, memoryapp.ErrMemoryInvalid
		}
		_, _, _, expires, err := factSourceState(ctx, tx, item.BotID, s.row)
		if err == sql.ErrNoRows {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !expires.IsZero() && (f.Expires.IsZero() || expires.Before(f.Expires)) {
			f.Expires = expires
		}
		if slices.Contains(f.Explicit, s.ID) {
			explicit = append(explicit, s.row)
		}
	}
	key := domain.ComputeDedupeKey(item.BotID, item.Visibility, item.OwnerKey, item.SubjectType, item.SubjectID, f.Content)
	structure, _ := json.Marshal(map[string]any{"profile": f.Visibility == "conversation", "protected": f.Protected, "portable": f.Portable, "value": f.Value, "evidence": a.Text, "explicit_request_sources": explicit})
	res, err := tx.Exec(ctx, `INSERT INTO memories(memory_id,bot_id,visibility,owner_key,content,category,evidence_kind,structured_content,source_conversation_id,source_message_id,source_sender_id,origin,subject_type,subject_id,dedupe_key,status,approved_by,expires_at,pinned,created_at,updated_at,confidence,source)
 SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,'active','admin',$16,$17,$18,$19,$20,'message:'||$10::bigint::text
 WHERE NOT EXISTS(SELECT FROM memories WHERE bot_id=$2 AND source_conversation_id=$9 AND subject_type=$13 AND subject_id=$14
 AND (lower(btrim(content))=lower(btrim($5)) OR (source_message_id=$10 AND category=$6)))
 ON CONFLICT DO NOTHING`, f.ID, item.BotID, item.Visibility, item.OwnerKey, f.Content, f.Category, f.Evidence, structure, scope.ConversationID, a.row, a.Sender, f.Origin, item.SubjectType, item.SubjectID, key, memoryNullableTime(f.Expires), f.Pinned, f.Created, f.Updated, f.Confidence)
	if err != nil || res.RowsAffected() == 0 {
		return false, err
	}
	for _, s := range sources {
		if err = insertFactSource(ctx, tx, f.ID, s.row, scope.AuthorizationEventID, f.Expires); err != nil {
			return false, err
		}
	}
	if f.Disabled {
		_, err = tx.Exec(ctx, "INSERT INTO memory_shared_preferences(id,memory_id,disabled) VALUES(gen_random_uuid(),$1,true)", f.ID)
	}
	return true, err
}
