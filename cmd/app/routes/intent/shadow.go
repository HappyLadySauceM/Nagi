package intent

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/types/common"
	conv "github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
	"github.com/HappyLadySauceM/Nagi/internal/intent/contracts"
)

// nextShadow samples a single committed decision during an administrator's request.
// nextShadow 在管理员请求存续期间采样指定群的一条已提交决策。
func (h *Handler) nextShadow(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	bot, err1 := strconv.ParseInt(r.URL.Query().Get("bot_id"), 10, 64)
	group, err2 := strconv.ParseInt(r.URL.Query().Get("group_id"), 10, 64)
	if err1 != nil || err2 != nil || bot <= 0 || group <= 0 || r.URL.Query().Get("enable") != "true" {
		common.WriteFailure(w, 400, "enable, bot_id and group_id required")
		return
	}
	live, ok := h.svcCtx.Decisions.(contracts.LiveDecisionReader)
	snapshots, canRead := h.svcCtx.Decisions.(snapshotSource)
	if !ok || !canRead || !h.accountAuditAllowed(r.Context(), bot) || h.svcCtx.Conversation == nil || h.svcCtx.IntentReplayer == nil {
		common.WriteFailure(w, 404, "shadow unavailable")
		return
	}
	select {
	case h.shadowSlots <- struct{}{}:
		defer func() { <-h.shadowSlots }()
	default:
		common.WriteFailure(w, 429, "shadow busy")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	conversation, found, err := h.svcCtx.Conversation.GetConversation(ctx, bot, conv.KindGroup, group)
	if err != nil || !found || conversation.ID == "" || conversation.BotID != bot || conversation.TargetID != group || conversation.Kind != conv.KindGroup {
		common.WriteFailure(w, 404, "shadow unavailable")
		return
	}
	stamp, allowed := h.auditAccountStamp(ctx, bot)
	visible, history := h.auditRecordAccess(ctx, bot, conversation.ID)
	if !allowed || stamp == "" || !visible || !history {
		common.WriteFailure(w, 404, "shadow unavailable")
		return
	}
	head, err := live.DecisionRunSnapshot(ctx, bot, contracts.LiveHistoryKey{})
	if err != nil || head.Scope != stamp {
		common.WriteFailure(w, 409, "shadow scope changed")
		return
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			w.WriteHeader(http.StatusNoContent)
			return
		case <-tick.C:
		}
		if !h.accountAuditAllowed(ctx, bot) {
			common.WriteFailure(w, 404, "shadow unavailable")
			return
		}
		batch, err := live.DecisionRunBatch(ctx, bot, head.Position, stamp)
		if err != nil || batch.Reset || batch.Scope != stamp {
			common.WriteFailure(w, 409, "shadow scope changed")
			return
		}
		head.Position = batch.Position
		for _, event := range batch.Events {
			id := event.Data.DecisionID
			if event.ConversationID != conversation.ID || event.Data.State != "completed" || id <= 0 {
				continue
			}
			result, ok := compareShadow(ctx, bot, group, conversation.ID, id, snapshots, live, h.svcCtx.IntentReplayer, func() bool { return h.auditStampCurrent(ctx, bot, stamp) })
			if !ok {
				common.WriteFailure(w, 409, "shadow unavailable for sample")
				return
			}
			common.WriteSuccess(w, result)
			return
		}
	}
}

type shadowRecalculator interface {
	Recalculate(context.Context, int64) (contracts.Run, contracts.Run, bool, error)
}
type shadowComparison struct {
	DecisionID int64
	Observed   string
	Candidate  string
	Changed    bool
}

func compareShadow(ctx context.Context, bot, group int64, conversation string, id int64, snapshots snapshotSource, live contracts.LiveDecisionReader, replay shadowRecalculator, current func() bool) (shadowComparison, bool) {
	if !current() {
		return shadowComparison{}, false
	}
	snap, err := snapshots.Snapshot(ctx, id)
	in := snap.Input
	if err != nil || in.Now.IsZero() || snap.Legacy() || len(snap.MissingFields) > 0 || in.Task.BotID != bot || in.Task.Kind != "group" || in.Task.TargetID != group || in.Task.ConversationID != conversation || !in.Policy.Enabled || !in.Policy.AllowHistoryRead || !in.Policy.StoreMessages {
		return shadowComparison{}, false
	}
	if snap.Classification.BackgroundEvidence != nil && len(snap.Classification.BackgroundEvidence.Memories) > 0 {
		return shadowComparison{}, false
	}
	if !snapshotSourcesRetained(ctx, live, bot, conversation, in) {
		return shadowComparison{}, false
	}
	if !current() {
		return shadowComparison{}, false
	}
	before, after, _, err := replay.Recalculate(ctx, id)
	if err != nil || after.Summary.Decision == "" || ctx.Err() != nil || !current() {
		return shadowComparison{}, false
	}
	comparable := after.Replay == nil || after.Replay.Status != "not_comparable"
	return shadowComparison{id, before.Summary.Decision, after.Summary.Decision, comparable && before.Summary.Decision != after.Summary.Decision}, true
}
