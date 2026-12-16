package infrastructure

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/HappyLadySauceM/Nagi/internal/conversation/contracts"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	models "github.com/HappyLadySauceM/Nagi/internal/models/contracts"
	"github.com/HappyLadySauceM/Nagi/pkg/contextbudget"
)

type Digest struct {
	Topics    []string `json:"topics"`
	Facts     []string `json:"facts"`
	Progress  []string `json:"progress"`
	Open      []string `json:"open"`
	Resolved  []string `json:"resolved"`
	Uncertain []string `json:"uncertain"`
}
type DigestState struct {
	ID       string
	Revision int64
	Summary  string
	Through  int64
	Cost     int
}
type DigestWorker struct {
	Repo     *Repo
	Settings func() contextbudget.Config
	Resolve  func(context.Context, string, int64, string, int64) (models.Resolved, error)
	Generate func(context.Context, models.Resolved, string, int) (string, error)
	Logger   *slog.Logger
}

func (r *Repo) Digest(ctx context.Context, q ContextQuery, profile models.Profile, policy int64) (DigestState, error) {
	var d DigestState
	err := r.pool.QueryRow(ctx, `SELECT d.id,d.revision,d.digest::text,COALESCE((d.sources->>-1)::bigint,0)
 FROM conversation_digests d JOIN conversations c ON c.id=d.conversation_id AND c.bot_id=d.bot_id
 WHERE d.bot_id=$1 AND d.conversation_id=$2 AND d.speaker_id=$3 AND d.policy_version=$4
 AND d.model_id=$5 AND d.model_version=$6 AND (d.sources->>-1)::bigint<$7 AND `+contracts.DigestValidSQL,
		q.Bot, q.Conversation, q.Speaker, policy, profile.ID, profile.Version, q.Trigger).Scan(&d.ID, &d.Revision, &d.Summary, &d.Through)
	if errors.Is(err, sql.ErrNoRows) {
		return DigestState{}, nil
	}
	d.Cost = q.Meter.Count(d.Summary)
	return d, err
}

func digestBatch(q ContextQuery, c contextbudget.Config, d DigestState, rows []domain.Message) []int64 {
	target := contextbudget.Share(q.Budget, c.CompressionTargetPercent) - d.Cost
	used := 0
	var ids []int64
	for _, m := range rows {
		if m.ID <= d.Through || m.SenderID != q.Bot && m.SenderID != q.Speaker && (q.Kind != "group" || !slices.Contains(q.Evidence, m.PlatformMessageID)) {
			continue
		}
		used += q.Meter.Count(m.Text) + 32
		if used > target && used > q.Meter.Count(m.Text)+32 {
			ids = append(ids, m.ID)
		}
	}
	if (used+d.Cost)*100 < q.Budget*c.CompressionThresholdPercent {
		return nil
	}
	slices.Reverse(ids)
	return ids
}

func (r *Repo) ScheduleDigest(ctx context.Context, q ContextQuery, c contextbudget.Config, p models.Profile, policy int64, d DigestState, rows []domain.Message) error {
	ids := digestBatch(q, c, d, rows)
	if len(ids) == 0 {
		return nil
	}
	raw, _ := json.Marshal(ids)
	_, err := r.pool.Exec(ctx, `INSERT INTO conversation_digests AS d(id,bot_id,conversation_id,speaker_id,policy_version,model_id,model_version,anchor_id,revision,digest,sources,pending,retry_at,updated_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,0,'{}','[]',$9,now(),now())
 ON CONFLICT(bot_id,conversation_id,speaker_id) DO UPDATE SET anchor_id=excluded.anchor_id,pending=excluded.pending,retry_at=now()
 WHERE d.pending='[]' AND d.revision=$10 AND d.id::text=$11 AND d.model_id=$6 AND d.model_version=$7 AND d.policy_version=$5`,
		uuid.NewString(), q.Bot, q.Conversation, q.Speaker, policy, p.ID, p.Version, q.Trigger, raw, d.Revision, d.ID)
	return err
}

func (w *DigestWorker) Run(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		run, cancel := context.WithTimeout(ctx, time.Minute)
		err := w.process(run)
		cancel()
		if err != nil && ctx.Err() == nil {
			w.Logger.Warn("conversation compression deferred", "error_type", fmt.Sprintf("%T", err))
		}
	}
}

func (w *DigestWorker) process(ctx context.Context) error {
	pool := w.Repo.pool
	_, err := pool.Exec(ctx, `DELETE FROM conversation_digests d WHERE NOT EXISTS(SELECT 1 FROM conversations c WHERE c.id=d.conversation_id AND c.bot_id=d.bot_id AND `+contracts.DigestValidSQL+`)`)
	if err != nil {
		return err
	}
	config := w.Settings()
	if !config.CompressionEnabled || config.SummaryPercent == 0 {
		return nil
	}
	var id, kind, model, prior string
	var rev, version, bot, target, speaker int64
	var ids []byte
	err = pool.QueryRow(ctx, `UPDATE conversation_digests d SET retry_at=clock_timestamp()+interval '5 minutes'
 FROM conversations c WHERE c.id=d.conversation_id AND c.bot_id=d.bot_id AND d.id=(
 SELECT id FROM conversation_digests WHERE retry_at<=now() ORDER BY retry_at LIMIT 1 FOR UPDATE SKIP LOCKED)
 AND `+contracts.DigestValidSQL+` RETURNING d.id,d.revision,d.bot_id,c.kind,c.target_id,d.speaker_id,d.model_id,d.model_version,d.digest::text,d.pending`).Scan(&id, &rev, &bot, &kind, &target, &speaker, &model, &version, &prior, &ids)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	resolved, err := w.Resolve(ctx, "generation", bot, kind, target)
	if err != nil {
		return err
	}
	p := resolved.Profile
	if p.ID != model || p.Version != version {
		_, err = pool.Exec(ctx, "DELETE FROM conversation_digests WHERE id=$1 AND revision=$2", id, rev)
		return err
	}
	meter := contextbudget.For(p.Model)
	window := contextbudget.Window(config.AgentTokens, p.ContextWindow)
	output := contextbudget.Share(contextbudget.Input(window, p.MaxOutputTokens), config.SummaryPercent)
	if p.MaxOutputTokens > 0 {
		output = min(output, p.MaxOutputTokens)
	}
	limit := contextbudget.Input(window, output) - 1024
	var prompt strings.Builder
	prompt.WriteString(prior)
	used := meter.Count(prior)
	rows, err := pool.Query(ctx, `SELECT m.sender_id,projected.body,m.created_at FROM jsonb_array_elements_text($1::jsonb) src
 JOIN messages m ON m.id=src.value::bigint `+contextProjection+` WHERE m.bot_id=$2 ORDER BY m.id`, ids, bot)
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var sender int64
		var body string
		var at time.Time
		if err := rows.Scan(&sender, &body, &at); err != nil {
			return err
		}
		role := "用户"
		if sender == bot {
			role = "助手"
		} else if sender != speaker {
			role = fmt.Sprintf("群友(%d)", sender)
		}
		line := fmt.Sprintf("\n%s %s %s", at.UTC().Format(time.RFC3339), role, body)
		used += meter.Count(line)
		if used > limit {
			break
		}
		prompt.WriteString(line)
		n++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if n == 0 {
		return errors.New("digest: no complete input")
	}
	latest, err := w.Resolve(ctx, "generation", bot, kind, target)
	if err != nil || latest.Profile.ID != model || latest.Profile.Version != version || w.Settings() != config {
		return err
	}
	var valid bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_digests d JOIN conversations c ON c.id=d.conversation_id WHERE d.id=$1 AND d.revision=$2 AND `+contracts.DigestValidSQL+`)`, id, rev).Scan(&valid); err != nil || !valid {
		return err
	}
	reply, err := w.Generate(ctx, resolved, prompt.String(), output)
	if err != nil {
		return err
	}
	var parsed Digest
	if json.Unmarshal([]byte(reply), &parsed) != nil || len(parsed.Topics) == 0 {
		return errors.New("digest: invalid response")
	}
	raw, _ := json.Marshal(parsed)
	count := meter.Count(string(raw))
	if count >= meter.Count(prompt.String()) || count > output {
		return errors.New("digest: no reduction")
	}
	_, err = pool.Exec(ctx, `UPDATE conversation_digests d SET digest=$3,sources=sources||(SELECT jsonb_agg(value ORDER BY ord) FROM jsonb_array_elements(d.pending) WITH ORDINALITY e(value,ord) WHERE ord<=$4),
 pending=COALESCE((SELECT jsonb_agg(value ORDER BY ord) FROM jsonb_array_elements(d.pending) WITH ORDINALITY e(value,ord) WHERE ord>$4),'[]'),
 retry_at=CASE WHEN jsonb_array_length(pending)>$4 THEN now() END,updated_at=now(),revision=revision+1
 FROM conversations c WHERE d.id=$1 AND d.revision=$2 AND c.id=d.conversation_id AND `+contracts.DigestValidSQL, id, rev, raw, n)
	return err
}

type ReplyContext struct {
	Messages []domain.Message
	Digest   DigestState
}

func (r *Repo) ReplyContext(ctx context.Context, q ContextQuery, c contextbudget.Config, p models.Profile, policy int64) (ReplyContext, error) {
	summary := contextbudget.Share(q.Budget, c.SummaryPercent)
	if !c.CompressionEnabled {
		summary = 0
	}
	recent := contextbudget.Share(q.Budget, c.RecentPercent)
	q.Budget = recent + summary
	rows, err := r.ContextHistory(ctx, q)
	if err != nil {
		return ReplyContext{}, err
	}
	var d DigestState
	if summary > 0 {
		_, err := r.pool.Exec(ctx, `DELETE FROM conversation_digests WHERE bot_id=$1 AND conversation_id=$2 AND speaker_id=$3 AND (model_id<>$4 OR model_version<>$5 OR policy_version<>$6) AND anchor_id<$7`, q.Bot, q.Conversation, q.Speaker, p.ID, p.Version, policy, q.Trigger)
		if err != nil {
			return ReplyContext{}, err
		}
		d, err = r.Digest(ctx, q, p, policy)
		if err != nil {
			return ReplyContext{}, err
		}
		if d.Cost > summary {
			d.Summary = ""
			d.Cost = 0
			d.Through = 0
		}
		if err = r.ScheduleDigest(ctx, q, c, p, policy, d, rows); err != nil {
			return ReplyContext{}, err
		}
	}
	if d.Cost == 0 {
		d = DigestState{}
	}
	left := q.Budget - d.Cost
	if recent == 0 {
		left = 0
	}
	kept := rows[:0]
	for _, m := range rows {
		if m.ID <= d.Through {
			continue
		}
		left -= q.Meter.Count(m.Text) + 32
		if left < 0 {
			break
		}
		kept = append(kept, m)
	}
	return ReplyContext{kept, d}, nil
}
