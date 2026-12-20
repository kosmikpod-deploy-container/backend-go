package wallet

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func signSvix(secretB64, svixID, svixTS string, rawBody []byte) string {
	rawKey, _ := base64.StdEncoding.DecodeString(secretB64)
	signed := fmt.Sprintf("%s.%s.%s", svixID, svixTS, string(rawBody))
	mac := hmac.New(sha256.New, rawKey)
	_, _ = mac.Write([]byte(signed))
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func TestVerifyWebhookSvixAndToken(t *testing.T) {
	rawSecret := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	whsec := "whsec_" + rawSecret
	body := []byte(`{"event":"payment.completed","data":{"order_id":"KSM-1","amount":50000,"status":"completed"}}`)
	now := time.Unix(1797400000, 0).UTC()
	ts := strconv.FormatInt(now.Unix(), 10)

	// Valid Svix signature
	h := make(http.Header)
	h.Set("svix-id", "msg_123")
	h.Set("svix-timestamp", ts)
	h.Set("svix-signature", signSvix(rawSecret, "msg_123", ts, body))
	if err := verifyWebhookAt(h, body, whsec, "", now); err != nil {
		t.Fatalf("expected valid Svix webhook, got %v", err)
	}

	// Tampered body must fail
	tampered := []byte(`{"event":"payment.completed","data":{"order_id":"KSM-1","amount":999999}}`)
	if err := verifyWebhookAt(h, tampered, whsec, "", now); !errors.Is(err, ErrUnauthorizedWebhook) {
		t.Fatalf("expected ErrUnauthorizedWebhook on tampered body, got %v", err)
	}

	// Expired timestamp (>5m) must fail
	oldTS := strconv.FormatInt(now.Add(-10*time.Minute).Unix(), 10)
	hOld := make(http.Header)
	hOld.Set("svix-id", "msg_old")
	hOld.Set("svix-timestamp", oldTS)
	hOld.Set("svix-signature", signSvix(rawSecret, "msg_old", oldTS, body))
	if err := verifyWebhookAt(hOld, body, whsec, "", now); !errors.Is(err, ErrUnauthorizedWebhook) {
		t.Fatalf("expected ErrUnauthorizedWebhook on expired timestamp, got %v", err)
	}

	// Valid X-Webhook-Token
	hTok := make(http.Header)
	hTok.Set("X-Webhook-Token", "whtok_secret_abc")
	if err := verifyWebhookAt(hTok, body, "", "whtok_secret_abc", now); err != nil {
		t.Fatalf("expected valid token header, got %v", err)
	}

	// Real Sumopod flat event_type payload format with X-Webhook-Token
	flatBody := []byte(`{"event_type":"payment.completed","payment_id":"pay_1","order_id":"KSM-2","amount":50000,"status":"completed"}`)
	if err := verifyWebhookAt(hTok, flatBody, "", "whtok_secret_abc", now); err != nil {
		t.Fatalf("expected valid flat Sumopod token webhook, got %v", err)
	}

	// Missing configured secrets must fail closed
	if err := verifyWebhookAt(hTok, body, "", "", now); !errors.Is(err, ErrUnauthorizedWebhook) {
		t.Fatalf("expected ErrUnauthorizedWebhook when no secret configured, got %v", err)
	}
}

func TestSumopodClientCreateQRIS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/payments" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Api-Key") != "sk_sandbox_test" {
			t.Fatalf("missing or wrong X-Api-Key: %q", r.Header.Get("X-Api-Key"))
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if req["order_id"] != "KSM-100" || req["currency"] != "IDR" || req["payment_method_type_code"] != "QRIS" {
			t.Fatalf("unexpected payload: %#v", req)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"payment_link_url":"https://pay-sandbox.sumopod.com/pay/123","payment_code":"2d6db971","payment_code_type":"QR_TEXT"}`))
	}))
	defer srv.Close()

	client := NewSumopodClient(srv.URL, "sk_sandbox_test")
	res, err := client.CreateQRIS(context.Background(), "KSM-100", 50000)
	if err != nil {
		t.Fatalf("CreateQRIS failed: %v", err)
	}
	if res.PaymentLinkURL != "https://pay-sandbox.sumopod.com/pay/123" || res.PaymentCode != "2d6db971" || res.PaymentCodeType != "QR_TEXT" {
		t.Fatalf("unexpected response: %+v", res)
	}
}

func TestValidateWebhookAmount(t *testing.T) {
	if err := validateWebhookAmount(50000, 50000); err != nil {
		t.Fatalf("expected matching amount to pass, got %v", err)
	}
	if err := validateWebhookAmount(0, 50000); err != nil {
		t.Fatalf("expected omitted amount (0) to pass, got %v", err)
	}
	if err := validateWebhookAmount(-100, 50000); !errors.Is(err, ErrInvalidAmount) {
		t.Fatalf("expected negative amount to fail with ErrInvalidAmount, got %v", err)
	}
	if err := validateWebhookAmount(10000, 50000); !errors.Is(err, ErrInvalidAmount) {
		t.Fatalf("expected mismatched amount to fail with ErrInvalidAmount, got %v", err)
	}
}

type fakeWalletManager struct {
	createErr   error
	webhookErr  error
	simulateErr error
}

func (f *fakeWalletManager) GetSummary(_ context.Context, _ string) (*WalletSummary, error) {
	return &WalletSummary{BalanceIDR: 50000, SandboxMode: "local_mock"}, nil
}

func (f *fakeWalletManager) CreateTopup(_ context.Context, _ string, amount int64) (*TopupOrder, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	return &TopupOrder{OrderID: "KSM-1", AmountIDR: amount, Status: "pending", SandboxMode: "local_mock"}, nil
}

func (f *fakeWalletManager) GetOrder(_ context.Context, _, orderID string) (*TopupOrder, error) {
	return &TopupOrder{OrderID: orderID, AmountIDR: 50000, Status: "paid", SandboxMode: "local_mock"}, nil
}

func (f *fakeWalletManager) ProcessWebhook(_ context.Context, _ http.Header, _ []byte) (bool, error) {
	if f.webhookErr != nil {
		return false, f.webhookErr
	}
	return false, nil
}

func (f *fakeWalletManager) SimulatePaid(_ context.Context, _, orderID string) (*TopupOrder, error) {
	if f.simulateErr != nil {
		return nil, f.simulateErr
	}
	return &TopupOrder{OrderID: orderID, AmountIDR: 50000, Status: "paid", SandboxMode: "local_mock"}, nil
}

func TestWalletHandlerStatusMapping(t *testing.T) {
	h := NewHandler(&fakeWalletManager{
		createErr:   ErrInvalidAmount,
		webhookErr:  ErrUnauthorizedWebhook,
		simulateErr: ErrSimulationDisabled,
	})

	r := chi.NewRouter()
	r.Post("/api/webhooks/sumopod-pay", h.SumopodWebhook)
	r.Post("/api/topups/{orderID}/simulate-paid", h.SimulateTopupPaid)

	// Invalid webhook signature -> 401
	reqWH := httptest.NewRequest(http.MethodPost, "/api/webhooks/sumopod-pay", bytes.NewBufferString(`{}`))
	recWH := httptest.NewRecorder()
	r.ServeHTTP(recWH, reqWH)
	if recWH.Code != http.StatusUnauthorized {
		t.Fatalf("webhook got %d, want 401", recWH.Code)
	}

	// Simulate without auth user in ctx -> 401
	reqSim := httptest.NewRequest(http.MethodPost, "/api/topups/KSM-1/simulate-paid", nil)
	recSim := httptest.NewRecorder()
	r.ServeHTTP(recSim, reqSim)
	if recSim.Code != http.StatusUnauthorized {
		t.Fatalf("simulate got %d, want 401", recSim.Code)
	}
}
