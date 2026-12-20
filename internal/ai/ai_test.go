package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kosmikpod/internal/wallet"
)

func TestResolveModelAndCostCalculation(t *testing.T) {
	m, ok := ResolveModel("kosmik-fast")
	if !ok || m.Provider != "groq" || m.UpstreamModel != "llama-3.3-70b-versatile" {
		t.Fatalf("unexpected model resolution: ok=%v model=%+v", ok, m)
	}

	if _, ok := ResolveModel("gemini-4-hydrogen"); !ok {
		t.Fatalf("expected gemini-4-hydrogen to resolve")
	}

	if _, ok := ResolveModel("nonexistent-model"); ok {
		t.Fatalf("expected nonexistent model to fail resolution")
	}

	if got := CalculateCostIDR(10, 10, 25); got != MinRequestCostIDR {
		t.Fatalf("expected minimum floor charge %d, got %d", MinRequestCostIDR, got)
	}

	if got := CalculateCostIDR(1200, 800, 25); got != 50 {
		t.Fatalf("expected 50 IDR for 2000 tokens @ 25 IDR/1K, got %d", got)
	}

	models := ListModels("gsk_test", "", "", true)
	for _, entry := range models {
		if entry.Provider == "groq" && (!entry.ProviderKeySet || entry.ExecutionMode != "live_upstream") {
			t.Fatalf("expected groq model live_upstream, got %+v", entry)
		}
		if entry.Provider == "gemini" && (entry.ProviderKeySet || entry.ExecutionMode != "local_mock") {
			t.Fatalf("expected gemini model local_mock, got %+v", entry)
		}
	}
}

func TestGatewayRouterLiveAndSandboxExecution(t *testing.T) {
	model, _ := ResolveModel("gemini-4-hydrogen")

	// 1. Local mock execution when key missing and allowLocalMock=true
	sandboxRouter := NewGatewayRouter("", "", "", true)
	resp, provider, mode, err := sandboxRouter.Execute(context.Background(), model, ChatCompletionRequest{
		Model:    model.ID,
		Messages: []ChatMessage{{Role: "user", Content: "Halo KosmikPod"}},
	})
	if err != nil {
		t.Fatalf("sandbox execute error: %v", err)
	}
	if mode != "local_mock" || provider != "gemini_sandbox" {
		t.Fatalf("expected gemini_sandbox/local_mock, got %s/%s", provider, mode)
	}
	if len(resp.Choices) != 1 || !strings.Contains(resp.Choices[0].Message.Content, "Halo KosmikPod") {
		t.Fatalf("unexpected mock completion reply: %+v", resp.Choices)
	}

	// 2. Disabled mock fails when key missing
	prodRouter := NewGatewayRouter("", "", "", false)
	if _, _, _, err := prodRouter.Execute(context.Background(), model, ChatCompletionRequest{
		Model:    model.ID,
		Messages: []ChatMessage{{Role: "user", Content: "Test"}},
	}); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("expected ErrProviderUnavailable, got %v", err)
	}

	// 3. Live upstream forwarding verification via mock HTTP server
	var authHeader, capturedModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		capturedModel, _ = body["model"].(string)

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-upstream-1",
			"object":"chat.completion",
			"created":1700000000,
			"model":"gemini-4-hydrogen",
			"choices":[{"index":0,"message":{"role":"assistant","content":"Siap membantu!"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":15,"completion_tokens":8,"total_tokens":23}
		}`))
	}))
	defer srv.Close()

	liveRouter := NewGatewayRouterWithURLs("", "gem_live_key", "", "", srv.URL, "", true, srv.Client())
	liveResp, liveProv, liveMode, err := liveRouter.Execute(context.Background(), model, ChatCompletionRequest{
		Model:    model.ID,
		Messages: []ChatMessage{{Role: "user", Content: "Cek koneksi"}},
	})
	if err != nil {
		t.Fatalf("live upstream router error: %v", err)
	}
	if authHeader != "Bearer gem_live_key" || capturedModel != "gemini-4-hydrogen" {
		t.Fatalf("unexpected upstream headers/payload: auth=%q model=%q", authHeader, capturedModel)
	}
	if liveProv != "gemini" || liveMode != "live_upstream" || liveResp.Usage.TotalTokens != 23 {
		t.Fatalf("unexpected live metadata: prov=%s mode=%s usage=%+v", liveProv, liveMode, liveResp.Usage)
	}
}

type mockGatewayService struct {
	models  []ModelInfo
	authErr error
	chatErr error
}

func (m *mockGatewayService) Models() []ModelInfo {
	return m.models
}

func (m *mockGatewayService) GetOverview(_ context.Context, _ string) (*Overview, error) {
	return &Overview{BalanceIDR: 50_000, Models: m.models}, nil
}

func (m *mockGatewayService) CreateKey(_ context.Context, _, name string) (*CreatedAPIKey, error) {
	if strings.TrimSpace(name) == "" {
		return nil, ErrInvalidKeyName
	}
	return &CreatedAPIKey{
		APIKey:       APIKey{ID: "key-1", Name: name, KeyPrefix: "sk-kosmik-abcdef...", IsActive: true},
		PlaintextKey: "sk-kosmik-abcdef1234567890",
	}, nil
}

func (m *mockGatewayService) RevokeKey(_ context.Context, _, _ string) error {
	return nil
}

func (m *mockGatewayService) AuthenticateAPIKey(_ context.Context, rawKey string) (string, string, error) {
	if m.authErr != nil || rawKey != "sk-kosmik-valid-key" {
		return "", "", ErrUnauthorizedAPIKey
	}
	return "user-123", "key-123", nil
}

func (m *mockGatewayService) Chat(_ context.Context, _ string, _ *string, req ChatCompletionRequest) (*ChatCompletionResponse, error) {
	if m.chatErr != nil {
		return nil, m.chatErr
	}
	return &ChatCompletionResponse{
		ID:      "chatcmpl-test",
		Object:  "chat.completion",
		Created: 1700000000,
		Model:   req.Model,
		Choices: []ChatChoice{{Index: 0, Message: ChatMessage{Role: "assistant", Content: "OK"}, FinishReason: "stop"}},
		Usage:   TokenUsage{PromptTokens: 12, CompletionTokens: 8, TotalTokens: 20},
		KosmikPod: &KosmikBillingMeta{
			UpstreamProvider: "groq_sandbox",
			ExecutionMode:    "local_mock",
			CostIDR:          10,
			BalanceAfterIDR:  99_990,
		},
	}, nil
}

func TestOpenAICompatibleEndpointsAndErrors(t *testing.T) {
	svc := &mockGatewayService{models: ListModels("gsk_x", "", "", true)}
	h := NewHandler(svc)

	r := chi.NewRouter()
	r.Get("/v1/models", h.ListOpenAIModels)
	r.Post("/v1/chat/completions", h.OpenAIChatCompletions)

	// 1. GET /v1/models
	modReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	modRec := httptest.NewRecorder()
	r.ServeHTTP(modRec, modReq)
	if modRec.Code != http.StatusOK || !strings.Contains(modRec.Body.String(), `"kosmik-fast"`) {
		t.Fatalf("unexpected /v1/models response: status=%d body=%s", modRec.Code, modRec.Body.String())
	}

	// 2. Missing key -> 401 OpenAI error
	noKeyReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"kosmik-fast","messages":[{"role":"user","content":"hi"}]}`))
	noKeyRec := httptest.NewRecorder()
	r.ServeHTTP(noKeyRec, noKeyReq)
	if noKeyRec.Code != http.StatusUnauthorized || !strings.Contains(noKeyRec.Body.String(), `"missing_api_key"`) {
		t.Fatalf("expected 401 missing_api_key, got %d %s", noKeyRec.Code, noKeyRec.Body.String())
	}

	// 3. Invalid key -> 401
	badKeyReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"kosmik-fast","messages":[{"role":"user","content":"hi"}]}`))
	badKeyReq.Header.Set("Authorization", "Bearer sk-kosmik-wrong")
	badKeyRec := httptest.NewRecorder()
	r.ServeHTTP(badKeyRec, badKeyReq)
	if badKeyRec.Code != http.StatusUnauthorized || !strings.Contains(badKeyRec.Body.String(), `"invalid_api_key"`) {
		t.Fatalf("expected 401 invalid_api_key, got %d %s", badKeyRec.Code, badKeyRec.Body.String())
	}

	// 4. Insufficient balance -> 402 OpenAI error
	svc.chatErr = wallet.ErrInsufficientBalance
	lowBalReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"kosmik-fast","messages":[{"role":"user","content":"hi"}]}`))
	lowBalReq.Header.Set("Authorization", "Bearer sk-kosmik-valid-key")
	lowBalRec := httptest.NewRecorder()
	r.ServeHTTP(lowBalRec, lowBalReq)
	if lowBalRec.Code != http.StatusPaymentRequired || !strings.Contains(lowBalRec.Body.String(), `"insufficient_balance"`) {
		t.Fatalf("expected 402 insufficient_balance, got %d %s", lowBalRec.Code, lowBalRec.Body.String())
	}

	// 5. Valid key + OK -> 200 with billing headers
	svc.chatErr = nil
	okReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"kosmik-fast","messages":[{"role":"user","content":"hi"}]}`))
	okReq.Header.Set("Authorization", "Bearer sk-kosmik-valid-key")
	okRec := httptest.NewRecorder()
	r.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d %s", okRec.Code, okRec.Body.String())
	}
	if okRec.Header().Get("X-KosmikPod-Cost-IDR") != "10" || okRec.Header().Get("X-KosmikPod-Balance-After") != "99990" {
		t.Fatalf("expected KosmikPod billing headers, got %+v", okRec.Header())
	}
}

func TestValidateAndDefaultOptions(t *testing.T) {
	req := ChatCompletionRequest{Model: "kosmik-fast"}
	if err := validateAndDefaultOptions(&req); err != nil {
		t.Fatalf("expected nil options to pass, got %v", err)
	}
	if req.MaxTokens == nil || *req.MaxTokens != defaultMaxTokens {
		t.Fatalf("expected defaultMaxTokens %d, got %v", defaultMaxTokens, req.MaxTokens)
	}

	tooHigh := 99999
	if err := validateAndDefaultOptions(&ChatCompletionRequest{MaxTokens: &tooHigh}); !errors.Is(err, ErrInvalidChatRequest) {
		t.Fatalf("expected too high max_tokens rejected, got %v", err)
	}
	zero := 0
	if err := validateAndDefaultOptions(&ChatCompletionRequest{MaxTokens: &zero}); !errors.Is(err, ErrInvalidChatRequest) {
		t.Fatalf("expected zero max_tokens rejected, got %v", err)
	}
	badTemp := 2.5
	if err := validateAndDefaultOptions(&ChatCompletionRequest{Temperature: &badTemp}); !errors.Is(err, ErrInvalidChatRequest) {
		t.Fatalf("expected out-of-range temperature rejected, got %v", err)
	}
}
