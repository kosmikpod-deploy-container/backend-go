package containers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"kosmikpod/internal/auth"
	"kosmikpod/internal/wallet"
)

// ContainerManager defines container orchestration operations used by HTTP handlers.
type ContainerManager interface {
	GetOverview(ctx context.Context, userID string) (*Overview, error)
	Deploy(ctx context.Context, userID, templateID, rawName string) (*Instance, error)
	Start(ctx context.Context, userID, id string) (*Instance, error)
	Stop(ctx context.Context, userID, id string) (*Instance, error)
	Delete(ctx context.Context, userID, id string) error
	Logs(ctx context.Context, userID, id string, tail int) (string, string, error)
}

// Handler serves /api/containers endpoints.
type Handler struct {
	svc ContainerManager
}

// NewHandler creates a container HTTP Handler.
func NewHandler(svc ContainerManager) *Handler {
	return &Handler{svc: svc}
}

type deployRequest struct {
	TemplateID string `json:"template_id"`
	Name       string `json:"name"`
}

// GetOverview handles GET /api/containers/overview.
func (h *Handler) GetOverview(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	ov, err := h.svc.GetOverview(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "gagal memuat data container")
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

// Deploy handles POST /api/containers.
func (h *Handler) Deploy(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	var req deployRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "format JSON deploy container tidak valid")
		return
	}

	inst, err := h.svc.Deploy(r.Context(), userID, req.TemplateID, req.Name)
	if err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]*Instance{"container": inst})
}

// Start handles POST /api/containers/{id}/start.
func (h *Handler) Start(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	id := chi.URLParam(r, "id")
	inst, err := h.svc.Start(r.Context(), userID, id)
	if err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]*Instance{"container": inst})
}

// Stop handles POST /api/containers/{id}/stop.
func (h *Handler) Stop(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	id := chi.URLParam(r, "id")
	inst, err := h.svc.Stop(r.Context(), userID, id)
	if err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]*Instance{"container": inst})
}

// Delete handles DELETE /api/containers/{id}.
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	id := chi.URLParam(r, "id")
	if err := h.svc.Delete(r.Context(), userID, id); err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "Container berhasil dihapus permanen"})
}

// Logs handles GET /api/containers/{id}/logs.
func (h *Handler) Logs(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	tail := 120
	if rawTail := r.URL.Query().Get("tail"); rawTail != "" {
		if parsed, err := strconv.Atoi(rawTail); err == nil && parsed > 0 {
			tail = parsed
		}
	}

	id := chi.URLParam(r, "id")
	status, logs, err := h.svc.Logs(r.Context(), userID, id, tail)
	if err != nil {
		handleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"id":     id,
		"status": status,
		"logs":   logs,
	})
}

func handleError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalidContainerName):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrTemplateNotFound), errors.Is(err, ErrContainerNotFound), errors.Is(err, ErrContainerNoRuntimeID):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrContainerLimitReached):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, wallet.ErrInsufficientBalance):
		writeError(w, http.StatusPaymentRequired, err.Error())
	case errors.Is(err, ErrRuntimeUnavailable):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, ErrDeployFailed):
		writeError(w, http.StatusBadGateway, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "terjadi kesalahan pada layanan container")
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
