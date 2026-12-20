package wallet

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ProviderPayment represents checkout info returned by a QRIS payment provider.
type ProviderPayment struct {
	PaymentLinkURL  string
	PaymentCode     string
	PaymentCodeType string
	SandboxMode     string
}

// PaymentProvider creates QRIS checkout requests against a payment backend.
type PaymentProvider interface {
	CreateQRIS(ctx context.Context, orderID string, amountIDR int64) (*ProviderPayment, error)
	Mode() string
}

// SumopodClient integrates with Sumopod Managed Payment Sandbox API.
type SumopodClient struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewSumopodClient creates an HTTP client for Sumopod Managed Payment.
func NewSumopodClient(baseURL, apiKey string) *SumopodClient {
	return &SumopodClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  strings.TrimSpace(apiKey),
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// Mode identifies the live Sumopod sandbox provider.
func (c *SumopodClient) Mode() string {
	return "sumopod_sandbox"
}

// CreateQRIS initiates a QRIS transaction via POST /payments.
func (c *SumopodClient) CreateQRIS(ctx context.Context, orderID string, amountIDR int64) (*ProviderPayment, error) {
	payload := map[string]any{
		"order_id":                 orderID,
		"amount":                   amountIDR,
		"currency":                 "IDR",
		"payment_method_type_code": "QRIS",
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payment payload: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/payments", bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("build payment request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", c.apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPaymentGateway, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: read response failed", ErrPaymentGateway)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: status %d: %s", ErrPaymentGateway, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	var parsed struct {
		PaymentLinkURL  string `json:"payment_link_url"`
		PaymentCode     string `json:"payment_code"`
		PaymentCodeType string `json:"payment_code_type"`
		Data            struct {
			PaymentLinkURL  string `json:"payment_link_url"`
			PaymentCode     string `json:"payment_code"`
			PaymentCodeType string `json:"payment_code_type"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, fmt.Errorf("%w: decode response failed", ErrPaymentGateway)
	}

	link := parsed.PaymentLinkURL
	if link == "" {
		link = parsed.Data.PaymentLinkURL
	}
	code := parsed.PaymentCode
	if code == "" {
		code = parsed.Data.PaymentCode
	}
	codeType := strings.TrimSpace(parsed.PaymentCodeType)
	if codeType == "" {
		codeType = strings.TrimSpace(parsed.Data.PaymentCodeType)
	}
	if codeType == "" && code != "" {
		if strings.HasPrefix(code, "000201") {
			codeType = "QRIS_EMV"
		} else {
			codeType = "QR_TEXT"
		}
	}
	if link == "" && code == "" {
		return nil, fmt.Errorf("%w: payment_link_url and payment_code missing in response", ErrPaymentGateway)
	}

	return &ProviderPayment{
		PaymentLinkURL:  link,
		PaymentCode:     code,
		PaymentCodeType: codeType,
		SandboxMode:     c.Mode(),
	}, nil
}

// LocalMockPaymentProvider generates synthetic QRIS payloads for local dev without API keys.
type LocalMockPaymentProvider struct{}

// Mode identifies the local development mock provider.
func (LocalMockPaymentProvider) Mode() string {
	return "local_mock"
}

// CreateQRIS returns a synthetic EMVCo-like QRIS string for local UI testing.
func (LocalMockPaymentProvider) CreateQRIS(_ context.Context, orderID string, amountIDR int64) (*ProviderPayment, error) {
	code := fmt.Sprintf("00020101021226590014ID.KOSMIKPOD.WW520459995303360540%d5802ID5909KOSMIKPOD6007JAKARTA6220%s6304DEV0", amountIDR, orderID)
	return &ProviderPayment{
		PaymentLinkURL:  "",
		PaymentCode:     code,
		PaymentCodeType: "QRIS_EMV",
		SandboxMode:     "local_mock",
	}, nil
}

// VerifyWebhook validates Svix HMAC signatures or X-Webhook-Token against configured secrets.
func VerifyWebhook(headers http.Header, rawBody []byte, webhookSecret, webhookToken string) error {
	return verifyWebhookAt(headers, rawBody, webhookSecret, webhookToken, time.Now().UTC())
}

func verifyWebhookAt(headers http.Header, rawBody []byte, webhookSecret, webhookToken string, now time.Time) error {
	secret := strings.TrimSpace(webhookSecret)
	tokenCfg := strings.TrimSpace(webhookToken)

	if secret == "" && tokenCfg == "" {
		return fmt.Errorf("%w: webhook secret/token belum dikonfigurasi", ErrUnauthorizedWebhook)
	}

	// Check X-Webhook-Token if present and matching configured token (or non-Svix secret).
	incomingToken := strings.TrimSpace(headers.Get("X-Webhook-Token"))
	if incomingToken != "" {
		expected := tokenCfg
		if expected == "" && secret != "" && !strings.HasPrefix(secret, "whsec_") {
			expected = secret
		}
		if expected != "" && subtle.ConstantTimeCompare([]byte(incomingToken), []byte(expected)) == 1 {
			return nil
		}
	}

	// Check Svix HMAC-SHA256 headers if secret is configured.
	svixID := strings.TrimSpace(headers.Get("svix-id"))
	svixTS := strings.TrimSpace(headers.Get("svix-timestamp"))
	svixSig := strings.TrimSpace(headers.Get("svix-signature"))
	if secret != "" && svixID != "" && svixTS != "" && svixSig != "" {
		tsSec, err := strconv.ParseInt(svixTS, 10, 64)
		if err != nil {
			return fmt.Errorf("%w: invalid svix-timestamp", ErrUnauthorizedWebhook)
		}
		diff := now.Unix() - tsSec
		if diff < -300 || diff > 300 {
			return fmt.Errorf("%w: svix-timestamp expired", ErrUnauthorizedWebhook)
		}

		keyBytes, err := decodeWebhookSecret(secret)
		if err != nil {
			return fmt.Errorf("%w: invalid webhook secret format", ErrUnauthorizedWebhook)
		}

		signedContent := fmt.Sprintf("%s.%s.%s", svixID, svixTS, string(rawBody))
		mac := hmac.New(sha256.New, keyBytes)
		_, _ = mac.Write([]byte(signedContent))
		expectedMAC := mac.Sum(nil)

		for _, entry := range strings.Fields(svixSig) {
			parts := strings.SplitN(entry, ",", 2)
			if len(parts) != 2 || parts[0] != "v1" {
				continue
			}
			sigBytes, err := base64.StdEncoding.DecodeString(parts[1])
			if err != nil {
				continue
			}
			if hmac.Equal(sigBytes, expectedMAC) {
				return nil
			}
		}
	}

	return ErrUnauthorizedWebhook
}

func decodeWebhookSecret(secret string) ([]byte, error) {
	if strings.HasPrefix(secret, "whsec_") {
		return base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	}
	return []byte(secret), nil
}
