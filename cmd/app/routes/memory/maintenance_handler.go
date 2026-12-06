package memory

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/HappyLadySauceM/Nagi/cmd/app/types/common"
)

func memoryMaintenanceQuery(w http.ResponseWriter, r *http.Request) (int64, int, int, bool) {
	q := r.URL.Query()
	bot, err := strconv.ParseInt(q.Get("bot_id"), 10, 64)
	if err != nil || bot <= 0 {
		common.WriteFailure(w, http.StatusBadRequest, "bot_id is required")
		return 0, 0, 0, false
	}
	page, limit := 1, 20
	for key, value := range map[string]*int{"page": &page, "limit": &limit} {
		if raw := q.Get(key); raw != "" {
			number, err := strconv.Atoi(raw)
			if err != nil || number < 1 || key == "limit" && number > 100 || number > 10000 {
				common.WriteFailure(w, http.StatusBadRequest, "invalid pagination")
				return 0, 0, 0, false
			}
			*value = number
		}
	}
	return bot, page, limit, true
}

func (h *Handler) ListMaintenanceJobs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireDB(w) {
		return
	}
	bot, page, limit, ok := memoryMaintenanceQuery(w, r)
	if !ok {
		return
	}
	status := r.URL.Query().Get("status")
	if !slices.Contains([]string{"", "running", "succeeded", "failed"}, status) {
		common.WriteFailure(w, http.StatusBadRequest, "invalid maintenance status")
		return
	}
	items, total, err := h.svcCtx.Memory.ListMaintenanceJobs(r.Context(), bot, status, page, limit)
	if err != nil {
		common.WriteFailure(w, http.StatusInternalServerError, "list maintenance jobs failed")
		return
	}
	common.WriteSuccess(w, map[string]any{"items": items, "total": total, "page": page, "limit": limit})
}

func (h *Handler) RetryMaintenanceJob(w http.ResponseWriter, r *http.Request) {
	if !h.requireDB(w) {
		return
	}
	bot, _, _, ok := memoryMaintenanceQuery(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validMemoryID(id) {
		common.WriteFailure(w, http.StatusBadRequest, "invalid maintenance job id")
		return
	}
	queued, err := h.svcCtx.Memory.RetryMaintenanceJob(r.Context(), bot, id)
	if err != nil {
		common.WriteFailure(w, http.StatusInternalServerError, "retry maintenance job failed")
		return
	}
	if !queued {
		common.WriteFailure(w, http.StatusConflict, "maintenance job not retryable")
		return
	}
	common.WriteSuccess(w, map[string]bool{"queued": true})
}

func (h *Handler) ListMemoryEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireDB(w) {
		return
	}
	bot, page, limit, ok := memoryMaintenanceQuery(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validMemoryID(id) {
		common.WriteFailure(w, http.StatusBadRequest, "invalid memory id")
		return
	}
	items, total, found, err := h.svcCtx.Memory.ListMemoryEvents(r.Context(), bot, id, page, limit)
	if err != nil {
		common.WriteFailure(w, http.StatusInternalServerError, "list memory events failed")
		return
	}
	if !found {
		common.WriteFailure(w, http.StatusNotFound, "memory_not_found")
		return
	}
	common.WriteSuccess(w, map[string]any{"items": items, "total": total, "page": page, "limit": limit})
}
