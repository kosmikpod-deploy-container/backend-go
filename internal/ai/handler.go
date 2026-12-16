package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kosmikpod/internal/auth"
	"kosmikpod/internal/wallet"
)

// GatewayManager defines the AI Gateway operations required by HTTP handlers.
type GatewayManager interface {
	Models() []ModelInfo
	GetOverview(ctx context.Context, userID string) (*Overview, error)
	CreateKey(ctx context.Context, userID, name string) (*CreatedAPIKey, error)
	RevokeKey(ctx context.Context, userID, keyID string) error
	AuthenticateAPIKey(ctx context.Context, rawKey string) (userID string, keyID string, err error)
	Chat(ctx context.Context, userID string, apiKeyID *string, req ChatCompletionRequest) (*ChatCompletionResponse, error)
}

// Handler serves both dashboard AI routes (/api/ai/*) and OpenAI-compatible gateway routes (/v1/*).
type Handler struct {
	svc GatewayManager
}

// NewHandler constructs an AI Gateway HTTP handler.
func NewHandler(svc GatewayManager) *Handler {
	return &Handler{svc: svc}
}

type createKeyRequest struct {
	Name string `json:"name"`
}

type playgroundChatRequest struct {
	Model       string        `json:"model"`
	Messages    []ChatMessage `json:"messages"`
	APIKeyID    string        `json:"api_key_id,omitempty"`
	Temperature *float64      `json:"temperature,omitempty"`
	MaxTokens   *int          `json:"max_tokens,omitempty"`
}

// GetOverview handles GET /api/ai/overview.
func (h *Handler) GetOverview(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeAppError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	overview, err := h.svc.GetOverview(r.Context(), userID)
	if err != nil {
		writeAppError(w, http.StatusInternalServerError, "gagal memuat ringkasan AI Gateway")
		return
	}
	writeJSON(w, http.StatusOK, overview)
}

// CreateKey handles POST /api/ai/keys.
func (h *Handler) CreateKey(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeAppError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	var req createKeyRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeAppError(w, http.StatusBadRequest, "format JSON tidak valid")
		return
	}

	created, err := h.svc.CreateKey(r.Context(), userID, req.Name)
	if err != nil {
		handleAppAIError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]*CreatedAPIKey{"key": created})
}

// RevokeKey handles DELETE /api/ai/keys/{keyID}.
func (h *Handler) RevokeKey(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeAppError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	keyID := chi.URLParam(r, "keyID")
	if err := h.svc.RevokeKey(r.Context(), userID, keyID); err != nil {
		handleAppAIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "API key berhasil dicabut"})
}

// PlaygroundChat handles POST /api/ai/chat for logged-in Dashboard Playground users.
func (h *Handler) PlaygroundChat(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		writeAppError(w, http.StatusUnauthorized, "sesi tidak valid")
		return
	}

	var req playgroundChatRequest
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeAppError(w, http.StatusBadRequest, "format JSON permintaan chat tidak valid")
		return
	}

	var keyPtr *string
	if strings.TrimSpace(req.APIKeyID) != "" {
		k := strings.TrimSpace(req.APIKeyID)
		keyPtr = &k
	}

	resp, err := h.svc.Chat(r.Context(), userID, keyPtr, ChatCompletionRequest{
		Model:       req.Model,
		Messages:    req.Messages,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
		Stream:      false,
	})
	if err != nil {
		handleAppAIError(w, err)
		return
	}

	setBillingHeaders(w, resp)
	writeJSON(w, http.StatusOK, resp)
}

// ListOpenAIModels handles OpenAI-compatible GET /v1/models.
func (h *Handler) ListOpenAIModels(w http.ResponseWriter, _ *http.Request) {
	models := h.svc.Models()
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	type openAIModelEntry struct {
		ID            string `json:"id"`
		Object        string `json:"object"`
		Created       int64  `json:"created"`
		OwnedBy       string `json:"owned_by"`
		PricePer1KIDR int64  `json:"price_per_1k_idr"`
		ExecutionMode string `json:"execution_mode"`
	}

	data := make([]openAIModelEntry, 0, len(models))
	for _, m := range models {
		data = append(data, openAIModelEntry{
			ID:            m.ID,
			Object:        "model",
			Created:       created,
			OwnedBy:       "kosmikpod-" + m.Provider,
			PricePer1KIDR: m.PricePer1KIDR,
			ExecutionMode: m.ExecutionMode,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   data,
	})
}

// OpenAIChatCompletions handles OpenAI-compatible POST /v1/chat/completions authenticated with sk-kosmik-... API key.
func (h *Handler) OpenAIChatCompletions(w http.ResponseWriter, r *http.Request) {
	rawKey := extractGatewayAPIKey(r)
	if rawKey == "" {
		writeOpenAIError(w, http.StatusUnauthorized, "API key sk-kosmik-... wajib dikirim pada header Authorization: Bearer <key> atau X-Api-Key.", "authentication_error", "missing_api_key")
		return
	}

	userID, keyID, err := h.svc.AuthenticateAPIKey(r.Context(), rawKey)
	if err != nil {
		writeOpenAIError(w, http.StatusUnauthorized, "API key tidak valid atau sudah dicabut.", "authentication_error", "invalid_api_key")
		return
	}

	var req ChatCompletionRequest
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "Body JSON permintaan chat completions tidak valid.", "invalid_request_error", "invalid_json")
		return
	}

	resp, err := h.svc.Chat(r.Context(), userID, &keyID, req)
	if err != nil {
		handleOpenAIError(w, err)
		return
	}

	setBillingHeaders(w, resp)
	writeJSON(w, http.StatusOK, resp)
}

func extractGatewayAPIKey(r *http.Request) string {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if authHeader != "" {
		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			return strings.TrimSpace(parts[1])
		}
	}
	return strings.TrimSpace(r.Header.Get("X-Api-Key"))
}

func setBillingHeaders(w http.ResponseWriter, resp *ChatCompletionResponse) {
	if resp == nil || resp.KosmikPod == nil {
		return
	}
	w.Header().Set("X-KosmikPod-Provider", resp.KosmikPod.UpstreamProvider)
	w.Header().Set("X-KosmikPod-Mode", resp.KosmikPod.ExecutionMode)
	w.Header().Set("X-KosmikPod-Cost-IDR", fmt.Sprintf("%d", resp.KosmikPod.CostIDR))
	w.Header().Set("X-KosmikPod-Balance-After", fmt.Sprintf("%d", resp.KosmikPod.BalanceAfterIDR))
}

func handleAppAIError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalidKeyName), errors.Is(err, ErrInvalidChatRequest), errors.Is(err, ErrStreamingNotAllowed):
		writeAppError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrKeyNotFound), errors.Is(err, ErrModelNotFound):
		writeAppError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrUnauthorizedAPIKey):
		writeAppError(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, ErrTooManyKeys):
		writeAppError(w, http.StatusConflict, err.Error())
	case errors.Is(err, wallet.ErrInsufficientBalance):
		writeAppError(w, http.StatusPaymentRequired, err.Error())
	case errors.Is(err, ErrProviderUnavailable):
		writeAppError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, ErrUpstreamGateway):
		writeAppError(w, http.StatusBadGateway, err.Error())
	default:
		writeAppError(w, http.StatusInternalServerError, "terjadi kesalahan pada layanan AI Gateway")
	}
}

func handleOpenAIError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalidChatRequest), errors.Is(err, ErrStreamingNotAllowed):
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_request")
	case errors.Is(err, ErrModelNotFound):
		writeOpenAIError(w, http.StatusNotFound, err.Error(), "invalid_request_error", "model_not_found")
	case errors.Is(err, wallet.ErrInsufficientBalance):
		writeOpenAIError(w, http.StatusPaymentRequired, err.Error(), "insufficient_quota", "insufficient_balance")
	case errors.Is(err, ErrProviderUnavailable):
		writeOpenAIError(w, http.StatusServiceUnavailable, err.Error(), "server_error", "provider_unavailable")
	case errors.Is(err, ErrUpstreamGateway):
		writeOpenAIError(w, http.StatusBadGateway, err.Error(), "upstream_error", "bad_gateway")
	default:
		writeOpenAIError(w, http.StatusInternalServerError, "Internal AI Gateway error", "server_error", "internal_error")
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeAppError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeOpenAIError(w http.ResponseWriter, status int, message, errType, code string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"param":   nil,
			"code":    code,
		},
	})
}
