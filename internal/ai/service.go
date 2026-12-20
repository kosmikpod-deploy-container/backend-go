package ai

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"kosmikpod/internal/wallet"
)

const (
	maxActiveKeysPerUser = 20
	defaultMaxTokens     = 1024
	maxAllowedTokens     = 4096
)

var (
	ErrInvalidKeyName     = errors.New("nama API key wajib diisi (1-60 karakter)")
	ErrKeyNotFound        = errors.New("API key tidak ditemukan")
	ErrUnauthorizedAPIKey = errors.New("API key tidak valid atau sudah dicabut")
	ErrTooManyKeys        = errors.New("batas maksimal 20 API key aktif per akun telah tercapai")

	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// APIKey represents stored metadata for an AI Gateway API key (never includes secret hash).
type APIKey struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	KeyPrefix string    `json:"key_prefix"`
	IsActive  bool      `json:"is_active"`
	CreatedAt time.Time `json:"created_at"`
}

// CreatedAPIKey returns the plaintext sk-kosmik-... key once at creation time.
type CreatedAPIKey struct {
	APIKey
	PlaintextKey string `json:"plaintext_key"`
}

// UsageLog represents a billed AI completion log stored in ai_usage_logs.
type UsageLog struct {
	ID               string    `json:"id"`
	APIKeyID         string    `json:"api_key_id,omitempty"`
	APIKeyName       string    `json:"api_key_name,omitempty"`
	Model            string    `json:"model"`
	UpstreamProvider string    `json:"upstream_provider"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	TotalTokens      int       `json:"total_tokens"`
	CostIDR          int64     `json:"cost_idr"`
	CreatedAt        time.Time `json:"created_at"`
}

// UsageStats summarizes total AI activity for an account.
type UsageStats struct {
	TotalRequests int64 `json:"total_requests"`
	TotalTokens   int64 `json:"total_tokens"`
	TotalSpentIDR int64 `json:"total_spent_idr"`
	ActiveKeys    int   `json:"active_keys"`
}

// Overview combines catalog, user API keys, usage logs, and current balance for Dashboard UI.
type Overview struct {
	BalanceIDR int64       `json:"balance_idr"`
	Models     []ModelInfo `json:"models"`
	Keys       []APIKey    `json:"keys"`
	UsageLogs  []UsageLog  `json:"usage_logs"`
	Stats      UsageStats  `json:"stats"`
}

// Service manages AI API keys, gateway routing, token accounting, and atomic wallet deductions.
type Service struct {
	db             *pgxpool.Pool
	executor       CompletionExecutor
	groqKey        string
	geminiKey      string
	openRouterKey  string
	allowLocalMock bool
}

// NewService constructs an AI Gateway Service.
func NewService(
	db *pgxpool.Pool,
	executor CompletionExecutor,
	groqKey, geminiKey, openRouterKey string,
	allowLocalMock bool,
) *Service {
	return &Service{
		db:             db,
		executor:       executor,
		groqKey:        strings.TrimSpace(groqKey),
		geminiKey:      strings.TrimSpace(geminiKey),
		openRouterKey:  strings.TrimSpace(openRouterKey),
		allowLocalMock: allowLocalMock,
	}
}

// Models returns the enriched model catalog reflecting live vs mock availability.
func (s *Service) Models() []ModelInfo {
	return ListModels(s.groqKey, s.geminiKey, s.openRouterKey, s.allowLocalMock)
}

// GetOverview loads dashboard AI overview (models, user's API keys, recent logs, balance, aggregate stats).
func (s *Service) GetOverview(ctx context.Context, userID string) (*Overview, error) {
	var balance int64
	if err := s.db.QueryRow(ctx, `SELECT balance_idr FROM users WHERE id = $1::uuid`, userID).Scan(&balance); err != nil {
		return nil, fmt.Errorf("query balance for AI overview: %w", err)
	}

	keys, err := s.listKeys(ctx, userID)
	if err != nil {
		return nil, err
	}

	logs, err := s.listUsageLogs(ctx, userID)
	if err != nil {
		return nil, err
	}

	var stats UsageStats
	if err := s.db.QueryRow(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(prompt_tokens + completion_tokens), 0),
		       COALESCE(SUM(cost_idr), 0)
		FROM ai_usage_logs
		WHERE user_id = $1::uuid
	`, userID).Scan(&stats.TotalRequests, &stats.TotalTokens, &stats.TotalSpentIDR); err != nil {
		return nil, fmt.Errorf("query AI aggregate stats: %w", err)
	}
	for _, k := range keys {
		if k.IsActive {
			stats.ActiveKeys++
		}
	}

	return &Overview{
		BalanceIDR: balance,
		Models:     s.Models(),
		Keys:       keys,
		UsageLogs:  logs,
		Stats:      stats,
	}, nil
}

// CreateKey generates a new sk-kosmik-... API key, persists only its SHA-256 hash, and returns the secret once.
func (s *Service) CreateKey(ctx context.Context, userID, name string) (*CreatedAPIKey, error) {
	trimmedName := strings.TrimSpace(name)
	if len(trimmedName) == 0 || len([]rune(trimmedName)) > 60 {
		return nil, ErrInvalidKeyName
	}

	var activeCount int
	if err := s.db.QueryRow(ctx, `
		SELECT COUNT(*) FROM ai_api_keys WHERE user_id = $1::uuid AND is_active = true
	`, userID).Scan(&activeCount); err != nil {
		return nil, fmt.Errorf("count active keys: %w", err)
	}
	if activeCount >= maxActiveKeysPerUser {
		return nil, ErrTooManyKeys
	}

	plaintext, prefix, hashHex, err := generateAPIKeyPair()
	if err != nil {
		return nil, err
	}

	var out CreatedAPIKey
	err = s.db.QueryRow(ctx, `
		INSERT INTO ai_api_keys (user_id, name, key_prefix, key_hash, is_active)
		VALUES ($1::uuid, $2, $3, $4, true)
		RETURNING id::text, name, key_prefix, is_active, created_at
	`, userID, trimmedName, prefix, hashHex).Scan(
		&out.ID,
		&out.Name,
		&out.KeyPrefix,
		&out.IsActive,
		&out.CreatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("insert AI API key: %w", err)
	}
	out.PlaintextKey = plaintext
	return &out, nil
}

// RevokeKey marks a user-owned API key inactive.
func (s *Service) RevokeKey(ctx context.Context, userID, keyID string) error {
	cleanKeyID := strings.TrimSpace(keyID)
	if !uuidPattern.MatchString(cleanKeyID) {
		return ErrKeyNotFound
	}

	tag, err := s.db.Exec(ctx, `
		UPDATE ai_api_keys
		SET is_active = false
		WHERE id = $1::uuid AND user_id = $2::uuid
	`, cleanKeyID, userID)
	if err != nil {
		return fmt.Errorf("revoke AI API key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrKeyNotFound
	}
	return nil
}

// AuthenticateAPIKey verifies an external Bearer sk-kosmik-... token and returns its owning userID and keyID.
func (s *Service) AuthenticateAPIKey(ctx context.Context, rawKey string) (userID string, keyID string, err error) {
	trimmed := strings.TrimSpace(rawKey)
	if !strings.HasPrefix(trimmed, "sk-kosmik-") {
		return "", "", ErrUnauthorizedAPIKey
	}
	hashHex := hashKey(trimmed)

	err = s.db.QueryRow(ctx, `
		SELECT id::text, user_id::text
		FROM ai_api_keys
		WHERE key_hash = $1 AND is_active = true
	`, hashHex).Scan(&keyID, &userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", ErrUnauthorizedAPIKey
		}
		return "", "", fmt.Errorf("lookup AI API key: %w", err)
	}
	return userID, keyID, nil
}

// Chat executes an OpenAI-compatible chat completion and atomically deducts token cost from the user's wallet.
func (s *Service) Chat(ctx context.Context, userID string, apiKeyID *string, req ChatCompletionRequest) (*ChatCompletionResponse, error) {
	if req.Stream {
		return nil, ErrStreamingNotAllowed
	}

	model, ok := ResolveModel(req.Model)
	if !ok {
		return nil, ErrModelNotFound
	}

	cleanedMsgs, err := validateMessages(req.Messages)
	if err != nil {
		return nil, err
	}
	req.Messages = cleanedMsgs

	if err := validateAndDefaultOptions(&req); err != nil {
		return nil, err
	}

	var validatedKeyID *string
	if apiKeyID != nil && strings.TrimSpace(*apiKeyID) != "" {
		cleanID := strings.TrimSpace(*apiKeyID)
		if !uuidPattern.MatchString(cleanID) {
			return nil, ErrKeyNotFound
		}
		var exists bool
		if err := s.db.QueryRow(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM ai_api_keys
				WHERE id = $1::uuid AND user_id = $2::uuid AND is_active = true
			)
		`, cleanID, userID).Scan(&exists); err != nil {
			return nil, fmt.Errorf("verify key ownership: %w", err)
		}
		if !exists {
			return nil, ErrUnauthorizedAPIKey
		}
		validatedKeyID = &cleanID
	}

	// Pre-flight worst-case balance check before calling upstream AI provider.
	var currentBalance int64
	if err := s.db.QueryRow(ctx, `SELECT balance_idr FROM users WHERE id = $1::uuid`, userID).Scan(&currentBalance); err != nil {
		return nil, fmt.Errorf("check balance before AI call: %w", err)
	}
	estimatedPrompt := estimateMessagesTokens(req.Messages)
	worstCaseCost := CalculateCostIDR(estimatedPrompt, *req.MaxTokens, model.PricePer1KIDR)
	if currentBalance < worstCaseCost {
		return nil, fmt.Errorf("%w: saldo Anda Rp %d belum cukup untuk estimasi maksimal Rp %d (max_tokens=%d)", wallet.ErrInsufficientBalance, currentBalance, worstCaseCost, *req.MaxTokens)
	}

	completion, usedProvider, execMode, err := s.executor.Execute(ctx, model, req)
	if err != nil {
		return nil, err
	}

	costIDR := CalculateCostIDR(completion.Usage.PromptTokens, completion.Usage.CompletionTokens, model.PricePer1KIDR)

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin AI billing tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var logID string
	err = tx.QueryRow(ctx, `
		INSERT INTO ai_usage_logs (user_id, api_key_id, model, upstream_provider, prompt_tokens, completion_tokens, cost_idr)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7)
		RETURNING id::text
	`, userID, validatedKeyID, model.ID, usedProvider, completion.Usage.PromptTokens, completion.Usage.CompletionTokens, costIDR).Scan(&logID)
	if err != nil {
		return nil, fmt.Errorf("insert AI usage log: %w", err)
	}

	desc := fmt.Sprintf("AI Gateway %s (%d token)", model.ID, completion.Usage.TotalTokens)
	ledgerTx, err := wallet.DebitTx(ctx, tx, userID, costIDR, "ai", logID, desc)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit AI billing tx: %w", err)
	}

	completion.KosmikPod = &KosmikBillingMeta{
		UpstreamProvider: usedProvider,
		ExecutionMode:    execMode,
		CostIDR:          costIDR,
		BalanceAfterIDR:  ledgerTx.BalanceAfter,
	}
	return completion, nil
}

func (s *Service) listKeys(ctx context.Context, userID string) ([]APIKey, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id::text, name, key_prefix, is_active, created_at
		FROM ai_api_keys
		WHERE user_id = $1::uuid
		ORDER BY created_at DESC
		LIMIT 50
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("query AI API keys: %w", err)
	}
	defer rows.Close()

	keys := make([]APIKey, 0)
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(&k.ID, &k.Name, &k.KeyPrefix, &k.IsActive, &k.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan AI API key: %w", err)
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func (s *Service) listUsageLogs(ctx context.Context, userID string) ([]UsageLog, error) {
	rows, err := s.db.Query(ctx, `
		SELECT l.id::text,
		       COALESCE(l.api_key_id::text, ''),
		       COALESCE(k.name, 'Dashboard Playground'),
		       l.model,
		       l.upstream_provider,
		       l.prompt_tokens,
		       l.completion_tokens,
		       l.cost_idr,
		       l.created_at
		FROM ai_usage_logs l
		LEFT JOIN ai_api_keys k ON k.id = l.api_key_id
		WHERE l.user_id = $1::uuid
		ORDER BY l.created_at DESC
		LIMIT 30
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("query AI usage logs: %w", err)
	}
	defer rows.Close()

	logs := make([]UsageLog, 0)
	for rows.Next() {
		var u UsageLog
		if err := rows.Scan(
			&u.ID, &u.APIKeyID, &u.APIKeyName, &u.Model, &u.UpstreamProvider,
			&u.PromptTokens, &u.CompletionTokens, &u.CostIDR, &u.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan AI usage log: %w", err)
		}
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
		logs = append(logs, u)
	}
	return logs, rows.Err()
}

func validateAndDefaultOptions(req *ChatCompletionRequest) error {
	if req.MaxTokens == nil {
		def := defaultMaxTokens
		req.MaxTokens = &def
	} else if *req.MaxTokens < 1 || *req.MaxTokens > maxAllowedTokens {
		return fmt.Errorf("%w: max_tokens harus antara 1 dan %d", ErrInvalidChatRequest, maxAllowedTokens)
	}

	if req.Temperature != nil && (*req.Temperature < 0 || *req.Temperature > 2) {
		return fmt.Errorf("%w: temperature harus antara 0 dan 2", ErrInvalidChatRequest)
	}
	return nil
}

func validateMessages(msgs []ChatMessage) ([]ChatMessage, error) {
	if len(msgs) == 0 || len(msgs) > 50 {
		return nil, fmt.Errorf("%w: jumlah pesan harus antara 1 dan 50", ErrInvalidChatRequest)
	}
	cleaned := make([]ChatMessage, 0, len(msgs))
	for _, m := range msgs {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		content := strings.TrimSpace(m.Content)
		if role != "system" && role != "user" && role != "assistant" {
			return nil, fmt.Errorf("%w: role pesan tidak valid (%s)", ErrInvalidChatRequest, m.Role)
		}
		if content == "" {
			return nil, fmt.Errorf("%w: isi pesan tidak boleh kosong", ErrInvalidChatRequest)
		}
		cleaned = append(cleaned, ChatMessage{Role: role, Content: content})
	}
	return cleaned, nil
}

func generateAPIKeyPair() (plaintext, prefix, hashHex string, err error) {
	var raw [20]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", "", fmt.Errorf("generate API key entropy: %w", err)
	}
	encoded := hex.EncodeToString(raw[:])
	plaintext = "sk-kosmik-" + encoded
	prefix = "sk-kosmik-" + encoded[:6] + "..."
	hashHex = hashKey(plaintext)
	return plaintext, prefix, hashHex, nil
}

func hashKey(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}
