package wallet

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	ErrInsufficientBalance = errors.New("saldo tidak mencukupi")
	ErrInvalidAmount       = errors.New("nominal tidak valid")
	ErrOrderNotFound       = errors.New("order top-up tidak ditemukan")
	ErrUnauthorizedWebhook = errors.New("signature atau token webhook tidak valid")
	ErrPaymentGateway      = errors.New("gagal membuat transaksi pembayaran sandbox")
	ErrSimulationDisabled  = errors.New("simulasi lokal tidak aktif")
)

// Transaction represents an atomic credit or debit entry in wallet_transactions.
type Transaction struct {
	ID           string    `json:"id"`
	UserID       string    `json:"user_id"`
	Type         string    `json:"type"`
	Source       string    `json:"source"`
	AmountIDR    int64     `json:"amount_idr"`
	BalanceAfter int64     `json:"balance_after"`
	ReferenceID  string    `json:"reference_id,omitempty"`
	Description  string    `json:"description,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

// CreditTx atomically adds amountIDR to the user's balance and records a credit ledger entry.
func CreditTx(ctx context.Context, tx pgx.Tx, userID string, amountIDR int64, source, referenceID, description string) (*Transaction, error) {
	if amountIDR <= 0 {
		return nil, fmt.Errorf("%w: nominal kredit harus > 0", ErrInvalidAmount)
	}

	var balanceAfter int64
	err := tx.QueryRow(ctx, `
		UPDATE users
		SET balance_idr = balance_idr + $1
		WHERE id = $2::uuid
		RETURNING balance_idr
	`, amountIDR, userID).Scan(&balanceAfter)
	if err != nil {
		return nil, fmt.Errorf("credit balance: %w", err)
	}

	return insertTransaction(ctx, tx, userID, "credit", source, amountIDR, balanceAfter, referenceID, description)
}

// DebitTx atomically subtracts amountIDR if the user has sufficient balance and records a debit entry.
func DebitTx(ctx context.Context, tx pgx.Tx, userID string, amountIDR int64, source, referenceID, description string) (*Transaction, error) {
	if amountIDR <= 0 {
		return nil, fmt.Errorf("%w: nominal debit harus > 0", ErrInvalidAmount)
	}

	var balanceAfter int64
	err := tx.QueryRow(ctx, `
		UPDATE users
		SET balance_idr = balance_idr - $1
		WHERE id = $2::uuid AND balance_idr >= $1
		RETURNING balance_idr
	`, amountIDR, userID).Scan(&balanceAfter)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrInsufficientBalance
		}
		return nil, fmt.Errorf("debit balance: %w", err)
	}

	return insertTransaction(ctx, tx, userID, "debit", source, amountIDR, balanceAfter, referenceID, description)
}

func insertTransaction(ctx context.Context, tx pgx.Tx, userID, txType, source string, amountIDR, balanceAfter int64, referenceID, description string) (*Transaction, error) {
	var out Transaction
	err := tx.QueryRow(ctx, `
		INSERT INTO wallet_transactions (user_id, type, source, amount_idr, balance_after, reference_id, description)
		VALUES ($1::uuid, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, ''))
		RETURNING id::text, user_id::text, type, source, amount_idr, balance_after, COALESCE(reference_id, ''), COALESCE(description, ''), created_at
	`, userID, txType, source, amountIDR, balanceAfter, referenceID, description).Scan(
		&out.ID,
		&out.UserID,
		&out.Type,
		&out.Source,
		&out.AmountIDR,
		&out.BalanceAfter,
		&out.ReferenceID,
		&out.Description,
		&out.CreatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("insert wallet transaction: %w", err)
	}
	return &out, nil
}
