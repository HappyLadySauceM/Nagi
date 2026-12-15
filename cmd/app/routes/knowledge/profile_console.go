package knowledge

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/HappyLadySauceM/Nagi/cmd/app/middleware"
	"github.com/HappyLadySauceM/Nagi/cmd/app/types/common"
	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/domain"
)

func (h *Handler) profileQuery(w http.ResponseWriter, r *http.Request) (domain.ProfileConsoleQuery, bool) {
	var query domain.ProfileConsoleQuery
	switch middleware.ActorFrom(r.Context()) {
	case "admin", "local":
	default:
		common.WriteFailure(w, http.StatusForbidden, "administrator required")
		return query, false
	}
	w.Header().Set("Cache-Control", "no-store")
	if h.svcCtx.Memory == nil || h.svcCtx.Accounts == nil {
		common.WriteFailure(w, http.StatusServiceUnavailable, "memory profiles unavailable")
		return query, false
	}
	params := r.URL.Query()
	bot, err := strconv.ParseInt(params.Get("bot_id"), 10, 64)
	if err != nil || bot <= 0 {
		common.WriteFailure(w, http.StatusBadRequest, "invalid bot_id")
		return query, false
	}
	if _, ok := h.svcCtx.Accounts.Lookup(bot); !ok {
		common.WriteFailure(w, http.StatusNotFound, "bot account not found")
		return query, false
	}
	query.BotID = bot
	query.Kind = r.PathValue("kind")
	if query.Kind == "" {
		query.Kind = params.Get("kind")
	}
	if query.Kind != "personal" && query.Kind != "group" {
		common.WriteFailure(w, http.StatusBadRequest, "invalid profile kind")
		return query, false
	}
	if raw := r.PathValue("profile"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			common.WriteFailure(w, http.StatusBadRequest, "invalid profile identifier")
			return query, false
		}
		query.ID = id
	}
	query.Page, query.Limit = 1, 20
	for _, paging := range []struct {
		key   string
		value *int
		max   int
	}{{"page", &query.Page, 1_000_000}, {"limit", &query.Limit, 100}} {
		if raw := params.Get(paging.key); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 || value > paging.max {
				common.WriteFailure(w, http.StatusBadRequest, "invalid profile pagination")
				return query, false
			}
			*paging.value = value
		}
	}
	query.Query = strings.TrimSpace(params.Get("q"))
	if utf8.RuneCountInString(query.Query) > 100 || strings.ContainsRune(query.Query, 0) {
		common.WriteFailure(w, http.StatusBadRequest, "invalid profile search")
		return query, false
	}
	return query, true
}

func writeProfileError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrProfileConsoleUnavailable):
		common.WriteFailure(w, http.StatusServiceUnavailable, "memory profiles unavailable")
	case errors.Is(err, domain.ErrProfileEntryMissing), errors.Is(err, memoryapp.ErrMemoryNotFound):
		common.WriteFailure(w, http.StatusNotFound, "memory profile entry not found")
	case errors.Is(err, memoryapp.ErrMemoryStatusConflict):
		common.WriteFailure(w, http.StatusConflict, "memory profile entry changed")
	case errors.Is(err, memoryapp.ErrInvalidID), errors.Is(err, memoryapp.ErrMemoryInvalid):
		common.WriteFailure(w, http.StatusBadRequest, "invalid memory profile change")
	default:
		common.WriteFailure(w, http.StatusInternalServerError, "memory profile operation failed")
	}
}

func (h *Handler) listProfiles(w http.ResponseWriter, r *http.Request) {
	query, ok := h.profileQuery(w, r)
	if !ok {
		return
	}
	result, err := h.svcCtx.Memory.ListProfiles(r.Context(), query)
	if err != nil {
		writeProfileError(w, err)
		return
	}
	common.WriteSuccess(w, result)
}

func (h *Handler) profileDetail(w http.ResponseWriter, r *http.Request) {
	query, ok := h.profileQuery(w, r)
	if !ok {
		return
	}
	query.View = r.URL.Query().Get("view")
	switch query.View {
	case "", "current", "archived", "portrait", "observations":
	default:
		common.WriteFailure(w, http.StatusBadRequest, "invalid profile view")
		return
	}
	result, err := h.svcCtx.Memory.ProfileDetail(r.Context(), query)
	if err != nil {
		writeProfileError(w, err)
		return
	}
	common.WriteSuccess(w, result)
}

func (h *Handler) changeProfileEntry(w http.ResponseWriter, r *http.Request) {
	query, ok := h.profileQuery(w, r)
	if !ok {
		return
	}
	entry, err := uuid.Parse(r.PathValue("entry"))
	if err != nil {
		common.WriteFailure(w, http.StatusBadRequest, "invalid profile entry identifier")
		return
	}
	var body struct {
		Action            domain.MemoryAction `json:"action"`
		SourceKind        string              `json:"source_kind"`
		SourceID          string              `json:"source_id"`
		ExpectedUpdatedAt time.Time           `json:"expected_updated_at"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || !errors.Is(decoder.Decode(new(json.RawMessage)), io.EOF) {
		common.WriteFailure(w, http.StatusBadRequest, "invalid profile entry change")
		return
	}
	switch body.Action {
	case domain.MemoryArchive, domain.MemoryRestore, domain.MemoryPin, domain.MemoryUnpin, domain.MemoryForget:
	case domain.MemoryDisableSharing:
		if query.Kind != "personal" || body.SourceKind != "group" {
			common.WriteFailure(w, http.StatusBadRequest, "invalid sharing source")
			return
		}
	default:
		common.WriteFailure(w, http.StatusBadRequest, "invalid profile entry action")
		return
	}
	sourceID, err := strconv.ParseInt(body.SourceID, 10, 64)
	if err != nil || sourceID <= 0 || body.ExpectedUpdatedAt.IsZero() ||
		(body.SourceKind != "group" && body.SourceKind != "private") ||
		(query.Kind == "group" && (body.SourceKind != "group" || sourceID != query.ID)) ||
		(body.SourceKind == "private" && sourceID != query.ID) {
		common.WriteFailure(w, http.StatusBadRequest, "invalid profile entry source or revision")
		return
	}
	change := domain.ProfileConsoleChange{
		BotID: query.BotID, ProfileID: query.ID, Kind: query.Kind, EntryID: entry.String(),
		SourceID: sourceID, SourceKind: body.SourceKind,
		Action: body.Action, ExpectedUpdatedAt: body.ExpectedUpdatedAt,
	}
	if err := h.svcCtx.Memory.ChangeProfileEntry(r.Context(), change); err != nil {
		writeProfileError(w, err)
		return
	}
	common.WriteSuccess(w, nil)
}

func (h *Handler) writeProfileEntry(w http.ResponseWriter, r *http.Request) {
	query, ok := h.profileQuery(w, r)
	if !ok {
		return
	}
	var body struct {
		SourceConversationID string    `json:"source_conversation_id"`
		SourceMessageID      string    `json:"source_message_id"`
		Category             string    `json:"category"`
		Content              string    `json:"content"`
		ExpectedUpdatedAt    time.Time `json:"expected_updated_at"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || !errors.Is(decoder.Decode(new(json.RawMessage)), io.EOF) {
		common.WriteFailure(w, http.StatusBadRequest, "invalid profile entry")
		return
	}
	conversation, conversationErr := uuid.Parse(body.SourceConversationID)
	messageID, messageErr := strconv.ParseInt(body.SourceMessageID, 10, 64)
	category, content := strings.TrimSpace(body.Category), strings.TrimSpace(body.Content)
	if conversationErr != nil || conversation == uuid.Nil || messageErr != nil || messageID <= 0 ||
		category == "" || utf8.RuneCountInString(category) > 80 || strings.ContainsRune(category, 0) ||
		content == "" || utf8.RuneCountInString(content) > 500 || strings.ContainsRune(content, 0) {
		common.WriteFailure(w, http.StatusBadRequest, "invalid profile entry content or source")
		return
	}
	write := domain.ProfileEntryWrite{
		BotID: query.BotID, Kind: query.Kind, ProfileID: query.ID, Content: content, Category: category,
		SourceConversationID: conversation.String(), SourceMessageID: messageID, Actor: middleware.ActorFrom(r.Context()),
	}
	if raw := r.PathValue("entry"); raw != "" {
		entry, err := uuid.Parse(raw)
		if err != nil || entry == uuid.Nil || body.ExpectedUpdatedAt.IsZero() {
			common.WriteFailure(w, http.StatusBadRequest, "invalid profile entry identifier or revision")
			return
		}
		write.EntryID, write.ExpectedUpdatedAt = entry.String(), body.ExpectedUpdatedAt
	}
	id, err := h.svcCtx.Memory.WriteProfileEntry(r.Context(), write)
	if err != nil {
		writeProfileError(w, err)
		return
	}
	common.WriteSuccess(w, map[string]string{"id": id})
}

func (h *Handler) changeObservation(w http.ResponseWriter, r *http.Request) {
	query, ok := h.profileQuery(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("entry"))
	var edit domain.ObservationEdit
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if err != nil || decoder.Decode(&edit) != nil || decoder.Decode(new(any)) != io.EOF || edit.Revision < 1 {
		common.WriteFailure(w, http.StatusBadRequest, "invalid observation")
		return
	}
	if err = h.svcCtx.Memory.ChangeObservation(r.Context(), query, id, edit); err != nil {
		writeProfileError(w, err)
		return
	}
	common.WriteSuccess(w, struct{}{})
}

func (h *Handler) learningChanges(w http.ResponseWriter, r *http.Request) {
	q, ok := h.profileQuery(w, r)
	if !ok {
		return
	}
	result, err := h.svcCtx.Memory.LearningChanges(r.Context(), q.BotID, r.URL.Query().Get("view") == "corrections")
	if err != nil {
		writeProfileError(w, err)
		return
	}
	common.WriteSuccess(w, result)
}
