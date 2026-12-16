package ai

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var (
	ErrModelNotFound       = errors.New("model AI tidak ditemukan di katalog")
	ErrInvalidChatRequest  = errors.New("payload permintaan chat tidak valid")
	ErrStreamingNotAllowed = errors.New("mode streaming belum didukung pada endpoint ini; gunakan stream: false")
	ErrProviderUnavailable = errors.New("provider AI belum dikonfigurasi dan simulasi lokal nonaktif")
	ErrUpstreamGateway     = errors.New("upstream AI provider mengembalikan galat")
)

// ChatMessage matches OpenAI's message object.
type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatCompletionRequest matches OpenAI's /v1/chat/completions payload.
type ChatCompletionRequest struct {
	Model       string        `json:"model"`
	Messages    []ChatMessage `json:"messages"`
	Temperature *float64      `json:"temperature,omitempty"`
	MaxTokens   *int          `json:"max_tokens,omitempty"`
	Stream      bool          `json:"stream,omitempty"`
}

// ChatChoice represents a single choice in OpenAI's chat completion response.
type ChatChoice struct {
	Index        int         `json:"index"`
	Message      ChatMessage `json:"message"`
	FinishReason string      `json:"finish_reason"`
}

// TokenUsage represents token accounting returned in OpenAI responses.
type TokenUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// KosmikBillingMeta carries IDR billing context without breaking OpenAI SDK deserialization.
type KosmikBillingMeta struct {
	UpstreamProvider string `json:"upstream_provider"`
	ExecutionMode    string `json:"execution_mode"`
	CostIDR          int64  `json:"cost_idr"`
	BalanceAfterIDR  int64  `json:"balance_after_idr"`
}

// ChatCompletionResponse follows OpenAI's /v1/chat/completions schema with optional kosmikpod billing metadata.
type ChatCompletionResponse struct {
	ID        string             `json:"id"`
	Object    string             `json:"object"`
	Created   int64              `json:"created"`
	Model     string             `json:"model"`
	Choices   []ChatChoice       `json:"choices"`
	Usage     TokenUsage         `json:"usage"`
	KosmikPod *KosmikBillingMeta `json:"kosmikpod,omitempty"`
}

// CompletionExecutor abstracts upstream LLM completion providers for live HTTP & local mock testing.
type CompletionExecutor interface {
	Execute(ctx context.Context, model ModelInfo, req ChatCompletionRequest) (*ChatCompletionResponse, string, string, error)
}

// GatewayRouter routes chat requests either to live OpenAI-compatible upstream APIs or local dev simulation.
type GatewayRouter struct {
	groqKey        string
	geminiKey      string
	openRouterKey  string
	groqBaseURL    string
	geminiBaseURL  string
	openRouterURL  string
	allowLocalMock bool
	httpClient     *http.Client
}

// NewGatewayRouter constructs a multi-provider OpenAI-compatible router.
func NewGatewayRouter(groqKey, geminiKey, openRouterKey string, allowLocalMock bool) *GatewayRouter {
	return &GatewayRouter{
		groqKey:        strings.TrimSpace(groqKey),
		geminiKey:      strings.TrimSpace(geminiKey),
		openRouterKey:  strings.TrimSpace(openRouterKey),
		groqBaseURL:    "https://api.groq.com/openai/v1/chat/completions",
		geminiBaseURL:  "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions",
		openRouterURL:  "https://openrouter.ai/api/v1/chat/completions",
		allowLocalMock: allowLocalMock,
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
	}
}

// NewGatewayRouterWithURLs allows overriding upstream endpoints cleanly in unit tests.
func NewGatewayRouterWithURLs(groqKey, geminiKey, openRouterKey, groqURL, geminiURL, openRouterURL string, allowLocalMock bool, client *http.Client) *GatewayRouter {
	r := NewGatewayRouter(groqKey, geminiKey, openRouterKey, allowLocalMock)
	if groqURL != "" {
		r.groqBaseURL = groqURL
	}
	if geminiURL != "" {
		r.geminiBaseURL = geminiURL
	}
	if openRouterURL != "" {
		r.openRouterURL = openRouterURL
	}
	if client != nil {
		r.httpClient = client
	}
	return r
}

// Execute forwards the completion request to the configured upstream provider or runs local mock dev fallback.
func (g *GatewayRouter) Execute(ctx context.Context, model ModelInfo, req ChatCompletionRequest) (*ChatCompletionResponse, string, string, error) {
	endpoint, apiKey := g.resolveUpstream(model.Provider)
	if apiKey == "" {
		if !g.allowLocalMock {
			return nil, "", "", fmt.Errorf("%w: API key untuk %s belum diisi", ErrProviderUnavailable, model.Provider)
		}
		resp := buildLocalMockCompletion(model, req)
		return resp, model.Provider + "_sandbox", "local_mock", nil
	}

	upstreamReq := map[string]any{
		"model":    model.UpstreamModel,
		"messages": req.Messages,
		"stream":   false,
	}
	if req.Temperature != nil {
		upstreamReq["temperature"] = *req.Temperature
	}
	if req.MaxTokens != nil {
		upstreamReq["max_tokens"] = *req.MaxTokens
	}

	bodyBytes, err := json.Marshal(upstreamReq)
	if err != nil {
		return nil, "", "", fmt.Errorf("marshal upstream request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, "", "", fmt.Errorf("create upstream request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	if model.Provider == "openrouter" {
		httpReq.Header.Set("HTTP-Referer", "https://kosmikpod.dev")
		httpReq.Header.Set("X-Title", "KosmikPod AI Gateway")
	}

	resp, err := g.httpClient.Do(httpReq)
	if err != nil {
		return nil, "", "", fmt.Errorf("%w (%s): %v", ErrUpstreamGateway, model.Provider, err)
	}
	defer func() { _ = resp.Body.Close() }()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, "", "", fmt.Errorf("%w (%s): gagal membaca respons", ErrUpstreamGateway, model.Provider)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := extractUpstreamError(rawResp)
		return nil, "", "", fmt.Errorf("%w (%s HTTP %d): %s", ErrUpstreamGateway, model.Provider, resp.StatusCode, msg)
	}

	var parsed ChatCompletionResponse
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return nil, "", "", fmt.Errorf("%w (%s): format JSON tidak dikenali", ErrUpstreamGateway, model.Provider)
	}

	if parsed.ID == "" {
		parsed.ID = newCompletionID()
	}
	if parsed.Object == "" {
		parsed.Object = "chat.completion"
	}
	if parsed.Created == 0 {
		parsed.Created = time.Now().Unix()
	}
	parsed.Model = model.ID

	// Estimate tokens deterministically if an upstream omits usage fields.
	if parsed.Usage.PromptTokens == 0 {
		parsed.Usage.PromptTokens = estimateMessagesTokens(req.Messages)
	}
	if parsed.Usage.CompletionTokens == 0 && len(parsed.Choices) > 0 {
		parsed.Usage.CompletionTokens = estimateTextTokens(parsed.Choices[0].Message.Content)
	}
	if parsed.Usage.TotalTokens == 0 {
		parsed.Usage.TotalTokens = parsed.Usage.PromptTokens + parsed.Usage.CompletionTokens
	}

	return &parsed, model.Provider, "live_upstream", nil
}

func (g *GatewayRouter) resolveUpstream(provider string) (string, string) {
	switch provider {
	case "groq":
		return g.groqBaseURL, g.groqKey
	case "gemini":
		return g.geminiBaseURL, g.geminiKey
	case "openrouter":
		return g.openRouterURL, g.openRouterKey
	default:
		return "", ""
	}
}

func extractUpstreamError(raw []byte) string {
	var envelope struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil {
		if strings.TrimSpace(envelope.Error.Message) != "" {
			return strings.TrimSpace(envelope.Error.Message)
		}
		if strings.TrimSpace(envelope.Message) != "" {
			return strings.TrimSpace(envelope.Message)
		}
	}
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) > 200 {
		return trimmed[:200]
	}
	if trimmed == "" {
		return "respons error kosong"
	}
	return trimmed
}

func buildLocalMockCompletion(model ModelInfo, req ChatCompletionRequest) *ChatCompletionResponse {
	lastUser := ""
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			lastUser = strings.TrimSpace(req.Messages[i].Content)
			break
		}
	}
	if lastUser == "" && len(req.Messages) > 0 {
		lastUser = strings.TrimSpace(req.Messages[len(req.Messages)-1].Content)
	}

	reply := fmt.Sprintf(
		"[KosmikPod AI Sandbox · Model %s (%s)]\n\nPermintaan Anda telah diterima dengan baik:\n\"%s\"\n\nCatatan: Gateway berjalan dalam mode simulasi lokal karena API key upstream (%s) belum diisi di backend-go/.env. Sistem autentikasi API key sk-kosmik-*, penghitungan token, serta pemotongan saldo wallet PostgreSQL tetap berjalan penuh secara atomik.",
		model.Name,
		model.UpstreamModel,
		truncateForEcho(lastUser, 220),
		strings.ToUpper(model.Provider)+"_API_KEY",
	)

	promptTok := estimateMessagesTokens(req.Messages)
	compTok := estimateTextTokens(reply)

	return &ChatCompletionResponse{
		ID:      newCompletionID(),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model.ID,
		Choices: []ChatChoice{
			{
				Index: 0,
				Message: ChatMessage{
					Role:    "assistant",
					Content: reply,
				},
				FinishReason: "stop",
			},
		},
		Usage: TokenUsage{
			PromptTokens:     promptTok,
			CompletionTokens: compTok,
			TotalTokens:      promptTok + compTok,
		},
	}
}

func estimateMessagesTokens(msgs []ChatMessage) int {
	totalChars := 0
	for _, m := range msgs {
		totalChars += len(m.Role) + len(m.Content) + 4
	}
	return maxInt(8, (totalChars+3)/4)
}

func estimateTextTokens(text string) int {
	return maxInt(4, (len(text)+3)/4)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func truncateForEcho(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen]) + "..."
}

func newCompletionID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "chatcmpl-ksm-" + hex.EncodeToString(b[:])
}
