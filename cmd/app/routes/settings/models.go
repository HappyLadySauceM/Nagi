package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/HappyLadySauceM/Nagi/cmd/app/middleware"
	"github.com/HappyLadySauceM/Nagi/cmd/app/types/common"
	app "github.com/HappyLadySauceM/Nagi/internal/settings/application"
	settingsdomain "github.com/HappyLadySauceM/Nagi/internal/settings/domain"
	"net/http"
	"strings"
)

func (h *Handler) registerModels(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if h.requireService(w) {
			common.WriteSuccess(w, h.svcCtx.Settings.Models())
		}
	})
	mux.HandleFunc("POST /api/v1/models", h.saveModel)
	mux.HandleFunc("PUT /api/v1/models/{id}", h.saveModel)
	mux.HandleFunc("DELETE /api/v1/models/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !h.requireService(w) {
			return
		}
		var body struct{ Version int64 }
		if !decodeModelBody(w, r, &body) {
			return
		}
		v, err := h.svcCtx.Settings.DeleteModel(r.Context(), r.PathValue("id"), body.Version, middleware.ActorFrom(r.Context()))
		h.modelResult(w, v, err)
	})
	mux.HandleFunc("PATCH /api/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if !h.requireService(w) {
			return
		}
		var body struct {
			Defaults    map[string]string
			Cookie      *string
			ClearCookie bool
			Version     int64
		}
		if !decodeModelBody(w, r, &body) {
			return
		}
		v, err := h.svcCtx.Settings.ConfigureModels(r.Context(), body.Defaults, body.Cookie, body.ClearCookie, body.Version, middleware.ActorFrom(r.Context()))
		h.modelResult(w, v, err)
	})
	mux.HandleFunc("PUT /api/v1/models/selection", func(w http.ResponseWriter, r *http.Request) {
		if !h.requireService(w) {
			return
		}
		var body struct {
			BotID    int64
			Kind     string
			TargetID int64
			ModelID  string
			Version  int64
		}
		if !decodeModelBody(w, r, &body) {
			return
		}
		err := h.svcCtx.Settings.SelectModel(r.Context(), body.BotID, body.Kind, body.TargetID, body.ModelID, body.Version, middleware.ActorFrom(r.Context()))
		h.modelResult(w, h.svcCtx.Settings.Models(), err)
	})
	mux.HandleFunc("PATCH /api/v1/settings", h.patchSettings)
}
func decodeModelBody(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		common.WriteFailure(w, 400, "invalid request body")
		return false
	}
	return true
}
func (h *Handler) saveModel(w http.ResponseWriter, r *http.Request) {
	if !h.requireService(w) {
		return
	}
	var body app.ModelEdit
	if !decodeModelBody(w, r, &body) {
		return
	}
	v, err := h.svcCtx.Settings.SaveModel(r.Context(), r.PathValue("id"), body, middleware.ActorFrom(r.Context()))
	h.modelResult(w, v, err)
}
func (h *Handler) modelResult(w http.ResponseWriter, v any, err error) {
	if err == nil {
		common.WriteSuccess(w, v)
		return
	}
	if errors.Is(err, app.ErrConflict) {
		common.WriteFailure(w, 409, "configuration changed; reload before saving")
		return
	}
	common.WriteFailure(w, 400, err.Error())
}
func (h *Handler) patchSettings(w http.ResponseWriter, r *http.Request) {
	if !h.requireService(w) {
		return
	}
	var body struct {
		Version  int64
		Sections map[string]json.RawMessage
	}
	if !decodeModelBody(w, r, &body) {
		return
	}
	actor := middleware.ActorFrom(r.Context())
	_, adjudication := body.Sections["ContinuationAdjudication"]
	_, participation := body.Sections["GroupParticipation"]
	if (adjudication || participation) && actor != "admin" && actor != "local" {
		common.WriteFailure(w, http.StatusForbidden, "需要系统设置管理权限")
		return
	}
	invalidSection := fmt.Errorf("invalid settings section")
	view, err := h.svcCtx.Settings.Patch(r.Context(), body.Version, actor, func(next *settingsdomain.Settings) error {
		for section, raw := range body.Sections {
			var target any
			switch section {
			case "AI":
				target = &next.AI
			case "Role":
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw, &fields); err != nil {
					return invalidSection
				}
				for name := range fields {
					if strings.EqualFold(name, "CallNames") {
						next.Role.CallNames = nil
						break
					}
				}
				target = &next.Role
			case "Context":
				target = &next.Context
			case "SemanticV3Groups":
				target = &next.SemanticV3Groups
			case "GroupParticipation":
				var config *settingsdomain.GroupParticipation
				decoder := json.NewDecoder(strings.NewReader(string(raw)))
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&config); err != nil {
					return invalidSection
				}
				next.GroupParticipation = config
				continue
			case "ContinuationAdjudication":
				var config *settingsdomain.ContinuationAdjudication
				decoder := json.NewDecoder(strings.NewReader(string(raw)))
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&config); err != nil {
					return invalidSection
				}
				next.ContinuationAdjudication = config
				continue
			case "Intent":
				target = &next.Intent
			case "Agent":
				target = &next.Agent
			case "Messages":
				target = &next.Messages
			case "Tools":
				target = &next.Tools
			default:
				return invalidSection
			}
			d := json.Unmarshal(raw, target)
			if d != nil {
				return invalidSection
			}
		}
		return nil
	})
	if errors.Is(err, invalidSection) {
		common.WriteFailure(w, 400, invalidSection.Error())
		return
	}
	if err != nil {
		h.writeError(w, err)
		return
	}
	common.WriteSuccess(w, view)
}
