package intent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/types/common"
	"github.com/google/uuid"
)

// Stream only fresh authorized assistant text. Reconnection starts from the current snapshot.
// 仅传输仍获准的生成正文。重新连接时只读取当前快照。
func (h *Handler) draftStream(w http.ResponseWriter, r *http.Request) {
	repo, bot, _, ok := h.liveAccess(w, r)
	if !ok {
		return
	}
	conversation := r.PathValue("id")
	id, err := uuid.Parse(conversation)
	if err != nil || id.String() != conversation {
		common.WriteFailure(w, 400, "invalid conversation")
		return
	}
	ctx := r.Context()
	if _, history := h.auditRecordAccess(ctx, bot, conversation); !history || h.svcCtx.Drafts == nil {
		common.WriteFailure(w, 404, "conversation unavailable")
		return
	}
	select {
	case h.liveSlots <- struct{}{}:
		defer func() { <-h.liveSlots }()
	default:
		common.WriteFailure(w, 503, "too many live streams")
		return
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	emit := func(event string, payload any) error {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		if err = rc.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
			return err
		}
		if _, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return err
		}
		if err = rc.Flush(); err != nil {
			return err
		}
		return rc.SetWriteDeadline(time.Time{})
	}
	tick := time.NewTicker(80 * time.Millisecond)
	defer tick.Stop()
	seen := map[string]string{}
	var next time.Time
	for {
		now := time.Now()
		frames := h.svcCtx.Drafts.Snapshot(bot, conversation)
		if len(frames) > 0 || !now.Before(next) {
			if _, read := h.auditRecordAccess(ctx, bot, conversation); !read {
				_ = emit("reset", nil)
				return
			}
		}
		if !now.Before(next) {
			if emit("heartbeat", nil) != nil {
				return
			}
			next = now.Add(liveHeartbeat)
		}
		active := map[string]string{}
		for _, frame := range frames {
			if ok, err := repo.DecisionSourceAccess(ctx, bot, conversation, frame.Source); err != nil || !ok {
				continue
			}
			if ok, err := repo.DecisionJobAccess(ctx, bot, frame.Job); err != nil || !ok {
				continue
			}
			active[frame.ID] = frame.Text
		}
		for attempt := range seen {
			if _, still := active[attempt]; !still && emit("clear", attempt) != nil {
				return
			}
		}
		for _, frame := range frames {
			if text, ok := active[frame.ID]; !ok || seen[frame.ID] == text {
				continue
			}
			event := "snapshot"
			if previous, exists := seen[frame.ID]; exists && strings.HasPrefix(frame.Text, previous) {
				event = "delta"
				frame.Text = frame.Text[len(previous):]
			}
			if emit(event, frame) != nil {
				return
			}
		}
		seen = active
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
