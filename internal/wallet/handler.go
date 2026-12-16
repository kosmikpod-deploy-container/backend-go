package wallet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"kosmikpod/internal/auth"
)

// WalletManager defines the wallet and top-up operations consumed by HTTP handlers.
type WalletManager interface {
	GetSummary(ctx context.Context, userID string) (*WalletSummary, error)
	CreateTopup(ctx context.Context, userID string, amountIDR int64) (*TopupOrder, error)
	GetOrder(ctx context.Context, userID, orderID string) (*TopupOrder, error)
	ProcessWebhook(ctx context.Context, headers http.Header, rawBody []byte) (bool, error)
	SimulatePaid(ctx context.Context, userID, orderID string) (*TopupOrder, error)
}

// Handler exposes wallet, QRIS top-up, and webhook HTTP endpoints.
type Handler struct {
	svc WalletManager
}

// NewHandler constructs a wallet HTTP Handler.
func NewHandler(svc WalletManager) *Handler {
	return &Handler{svc: svc}
}

type createTopupRequest struct {
	Amount int64 `json:"amount"`
}

// GetWallet handles GET /api/wallet.
func (h *Handler) GetWallet(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	summary, err := h.svc.GetSummary(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "gagal memuat data wallet")
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

// CreateTopup handles POST /api/topups.
func (h *Handler) CreateTopup(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	var req createTopupRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "format JSON tidak valid")
		return
	}

	order, err := h.svc.CreateTopup(r.Context(), userID, req.Amount)
	if err != nil {
		handleWalletError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]*TopupOrder{"order": order})
}

// GetTopup handles GET /api/topups/{orderID}.
func (h *Handler) GetTopup(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	orderID := chi.URLParam(r, "orderID")
	order, err := h.svc.GetOrder(r.Context(), userID, orderID)
	if err != nil {
		handleWalletError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]*TopupOrder{"order": order})
}

// SimulateTopupPaid handles POST /api/topups/{orderID}/simulate-paid.
func (h *Handler) SimulateTopupPaid(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	orderID := chi.URLParam(r, "orderID")
	order, err := h.svc.SimulatePaid(r.Context(), userID, orderID)
	if err != nil {
		handleWalletError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]*TopupOrder{"order": order})
}

// SumopodWebhook handles POST /api/webhooks/sumopod-pay using raw unparsed body bytes for signature verification.
func (h *Handler) SumopodWebhook(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "gagal membaca payload webhook")
		return
	}

	isTest, err := h.svc.ProcessWebhook(r.Context(), r.Header, rawBody)
	if err != nil {
		handleWalletError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"received": true,
		"test":     isTest,
	})
}

func handleWalletError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalidAmount):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrOrderNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrUnauthorizedWebhook):
		writeError(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, ErrSimulationDisabled):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, ErrInsufficientBalance):
		writeError(w, http.StatusPaymentRequired, err.Error())
	case errors.Is(err, ErrPaymentGateway):
		writeError(w, http.StatusBadGateway, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "terjadi kesalahan pada layanan wallet")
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
