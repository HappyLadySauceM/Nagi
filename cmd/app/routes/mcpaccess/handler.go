package mcpaccess

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/HappyLadySauceM/Nagi/cmd/app/middleware"
	"github.com/HappyLadySauceM/Nagi/cmd/app/types/common"
	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/application"
	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
)

// Register mounts the console endpoints behind explicit administrator authentication.
// Register 将控制台端点挂载在显式管理员认证之后。
func Register(mux *http.ServeMux, service *application.Service) {
	h := handler{service: service}
	mux.HandleFunc("POST /api/v1/mcp/clients", admin(h.create))
	mux.HandleFunc("GET /api/v1/mcp/clients", admin(h.list))
	mux.HandleFunc("GET /api/v1/mcp/clients/{id}", admin(h.get))
	mux.HandleFunc("DELETE /api/v1/mcp/clients/{id}", admin(h.change("delete")))
	mux.HandleFunc("PUT /api/v1/mcp/clients/{id}", admin(h.edit))
	mux.HandleFunc("POST /api/v1/mcp/clients/{id}/disable", admin(h.change("disable")))
	mux.HandleFunc("POST /api/v1/mcp/clients/{id}/revoke", admin(h.change("revoke")))
	mux.HandleFunc("POST /api/v1/mcp/clients/{id}/rotate", admin(h.change("rotate")))
	mux.HandleFunc("GET /api/v1/mcp/conversations", admin(h.conversations))
	mux.HandleFunc("GET /api/v1/mcp/audit", admin(h.audit))
}

type handler struct {
	service *application.Service
}

func admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if middleware.ActorFrom(r.Context()) != "admin" {
			common.WriteFailure(w, http.StatusForbidden, "explicit administrator authentication required")
			return
		}
		next(w, r)
	}
}

func (h handler) create(w http.ResponseWriter, r *http.Request) {
	var body contracts.ClientSettings
	if !decode(w, r, &body) {
		return
	}
	result, err := h.service.Create(r.Context(), body)
	respond(w, result, err)
}

func (h handler) list(w http.ResponseWriter, r *http.Request) {
	after, ok := cursor(r, "after_id", 0)
	limit, limitOK := cursor(r, "limit", 50)
	if !ok || !limitOK || limit > 100 {
		respond(w, nil, application.ErrInvalid)
		return
	}
	result, err := h.service.List(r.Context(), after, int(limit))
	respond(w, result, err)
}

func (h handler) get(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		respond(w, nil, application.ErrInvalid)
		return
	}
	result, err := h.service.Get(r.Context(), id)
	respond(w, result, err)
}

func (h handler) edit(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		respond(w, nil, application.ErrInvalid)
		return
	}
	var body struct {
		contracts.ClientSettings
		Version int64 `json:"version"`
		Enabled *bool `json:"enabled"`
	}
	if !decode(w, r, &body) {
		return
	}
	result, err := h.service.Edit(r.Context(), id, body.Version, body.ClientSettings, body.Enabled)
	respond(w, result, err)
}

func (h handler) change(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id < 1 {
			respond(w, nil, application.ErrInvalid)
			return
		}
		var body struct {
			Version int64 `json:"version"`
		}
		if !decode(w, r, &body) {
			return
		}
		switch action {
		case "delete":
			err := h.service.Delete(r.Context(), id, body.Version)
			respond(w, err == nil, err)
		case "disable":
			result, err := h.service.Disable(r.Context(), id, body.Version)
			respond(w, result, err)
		case "revoke":
			result, err := h.service.Revoke(r.Context(), id, body.Version)
			respond(w, result, err)
		case "rotate":
			result, err := h.service.Rotate(r.Context(), id, body.Version)
			respond(w, result, err)
		}
	}
}

func (h handler) conversations(w http.ResponseWriter, r *http.Request) {
	client, clientOK := cursor(r, "client_id", 0)
	before, beforeOK := cursor(r, "before_id", 0)
	limit, limitOK := cursor(r, "limit", 50)
	if !clientOK || !beforeOK || !limitOK || limit > 100 {
		respond(w, nil, application.ErrInvalid)
		return
	}
	result, err := h.service.Conversations(r.Context(), application.AuditQuery{
		ClientID: client, BeforeID: before, Limit: int(limit),
	})
	respond(w, result, err)
}

func (h handler) audit(w http.ResponseWriter, r *http.Request) {
	thread, threadOK := cursor(r, "conversation_id", 0)
	client, clientOK := cursor(r, "client_id", 0)
	before, beforeOK := cursor(r, "before_id", 0)
	limit, limitOK := cursor(r, "limit", 50)
	if !threadOK || !clientOK || !beforeOK || !limitOK || limit > 100 {
		respond(w, nil, application.ErrInvalid)
		return
	}
	result, err := h.service.ListAudit(r.Context(), application.AuditQuery{
		ConversationID: thread, ClientID: client, BeforeID: before, Limit: int(limit),
	})
	respond(w, result, err)
}

func cursor(r *http.Request, name string, fallback int64) (int64, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback, true
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	return value, err == nil && value > 0
}

func decode(w http.ResponseWriter, r *http.Request, body any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(body); err == nil && decoder.Decode(new(any)) == io.EOF {
		return true
	}
	respond(w, nil, application.ErrInvalid)
	return false
}

func respond(w http.ResponseWriter, result any, err error) {
	switch {
	case err == nil:
		common.WriteSuccess(w, result)
	case errors.Is(err, application.ErrInvalid):
		common.WriteFailure(w, http.StatusBadRequest, "invalid MCP access request")
	case errors.Is(err, application.ErrNotFound):
		common.WriteFailure(w, http.StatusNotFound, "MCP client not found")
	case errors.Is(err, application.ErrConflict):
		common.WriteFailure(w, http.StatusConflict, "MCP client state conflict")
	default:
		common.WriteFailure(w, http.StatusServiceUnavailable, "MCP access unavailable")
	}
}
