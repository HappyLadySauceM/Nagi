package infrastructure

import (
	"context"
	"github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/google/uuid"
	"slices"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

const observationJoins = ` FROM memory_observations o JOIN memory_observation_sources x ON x.observation_id=o.id
 JOIN (` + observationSources + `) s ON s.id=x.message_id AND s.bot_id=o.bot_id AND s.sender_id=o.user_id AND s.event_id=o.event_id AND s.conversation_id=o.conversation_id
 WHERE o.bot_id=$1 AND ($4='' OR s.conversation_id::text=$4)`

const liveObservations = observationJoins + ` AND (($2='personal' AND o.user_id=$3) OR ($2='group' AND s.kind='group' AND s.target_id=$3))`

const consoleObservations = observationJoins + ` AND (($2='group' AND s.kind='group' AND s.target_id=$3) OR
 ($2='personal' AND (o.user_id=$3 OR ($6 AND o.dimension='情景记忆' AND EXISTS(
 SELECT FROM memory_observations root WHERE root.bot_id=o.bot_id AND root.conversation_id=o.conversation_id AND root.event_id=o.event_id
 AND root.id::text=split_part(o.trait,'：',4) AND root.user_id=$3 AND root.dimension='情景记忆' AND root.state='active')))))`

func (r *Repo) SocialProfile(ctx context.Context, q domain.ProfileConsoleQuery, conversation string) (domain.SocialView, error) {
	if q.View == "topics" {
		if q.Kind != "group" {
			return domain.SocialView{}, nil
		}
		steps, err := r.topicTimeline(ctx, q)
		return domain.SocialView{Topics: steps}, err
	}

	args := []any{q.BotID, q.Kind, q.ID, conversation}
	rows, err := r.pool.Query(ctx, `SELECT o.id::text,o.user_id::text,s.conversation_id::text,s.kind,s.target_id::text,CASE WHEN x.retained_platform_id IS NULL THEN s.id::text ELSE '' END,o.trait,o.detail,o.observed_at,o.revision,md5(trim(s.body)),o.dimension,CASE WHEN $5 THEN left(trim(s.body),180) ELSE '' END`+consoleObservations+` AND o.state='active' AND CASE WHEN $6 THEN o.dimension='情景记忆' ELSE o.dimension<>'情景记忆' END ORDER BY o.observed_at DESC,o.id LIMIT 1500`, append(args, q.View == "observations", q.View == "current")...)
	if err != nil {
		return domain.SocialView{}, err
	}
	defer rows.Close()
	var evidence []domain.Behavior
	for rows.Next() {
		var b domain.Behavior
		if err := rows.Scan(&b.ID, &b.User, &b.Conversation, &b.Kind, &b.Target, &b.Message, &b.Trait, &b.Detail, &b.At, &b.Revision, &b.Digest, &b.Dimension, &b.Excerpt); err != nil {
			return domain.SocialView{}, err
		}
		if b.Dimension == "阶段状态" {
			if time.Since(b.At) > 14*24*time.Hour || slices.ContainsFunc(evidence, func(old domain.Behavior) bool {
				return old.User == b.User && old.Conversation == b.Conversation && old.Trait == b.Trait
			}) {
				continue
			}
		}
		evidence = append(evidence, b)
	}
	if err := rows.Err(); err != nil {
		return domain.SocialView{}, err
	}
	if q.View == "current" {
		return domain.SocialView{Observations: evidence}, nil
	}
	view := domain.SummarizeBehavior(evidence, q.Kind == "group", time.Now())
	view.Relationships, err = r.relationships(ctx, q, conversation)
	if err != nil {
		return view, err
	}
	if conversation != "" || q.View == "portrait" {
		return view, nil
	}
	changes, err := r.pool.Query(ctx, `SELECT h.observation_id::text,h.action,h.changed_at FROM memory_portrait_revisions h JOIN (SELECT o.id`+liveObservations+`) a ON h.observation_id=a.id ORDER BY h.changed_at DESC LIMIT 100`, args...)
	if err != nil {
		return view, err
	}
	defer changes.Close()
	for changes.Next() {
		var c domain.ImpressionChange
		if err := changes.Scan(&c.ID, &c.Action, &c.At); err != nil {
			return view, err
		}
		view.Revisions = append(view.Revisions, c)
	}
	return view, changes.Err()
}

func (r *Repo) ChangeObservation(ctx context.Context, q domain.ProfileConsoleQuery, id uuid.UUID, edit domain.ObservationEdit) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = LockMemoryMutation(ctx, tx, q.BotID); err != nil {
		return err
	}
	state := "active"
	switch edit.Action {
	case "ignore":
		state = "ignored"
	case "delete":
		state = "deleted"
		edit.Trait = ""
	case "correct":
		if domain.TraitDimensions[edit.Trait] == "" || edit.Trait == "讨论话题" || edit.Trait == "使用口头禅" {
			return application.ErrMemoryInvalid
		}
	default:
		return application.ErrMemoryInvalid
	}
	result, err := tx.Exec(ctx, `UPDATE memory_observations SET state=$7::text,revision=revision+1,
 dimension=CASE WHEN $7='ignored' THEN dimension ELSE $8 END,
 trait=CASE WHEN $7='ignored' THEN trait ELSE $9 END,
 detail=CASE WHEN $7='ignored' THEN detail ELSE '' END
 WHERE id IN (SELECT o.id`+liveObservations+` AND o.id=$5 AND o.state='active' AND o.revision=$6)`,
		q.BotID, q.Kind, q.ID, "", id, edit.Revision, state, domain.TraitDimensions[edit.Trait], edit.Trait)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return application.ErrMemoryStatusConflict
	}
	if err = recordRevision(ctx, tx, id, edit.Action); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// LearningChanges only lists records whose original evidence is still available.
// LearningChanges 仅列出原始证据仍可用的记录。
func (r *Repo) LearningChanges(ctx context.Context, bot int64, corrections bool) ([]contracts.LearningChange, error) {
	query := `SELECT o.user_id::text,s.conversation_id::text,s.id::text,o.dimension,concat_ws(' · ',CASE WHEN o.dimension='情景记忆' THEN split_part(o.trait,'：',2)||' · '||split_part(o.trait,'：',3) ELSE o.trait END,nullif(o.detail,'')),o.observed_at
 FROM memory_observations o JOIN memory_observation_sources x ON x.observation_id=o.id JOIN (` + socialSources + `) s ON s.id=x.message_id AND s.event_id=o.event_id AND s.bot_id=o.bot_id
 WHERE o.bot_id=$1 AND o.state='active' AND (o.dimension<>'阶段状态' OR o.observed_at>now()-interval '14 days') ORDER BY 6 DESC LIMIT 100`
	if corrections {
		query = `SELECT s.sender_id::text,s.conversation_id::text,s.id::text,m.archive_reason,''::text,m.updated_at FROM memories m JOIN (` + socialSources + `) s ON m.source_message_id=s.id AND m.bot_id=s.bot_id WHERE m.bot_id=$1 AND m.status='archived' AND m.archive_reason IN ('v5_review','scene_disputed','scene_retracted') ORDER BY 6 DESC LIMIT 100`
	}
	rows, err := r.pool.Query(ctx, query, bot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []contracts.LearningChange{}
	for rows.Next() {
		var row contracts.LearningChange
		var at time.Time
		if err := rows.Scan(&row.User, &row.Conversation, &row.Source, &row.Action, &row.Content, &at); err != nil {
			return nil, err
		}
		row.At = at.Format(time.RFC3339)
		out = append(out, row)
	}
	return out, rows.Err()
}
