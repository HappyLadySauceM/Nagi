package infrastructure

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
	scopeinfra "github.com/HappyLadySauceM/Nagi/internal/scope/infrastructure"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
	"github.com/HappyLadySauceM/Nagi/pkg/db"
	"github.com/google/uuid"
)

// All learning and recall reads resolve current policy, stamp, retention and recalls.
// 学习和召回共用当前策略、授权代际、留存与撤回条件。
const socialSources = `SELECT m.id,m.bot_id,m.conversation_id,m.sender_id,c.kind,c.target_id,m.created_at,m.memory_authorization_event_id AS event_id,
 left(regexp_replace(m.text_content,'\[CQ:[^]]*(\]|$)','','g'),1500) AS body
 FROM messages m JOIN conversations c ON c.id=m.conversation_id AND c.bot_id=m.bot_id
 JOIN LATERAL (SELECT * FROM scope_policies WHERE bot_id=c.bot_id AND scope_type=c.kind AND scope_id IN (0,c.target_id) ORDER BY scope_id DESC LIMIT 1) p
 ON p.enabled AND p.store_messages AND p.allow_history_read AND p.allow_memory_read AND p.allow_memory_write AND p.reply_mode<>'observe_only'
 JOIN scope_memory_authorization_events e ON e.id=m.memory_authorization_event_id AND e.bot_id=c.bot_id AND e.authorized AND e.scope_type=c.kind AND e.scope_id IN (0,c.target_id)
 WHERE m.created_at >= (SELECT applied_at FROM schema_migrations WHERE version=20261215160000)
 AND e.id=(SELECT max(v.id) FROM scope_memory_authorization_events v WHERE v.bot_id=c.bot_id AND v.scope_type=c.kind AND
 (v.scope_id=p.scope_id OR (p.scope_id=0 AND v.scope_id=c.target_id AND v.event_kind='removed')))
 AND ` + eligibleExtractionMessageSQL

const socialColumns = `s.id,s.bot_id,s.conversation_id::text,s.sender_id,s.kind,s.target_id,s.created_at,s.event_id,s.body`

func (r *Repo) ClaimObservations(ctx context.Context) (string, []domain.SocialSource, error) {
	_, err := r.pool.Exec(ctx, `WITH queued AS (INSERT INTO memory_impression_jobs(id,bot_id,conversation_id,event_id,message_id,due,attempts,lease,status)
 SELECT gen_random_uuid(),bot_id,conversation_id,event_id,id,created_at+interval '30 minutes',0,gen_random_uuid(),'pending'
 FROM (`+socialSources+`) s WHERE NOT EXISTS(SELECT FROM memory_impression_jobs j WHERE j.message_id=s.id)
 ORDER BY id LIMIT 512 ON CONFLICT DO NOTHING`+registerLinks)
	if err != nil {
		return "", nil, err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `WITH live AS MATERIALIZED (`+socialSources+`
 AND EXISTS(SELECT FROM memory_impression_jobs pending WHERE pending.message_id=m.id AND pending.status IN ('pending','running','retry'))), ready AS (
 SELECT j.conversation_id,j.event_id FROM memory_impression_jobs j JOIN live s ON s.id=j.message_id
 WHERE j.status='pending' OR (j.status IN ('running','retry') AND j.due<=now() AND j.attempts<4)
 GROUP BY 1,2 HAVING min(j.due)<=now() OR sum(octet_length(s.body)+40)>=4096 ORDER BY min(j.due) LIMIT 1)
 SELECT `+socialColumns+`,j.due<=now() FROM memory_impression_jobs j JOIN ready USING(conversation_id,event_id) JOIN live s ON s.id=j.message_id
 WHERE j.status='pending' OR (j.status IN ('running','retry') AND j.due<=now() AND j.attempts<4)
 ORDER BY j.message_id LIMIT 256 FOR UPDATE OF j SKIP LOCKED`)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	meter := contextbudget.For("")
	var batch []domain.SocialSource
	var ids []int64
	cost := 0
	due := false
	for rows.Next() {
		var s domain.SocialSource
		var ready bool
		if err := rows.Scan(&s.ID, &s.Bot, &s.Conversation, &s.User, &s.Kind, &s.Target, &s.At, &s.Event, &s.Text, &ready); err != nil {
			return "", nil, err
		}
		n := meter.Count(s.Text) + 40
		if cost+n > 7200 {
			due = true
			break
		}
		if ready {
			due = true
		}
		cost += n
		ids = append(ids, s.ID)
		batch = append(batch, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	if len(ids) == 0 || (!due && cost < 4096) {
		return "", nil, nil
	}
	lease := uuid.NewString()
	_, err = tx.Exec(ctx, `UPDATE memory_impression_jobs SET lease=$1,status='running',attempts=attempts+1,due=now()+interval '90 seconds' WHERE message_id=ANY($2)`, lease, ids)
	if err != nil {
		return "", nil, err
	}
	return lease, batch, tx.Commit(ctx)
}

func (r *Repo) CheckObservations(ctx context.Context, lease string, batch []domain.SocialSource) error {
	return checkObservationSources(ctx, r.pool.Query, lease, batch)
}

func checkObservationSources(ctx context.Context, query func(context.Context, string, ...any) (*sql.Rows, error), lease string, batch []domain.SocialSource) error {
	rows, err := query(ctx, `SELECT `+socialColumns+` FROM (`+socialSources+`) s JOIN memory_impression_jobs j ON j.message_id=s.id WHERE j.lease=$1 AND j.status='running' AND j.due>now() ORDER BY s.id`, lease)
	if err != nil {
		return err
	}
	defer rows.Close()
	var live []domain.SocialSource
	for rows.Next() {
		var s domain.SocialSource
		if err := rows.Scan(&s.ID, &s.Bot, &s.Conversation, &s.User, &s.Kind, &s.Target, &s.At, &s.Event, &s.Text); err != nil {
			return err
		}
		live = append(live, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !slices.Equal(batch, live) {
		return errors.New("observation source changed")
	}
	return nil
}

func (r *Repo) RetryObservations(ctx context.Context, lease string) error {
	_, err := r.pool.Exec(ctx, `UPDATE memory_impression_jobs SET status=CASE WHEN attempts>=4 THEN 'failed' ELSE 'retry' END,due=now()+interval '30 seconds'*attempts WHERE lease=$1 AND status='running'`, lease)
	return err
}

func (r *Repo) FinishObservations(ctx context.Context, lease string, batch []domain.SocialSource, items []domain.Observation) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if len(batch) == 0 {
		return errors.New("empty observation batch")
	}
	if err = LockMemoryMutation(ctx, tx, batch[0].Bot); err != nil {
		return err
	}
	first := batch[0]
	if err = scopeinfra.LockMemoryAuthorization(ctx, tx, first.Bot, first.Kind, first.Target); err != nil {
		return err
	}
	if err = checkObservationSources(ctx, tx.Query, lease, batch); err != nil {
		return err
	}
	res, err := tx.Exec(ctx, `UPDATE memory_impression_jobs SET status='done' WHERE lease=$1 AND status='running' AND due>now()`, lease)
	if err != nil {
		return err
	}
	if res.RowsAffected() != int64(len(batch)) {
		return errors.New("observation lease expired")
	}
	for _, item := range items {
		dim := domain.TraitDimensions[item.Trait]
		if dim == "" || item.Source < 1 || item.Source > len(batch) {
			continue
		}
		s := batch[item.Source-1]
		id := uuid.New()
		_, err = tx.Exec(ctx, `INSERT INTO memory_observations VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'active',1)`, id, s.Bot, s.Conversation, s.Event, s.User, dim, item.Trait, item.Detail, s.At)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO memory_observation_sources VALUES(gen_random_uuid(),$1,$2)`, id, s.ID)
		if err != nil {
			return err
		}
		if err = recordRevision(ctx, tx, id, "learned"); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func recordRevision(ctx context.Context, tx *db.Tx, id uuid.UUID, action string) error {
	_, err := tx.Exec(ctx, `INSERT INTO memory_portrait_revisions SELECT gen_random_uuid(),bot_id,conversation_id,user_id,id,now(),$2 FROM memory_observations WHERE id=$1`, id, action)
	return err
}
