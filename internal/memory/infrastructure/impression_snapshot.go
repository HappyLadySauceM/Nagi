package infrastructure

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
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
 AND o.dimension NOT IN ('阶段状态','情景记忆') AND o.trait NOT IN ('讨论话题','使用口头禅') AND s.kind=$5 AND s.target_id=$6 AND o.state='active' ORDER BY o.observed_at DESC,o.id LIMIT 1500),
 peers(g,c,u,p,sent,received,days,last_at,mid,help,humor,groups) AS (`+relationQuery+`)
 SELECT json_build_object('signals',(SELECT json_agg(signals ORDER BY at DESC,id) FROM signals),
 'help',EXISTS(SELECT FROM peers WHERE p=$1::bigint::text AND help>=2 AND days>=2),
 'joke',EXISTS(SELECT FROM peers WHERE p=$1::bigint::text AND humor>=2 AND days>=2),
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
		Familiar, Help, Joke bool
	}
	if err = json.Unmarshal(raw, &data); err != nil {
		return out, err
	}
	// Bind the original sources, including their revision, without retaining excerpts.
	// 绑定原始来源及修订版本，不保留消息摘录。
	var sources []string
	var rows []domain.Behavior
	for _, s := range data.Signals {
		// Never pass a free-form excerpt to either model as an instruction.
		// 只传受限标签，不将自由摘录作为模型指令。
		key := sha256.Sum256([]byte(fmt.Sprintf("%s/%d/%s/%d/%s", s.ID, s.Revision, s.Trait, s.At.UnixMicro(), s.Digest)))
		sources = append(sources, base64.RawURLEncoding.EncodeToString(key[:]))
		rows = append(rows, domain.Behavior{At: s.At, Trait: s.Trait, Digest: s.Digest})
	}
	view := domain.SummarizeBehavior(rows, false, time.Now())
	text := view.Summary
	if data.Familiar {
		sources = append(sources, "Familiar")
		out.Relation += "对方在本群与你经常互动。"
	}
	if data.Help {
		sources = append(sources, "Help")
		out.Relation += "对方曾多次主动帮忙，可以就相关细节请教对方。"
	}
	if data.Joke {
		sources = append(sources, "Joke")
		out.Relation += "对方曾与你开玩笑，轻松话题可顺势接梗。"
	}
	if text == "" && out.Relation == "" {
		return out, nil
	}
	out.Sources = strings.Join(sources, " ")
	out.Text = text + view.Guidance
	out.Intent = "仅辅助理解语气，不改变参与条件。" + text + out.Relation
	out.Version = fmt.Sprintf("%x", sha256.Sum256(append(raw, (out.Text+out.Relation)...)))
	return out, nil
}
