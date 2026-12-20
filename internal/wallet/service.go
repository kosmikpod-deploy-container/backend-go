package wallet

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	MinTopupIDR = int64(10_000)
	MaxTopupIDR = int64(50_000_000)
)

// TopupOrder represents a QRIS top-up order stored in topup_orders.
type TopupOrder struct {
	ID              string     `json:"id"`
	OrderID         string     `json:"order_id"`
	AmountIDR       int64      `json:"amount_idr"`
	Status          string     `json:"status"`
	PaymentLinkURL  string     `json:"payment_link_url,omitempty"`
	PaymentCode     string     `json:"payment_code,omitempty"`
	PaymentCodeType string     `json:"payment_code_type,omitempty"`
	PaidAt          *time.Time `json:"paid_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	SandboxMode     string     `json:"sandbox_mode"`
}

// WalletSummary combines the user's current IDR balance, recent ledger transactions, and recent orders.
type WalletSummary struct {
	BalanceIDR        int64         `json:"balance_idr"`
	SandboxMode       string        `json:"sandbox_mode"`
	WebhookConfigured bool          `json:"webhook_configured"`
	Transactions      []Transaction `json:"transactions"`
	Orders            []TopupOrder  `json:"orders"`
}

// Service manages wallet balances, Sumopod QRIS top-up creation, and webhook settlement.
type Service struct {
	db                 *pgxpool.Pool
	provider           PaymentProvider
	webhookSecret      string
	webhookToken       string
	allowLocalSimulate bool
}

// NewService constructs a wallet Service.
func NewService(db *pgxpool.Pool, provider PaymentProvider, webhookSecret, webhookToken string, allowLocalSimulate bool) *Service {
	return &Service{
		db:                 db,
		provider:           provider,
		webhookSecret:      webhookSecret,
		webhookToken:       webhookToken,
		allowLocalSimulate: allowLocalSimulate,
	}
}

// GetSummary returns the authenticated user's balance, recent transactions, and recent top-up orders.
func (s *Service) GetSummary(ctx context.Context, userID string) (*WalletSummary, error) {
	var balance int64
	if err := s.db.QueryRow(ctx, `SELECT balance_idr FROM users WHERE id = $1::uuid`, userID).Scan(&balance); err != nil {
		return nil, fmt.Errorf("query balance: %w", err)
	}

	txRows, err := s.db.Query(ctx, `
		SELECT id::text, user_id::text, type, source, amount_idr, balance_after,
		       COALESCE(reference_id, ''), COALESCE(description, ''), created_at
		FROM wallet_transactions
		WHERE user_id = $1::uuid
		ORDER BY created_at DESC
		LIMIT 50
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("query transactions: %w", err)
	}
	defer txRows.Close()

	txs := make([]Transaction, 0)
	for txRows.Next() {
		var t Transaction
		if err := txRows.Scan(
			&t.ID, &t.UserID, &t.Type, &t.Source, &t.AmountIDR, &t.BalanceAfter,
			&t.ReferenceID, &t.Description, &t.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan transaction: %w", err)
		}
		txs = append(txs, t)
	}
	if err := txRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate transactions: %w", err)
	}

	ordRows, err := s.db.Query(ctx, `
		SELECT id::text, order_id, amount_idr, status,
		       COALESCE(payment_link_url, ''), COALESCE(payment_code, ''),
		       COALESCE(payment_code_type, ''), sandbox_mode, paid_at, created_at
		FROM topup_orders
		WHERE user_id = $1::uuid
		ORDER BY created_at DESC
		LIMIT 20
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("query topup orders: %w", err)
	}
	defer ordRows.Close()

	orders := make([]TopupOrder, 0)
	mode := s.provider.Mode()
	for ordRows.Next() {
		var o TopupOrder
		if err := ordRows.Scan(
			&o.ID, &o.OrderID, &o.AmountIDR, &o.Status,
			&o.PaymentLinkURL, &o.PaymentCode, &o.PaymentCodeType, &o.SandboxMode, &o.PaidAt, &o.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan order: %w", err)
		}
		orders = append(orders, o)
	}
	if err := ordRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate orders: %w", err)
	}

	webhookConfigured := strings.TrimSpace(s.webhookSecret) != "" || strings.TrimSpace(s.webhookToken) != ""

	return &WalletSummary{
		BalanceIDR:        balance,
		SandboxMode:       mode,
		WebhookConfigured: webhookConfigured,
		Transactions:      txs,
		Orders:            orders,
	}, nil
}

// CreateTopup inserts a pending topup_orders record and initiates a QRIS payment request.
func (s *Service) CreateTopup(ctx context.Context, userID string, amountIDR int64) (*TopupOrder, error) {
	if amountIDR < MinTopupIDR || amountIDR > MaxTopupIDR {
		return nil, fmt.Errorf("%w: nominal top-up minimal Rp 10.000 dan maksimal Rp 50.000.000", ErrInvalidAmount)
	}

	orderID, err := generateOrderID()
	if err != nil {
		return nil, err
	}

	var id string
	var createdAt time.Time
	providerMode := s.provider.Mode()
	err = s.db.QueryRow(ctx, `
		INSERT INTO topup_orders (user_id, order_id, amount_idr, status, sandbox_mode)
		VALUES ($1::uuid, $2, $3, 'pending', $4)
		RETURNING id::text, created_at
	`, userID, orderID, amountIDR, providerMode).Scan(&id, &createdAt)
	if err != nil {
		return nil, fmt.Errorf("insert pending topup order: %w", err)
	}

	payment, err := s.provider.CreateQRIS(ctx, orderID, amountIDR)
	if err != nil {
		_, _ = s.db.Exec(ctx, `UPDATE topup_orders SET status = 'failed' WHERE id = $1::uuid`, id)
		return nil, err
	}

	_, err = s.db.Exec(ctx, `
		UPDATE topup_orders
		SET payment_link_url = NULLIF($1, ''), payment_code = NULLIF($2, ''), payment_code_type = NULLIF($3, ''), sandbox_mode = $4
		WHERE id = $5::uuid
	`, payment.PaymentLinkURL, payment.PaymentCode, payment.PaymentCodeType, payment.SandboxMode, id)
	if err != nil {
		return nil, fmt.Errorf("update topup payment details: %w", err)
	}

	return &TopupOrder{
		ID:              id,
		OrderID:         orderID,
		AmountIDR:       amountIDR,
		Status:          "pending",
		PaymentLinkURL:  payment.PaymentLinkURL,
		PaymentCode:     payment.PaymentCode,
		PaymentCodeType: payment.PaymentCodeType,
		CreatedAt:       createdAt,
		SandboxMode:     payment.SandboxMode,
	}, nil
}

// GetOrder fetches a single top-up order belonging to userID.
func (s *Service) GetOrder(ctx context.Context, userID, orderID string) (*TopupOrder, error) {
	var o TopupOrder
	err := s.db.QueryRow(ctx, `
		SELECT id::text, order_id, amount_idr, status,
		       COALESCE(payment_link_url, ''), COALESCE(payment_code, ''),
		       COALESCE(payment_code_type, ''), sandbox_mode, paid_at, created_at
		FROM topup_orders
		WHERE order_id = $1 AND user_id = $2::uuid
	`, strings.TrimSpace(orderID), userID).Scan(
		&o.ID, &o.OrderID, &o.AmountIDR, &o.Status,
		&o.PaymentLinkURL, &o.PaymentCode, &o.PaymentCodeType, &o.SandboxMode, &o.PaidAt, &o.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrOrderNotFound
		}
		return nil, fmt.Errorf("query topup order: %w", err)
	}
	return &o, nil
}

type webhookEnvelope struct {
	Event     string `json:"event"`
	EventType string `json:"event_type"`
	OrderID   string `json:"order_id"`
	Status    string `json:"status"`
	Amount    int64  `json:"amount"`
	Data      struct {
		OrderID string `json:"order_id"`
		Status  string `json:"status"`
		Amount  int64  `json:"amount"`
	} `json:"data"`
}

// ProcessWebhook verifies the raw webhook signature/token and settles the topup order atomically.
func (s *Service) ProcessWebhook(ctx context.Context, headers http.Header, rawBody []byte) (bool, error) {
	if err := VerifyWebhook(headers, rawBody, s.webhookSecret, s.webhookToken); err != nil {
		return false, err
	}

	var payload webhookEnvelope
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return false, fmt.Errorf("invalid webhook json: %w", err)
	}

	eventName := strings.ToLower(strings.TrimSpace(payload.Event))
	if eventName == "" {
		eventName = strings.ToLower(strings.TrimSpace(payload.EventType))
	}
	orderID := strings.TrimSpace(payload.Data.OrderID)
	if orderID == "" {
		orderID = strings.TrimSpace(payload.OrderID)
	}
	statusStr := strings.ToLower(strings.TrimSpace(payload.Data.Status))
	if statusStr == "" {
		statusStr = strings.ToLower(strings.TrimSpace(payload.Status))
	}
	payloadAmount := payload.Data.Amount
	if payloadAmount == 0 {
		payloadAmount = payload.Amount
	}

	// Sumopod dashboard "Save & Test" sends test events without a real order_id.
	if orderID == "" && (strings.Contains(eventName, "test") || eventName == "ping") {
		return true, nil
	}
	if orderID == "" {
		return false, fmt.Errorf("%w: order_id kosong pada payload webhook", ErrInvalidAmount)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin webhook tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var id, userID, currentStatus string
	var amountIDR int64
	err = tx.QueryRow(ctx, `
		SELECT id::text, user_id::text, amount_idr, status
		FROM topup_orders
		WHERE order_id = $1
		FOR UPDATE
	`, orderID).Scan(&id, &userID, &amountIDR, &currentStatus)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrOrderNotFound
		}
		return false, fmt.Errorf("lock topup order: %w", err)
	}

	// Idempotent: already settled.
	if currentStatus == "paid" {
		if err := tx.Commit(ctx); err != nil {
			return false, fmt.Errorf("commit idempotent webhook: %w", err)
		}
		return false, nil
	}

	switch {
	case eventName == "payment.completed" || statusStr == "completed" || statusStr == "paid" || statusStr == "settled":
		if err := validateWebhookAmount(payloadAmount, amountIDR); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE topup_orders SET status = 'paid', paid_at = now() WHERE id = $1::uuid`, id); err != nil {
			return false, fmt.Errorf("mark order paid: %w", err)
		}
		if _, err := CreditTx(ctx, tx, userID, amountIDR, "topup", orderID, fmt.Sprintf("Top-up saldo QRIS (%s)", orderID)); err != nil {
			return false, err
		}
	case eventName == "payment.expired" || statusStr == "expired":
		if currentStatus == "pending" {
			if _, err := tx.Exec(ctx, `UPDATE topup_orders SET status = 'expired' WHERE id = $1::uuid`, id); err != nil {
				return false, fmt.Errorf("mark order expired: %w", err)
			}
		}
	case eventName == "payment.failed" || statusStr == "failed":
		if currentStatus == "pending" {
			if _, err := tx.Exec(ctx, `UPDATE topup_orders SET status = 'failed' WHERE id = $1::uuid`, id); err != nil {
				return false, fmt.Errorf("mark order failed: %w", err)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit webhook tx: %w", err)
	}
	return false, nil
}

// SimulatePaid marks a pending order as paid in local development when no Sumopod API key is configured.
func (s *Service) SimulatePaid(ctx context.Context, userID, orderID string) (*TopupOrder, error) {
	if !s.allowLocalSimulate {
		return nil, ErrSimulationDisabled
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin simulate tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var o TopupOrder
	err = tx.QueryRow(ctx, `
		SELECT id::text, order_id, amount_idr, status,
		       COALESCE(payment_link_url, ''), COALESCE(payment_code, ''),
		       COALESCE(payment_code_type, ''), sandbox_mode, paid_at, created_at
		FROM topup_orders
		WHERE order_id = $1 AND user_id = $2::uuid
		FOR UPDATE
	`, strings.TrimSpace(orderID), userID).Scan(
		&o.ID, &o.OrderID, &o.AmountIDR, &o.Status,
		&o.PaymentLinkURL, &o.PaymentCode, &o.PaymentCodeType, &o.SandboxMode, &o.PaidAt, &o.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrOrderNotFound
		}
		return nil, fmt.Errorf("lock order for simulation: %w", err)
	}
	if o.SandboxMode != "local_mock" {
		return nil, fmt.Errorf("%w: simulasi lokal hanya berlaku untuk tagihan mode local_mock", ErrSimulationDisabled)
	}

	if o.Status != "paid" {
		if err := tx.QueryRow(ctx, `
			UPDATE topup_orders
			SET status = 'paid', paid_at = now()
			WHERE id = $1::uuid
			RETURNING status, paid_at
		`, o.ID).Scan(&o.Status, &o.PaidAt); err != nil {
			return nil, fmt.Errorf("update simulated paid order: %w", err)
		}
		if _, err := CreditTx(ctx, tx, userID, o.AmountIDR, "topup", o.OrderID, fmt.Sprintf("Simulasi Top-up QRIS (%s)", o.OrderID)); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit simulate tx: %w", err)
	}
	return &o, nil
}

func validateWebhookAmount(payloadAmount, expectedAmount int64) error {
	if payloadAmount < 0 {
		return fmt.Errorf("%w: nominal webhook tidak valid (%d)", ErrInvalidAmount, payloadAmount)
	}
	if payloadAmount > 0 && payloadAmount != expectedAmount {
		return fmt.Errorf("%w: nominal webhook (%d) tidak cocok dengan tagihan (%d)", ErrInvalidAmount, payloadAmount, expectedAmount)
	}
	return nil
}

func generateOrderID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate order suffix: %w", err)
	}
	return fmt.Sprintf("KSM-%d-%s", time.Now().UnixMilli(), strings.ToUpper(hex.EncodeToString(b[:]))), nil
}
