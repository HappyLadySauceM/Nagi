package infrastructure

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

type impressionQuery func(context.Context, string, ...any) *sql.Row

func (r *Repo) ImpressionSnapshot(ctx context.Context, in contracts.ProfileRequest) (contracts.Impression, error) {
	return readImpression(ctx, r.pool.QueryRow, in)
}

// Rebuild from the same live sources inside the delivery transaction.
// 投递事务内从同一组实时有效的来源重新计算。
func readImpression(ctx context.Context, query impressionQuery, in contracts.ProfileRequest) (contracts.Impression, error) {
	var out contracts.Impression
	if in.ConversationID == "" || in.UserID <= 0 || in.UserID == in.BotID || in.Kind != "group" && (in.Kind != "private" || in.UserID != in.TargetID) {
		return out, nil
	}
	var raw []byte
	err := query(ctx, `WITH signals AS (
 SELECT o.id,o.trait,o.revision,o.observed_at AS at,md5(trim(s.body)) AS digest`+liveObservations+`
 AND o.dimension<>'阶段状态' AND s.kind=$5 AND s.target_id=$6 AND o.state='active' ORDER BY o.observed_at DESC,o.id LIMIT 1500),
 peers(g,c,u,p,sent,received,days,last_at,mid,help,humor,groups) AS (`+relationQuery+`)
 SELECT json_build_object('signals',(SELECT json_agg(signals ORDER BY at DESC,id) FROM signals),
 'familiar',EXISTS(SELECT FROM peers WHERE g=$6::bigint::text AND p=$1::bigint::text AND days>=3 AND least(sent,received)>=3))
 FROM conversations WHERE id::text=$4 AND kind=$5 AND target_id=$6 AND bot_id=$1`, in.BotID, "personal", in.UserID, in.ConversationID, in.Kind, in.TargetID).Scan(&raw)
	if err == sql.ErrNoRows {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var data struct {
		Signals []struct {
			ID, Trait, Digest string
			At                time.Time
			Revision          int64
		}
		Familiar bool
	}
	if err = json.Unmarshal(raw, &data); err != nil {
		return out, err
	}
	var rows []domain.Behavior
	for _, s := range data.Signals {
		// Never pass a free-form excerpt to either model as an instruction.
		// 只传受限标签，不将自由摘录作为模型指令。
		if s.Trait == "讨论话题" || s.Trait == "使用口头禅" {
			continue
		}
		rows = append(rows, domain.Behavior{At: s.At, Trait: s.Trait, Digest: s.Digest})
	}
	view := domain.SummarizeBehavior(rows, false, time.Now())
	text := view.Summary
	if data.Familiar {
		text += "对方在本群与你经常互动。"
	}
	if text == "" {
		return out, nil
	}
	out.Text = text + view.Guidance
	out.Intent = "仅辅助理解语气，不改变参与条件。" + text
	out.Version = fmt.Sprintf("%x", sha256.Sum256(append(raw, out.Text...)))
	return out, nil
}
