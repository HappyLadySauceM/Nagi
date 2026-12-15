package infrastructure

import (
	"context"
	"github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/google/uuid"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

const liveObservations = ` FROM memory_observations o JOIN memory_observation_sources x ON x.observation_id=o.id
 JOIN (` + socialSources + `) s ON s.id=x.message_id AND s.bot_id=o.bot_id AND s.sender_id=o.user_id AND s.event_id=o.event_id AND s.conversation_id=o.conversation_id
 WHERE o.bot_id=$1 AND (($2='personal' AND o.user_id=$3) OR ($2='group' AND s.kind='group' AND s.target_id=$3))
 AND ($4='' OR s.conversation_id::text=$4)`

func (r *Repo) SocialProfile(ctx context.Context, q domain.ProfileConsoleQuery, conversation string) (domain.SocialView, error) {
	args := []any{q.BotID, q.Kind, q.ID, conversation}
	rows, err := r.pool.Query(ctx, `SELECT o.id::text,o.user_id::text,s.conversation_id::text,s.kind,s.target_id::text,s.id::text,o.trait,o.detail,o.observed_at,o.revision,md5(trim(s.body))`+liveObservations+` AND o.state='active' ORDER BY o.observed_at DESC,o.id LIMIT 1500`, args...)
	if err != nil {
		return domain.SocialView{}, err
	}
	defer rows.Close()
	var evidence []domain.Behavior
	for rows.Next() {
		var b domain.Behavior
		if err := rows.Scan(&b.ID, &b.User, &b.Conversation, &b.Kind, &b.Target, &b.Message, &b.Trait, &b.Detail, &b.At, &b.Revision, &b.Digest); err != nil {
			return domain.SocialView{}, err
		}
		evidence = append(evidence, b)
	}
	if err := rows.Err(); err != nil {
		return domain.SocialView{}, err
	}
	view := domain.SummarizeBehavior(evidence, q.Kind == "group", time.Now())
	view.Relationships, err = r.relationships(ctx, q, conversation)
	if err != nil {
		return view, err
	}
	if conversation != "" {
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
