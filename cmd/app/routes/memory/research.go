package memory

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/types/common"
	memoryapp "github.com/HappyLadySauceM/Nagi/internal/memory/application"
	"github.com/HappyLadySauceM/Nagi/internal/memory/contracts"
)

func (h *Handler) researchAccount(w http.ResponseWriter, r *http.Request) (int64, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if h.svcCtx.Config == nil || h.svcCtx.Config.Memory.ResearchToken == "" || middlewareActor(r) != "admin" ||
		subtle.ConstantTimeCompare([]byte(h.svcCtx.Config.Memory.ResearchToken), []byte(r.Header.Get("X-Research-Token"))) != 1 {
		common.WriteFailure(w, http.StatusForbidden, "independent research authorization required")
		return 0, false
	}
	return h.consentAccount(w, r)
}

func writeResearchError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, memoryapp.ErrResearchInvalid):
		common.WriteFailure(w, http.StatusBadRequest, "invalid research request")
	case errors.Is(err, memoryapp.ErrResearchUnavailable):
		common.WriteFailure(w, http.StatusNotFound, "research study unavailable")
	case errors.Is(err, memoryapp.ErrResearchConflict):
		common.WriteFailure(w, http.StatusConflict, "research study state conflict")
	default:
		common.WriteFailure(w, http.StatusInternalServerError, "research operation failed")
	}
}

func (h *Handler) CreateResearchStudy(w http.ResponseWriter, r *http.Request) {
	botID, ok := h.researchAccount(w, r)
	if !ok {
		return
	}
	var body struct {
		ProtocolHash string    `json:"protocol_sha256"`
		StartsAt     time.Time `json:"starts_at"`
		EndsAt       time.Time `json:"ends_at"`
	}
	if !decodeConsentRequest(w, r, &body) {
		writeResearchError(w, memoryapp.ErrResearchInvalid)
		return
	}
	id, err := h.svcCtx.Memory.CreateResearchStudy(r.Context(), contracts.ResearchStudyInput{
		BotID: botID, ProtocolHash: body.ProtocolHash, StartsAt: body.StartsAt, EndsAt: body.EndsAt,
	})
	if err != nil {
		writeResearchError(w, err)
		return
	}
	common.WriteSuccess(w, map[string]string{"id": id})
}

func (h *Handler) InviteResearchParticipant(w http.ResponseWriter, r *http.Request) {
	botID, ok := h.researchAccount(w, r)
	if !ok {
		return
	}
	var body struct {
		SubjectID int64 `json:"subject_id"`
	}
	if !decodeConsentRequest(w, r, &body) {
		writeResearchError(w, memoryapp.ErrResearchInvalid)
		return
	}
	invitation, err := h.svcCtx.Memory.InviteResearchParticipant(r.Context(), botID, r.PathValue("id"), body.SubjectID)
	if err != nil {
		writeResearchError(w, err)
		return
	}
	common.WriteSuccess(w, invitation)
}

func (h *Handler) CaptureResearchCheckpoint(w http.ResponseWriter, r *http.Request) {
	botID, ok := h.researchAccount(w, r)
	if !ok {
		return
	}
	if err := h.svcCtx.Memory.CaptureResearchCheckpoint(r.Context(), botID, r.PathValue("id"),
		contracts.ResearchCheckpoint(r.PathValue("phase"))); err != nil {
		writeResearchError(w, err)
		return
	}
	common.WriteSuccess(w, nil)
}

func (h *Handler) ExportResearchStudy(w http.ResponseWriter, r *http.Request) {
	botID, ok := h.researchAccount(w, r)
	if !ok {
		return
	}
	export, err := h.svcCtx.Memory.ResearchExport(r.Context(), botID, r.PathValue("id"))
	if err != nil {
		writeResearchError(w, err)
		return
	}
	common.WriteSuccess(w, export)
}
