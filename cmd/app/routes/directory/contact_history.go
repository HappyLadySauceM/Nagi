package directory

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/cmd/app/middleware"
	"github.com/HappyLadySauceM/Nagi/cmd/app/types/common"
	"github.com/HappyLadySauceM/Nagi/internal/conversation/domain"
)

func (h *Handler) contactHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if actor := middleware.ActorFrom(r.Context()); actor != "admin" && actor != "local" {
		common.WriteFailure(w, http.StatusForbidden, "administrator required")
		return
	}
	if h.svcCtx.Conversation == nil || h.svcCtx.Accounts == nil {
		common.WriteFailure(w, http.StatusServiceUnavailable, "history unavailable")
		return
	}
	q, valid := historyQuery(r)
	if !valid {
		common.WriteFailure(w, http.StatusBadRequest, "invalid history query")
		return
	}
	if _, ok := h.svcCtx.Accounts.Lookup(q.BotID); !ok {
		common.WriteFailure(w, http.StatusNotFound, "bot account not found")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	result, err := h.svcCtx.Conversation.ContactHistory(ctx, q)
	if err != nil {
		common.WriteFailure(w, http.StatusServiceUnavailable, "history unavailable")
		return
	}
	common.WriteSuccess(w, result)
}

func historyQuery(r *http.Request) (domain.ContactHistoryQuery, bool) {
	params := r.URL.Query()
	q := domain.ContactHistoryQuery{ConversationID: r.PathValue("id"), Search: strings.TrimSpace(params.Get("q"))}
	if q.ConversationID != "" {
		id, err := uuid.Parse(q.ConversationID)
		if err != nil || id.String() != q.ConversationID {
			return q, false
		}
	}
	for key, dst := range map[string]*int64{"bot_id": &q.BotID, "user_id": &q.UserID, "group_id": &q.GroupID, "before": &q.Before, "anchor": &q.Anchor} {
		if !params.Has(key) {
			continue
		}
		n, err := strconv.ParseInt(params.Get(key), 10, 64)
		if err != nil || n <= 0 {
			return q, false
		}
		*dst = n
	}
	for key, dst := range map[string]**time.Time{"from": &q.From, "until": &q.Until} {
		if !params.Has(key) {
			continue
		}
		t, err := time.Parse(time.RFC3339, params.Get(key))
		if err != nil {
			return q, false
		}
		*dst = &t
	}
	return q, q.BotID > 0 && (q.UserID > 0) != (q.GroupID > 0) && (q.Before == 0 || q.Anchor == 0) &&
		(q.From == nil || q.Until == nil || q.From.Before(*q.Until)) && utf8.RuneCountInString(q.Search) <= 100 && !strings.ContainsRune(q.Search, 0)
}
