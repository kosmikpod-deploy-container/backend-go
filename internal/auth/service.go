package auth

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"
)

var (
	ErrInvalidInput       = errors.New("invalid input")
	ErrEmailTaken         = errors.New("email already registered")
	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrTooManyAttempts    = errors.New("too many login attempts, please wait a minute")
	ErrNotFound           = errors.New("user not found")
)

const (
	maxLoginFailures   = 5
	loginFailWindow    = time.Minute
	minPasswordLength  = 8
	maxPasswordLength  = 72
	blacklistKeyPrefix = "auth:blacklist:"
	loginFailKeyPrefix = "auth:login_fail:"
)

// User represents a public KOSMIKPOD account profile.
type User struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Email      string    `json:"email"`
	BalanceIDR int64     `json:"balance_idr"`
	CreatedAt  time.Time `json:"created_at"`
}

// AuthResult contains the issued JWT token and authenticated user.
type AuthResult struct {
	Token string `json:"token"`
	User  User   `json:"user"`
}

// Service handles user registration, login, logout revocation, and profile lookup.
type Service struct {
	db     *pgxpool.Pool
	redis  *redis.Client
	tokens *TokenManager
}

// NewService constructs an auth Service.
func NewService(db *pgxpool.Pool, redisClient *redis.Client, tokens *TokenManager) *Service {
	return &Service{
		db:     db,
		redis:  redisClient,
		tokens: tokens,
	}
}

// Register creates a new user with zero initial balance and issues a JWT.
func (s *Service) Register(ctx context.Context, name, email, password string) (*AuthResult, error) {
	cleanName := strings.TrimSpace(name)
	cleanEmail := normalizeEmail(email)
	if cleanName == "" || len(cleanName) > 100 {
		return nil, fmt.Errorf("%w: nama wajib diisi (maks 100 karakter)", ErrInvalidInput)
	}
	if _, err := mail.ParseAddress(cleanEmail); err != nil {
		return nil, fmt.Errorf("%w: format email tidak valid", ErrInvalidInput)
	}
	if len(password) < minPasswordLength || len(password) > maxPasswordLength {
		return nil, fmt.Errorf("%w: password harus %d-%d karakter", ErrInvalidInput, minPasswordLength, maxPasswordLength)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}

	var u User
	err = s.db.QueryRow(ctx, `
		INSERT INTO users (name, email, password_hash, balance_idr)
		VALUES ($1, $2, $3, 0)
		RETURNING id::text, name, email, balance_idr, created_at
	`, cleanName, cleanEmail, string(hash)).Scan(
		&u.ID, &u.Name, &u.Email, &u.BalanceIDR, &u.CreatedAt,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrEmailTaken
		}
		return nil, fmt.Errorf("insert user: %w", err)
	}

	token, _, _, err := s.tokens.Issue(u.ID)
	if err != nil {
		return nil, err
	}

	return &AuthResult{Token: token, User: u}, nil
}

// Login verifies user credentials, enforces Redis brute-force protection, and issues a JWT.
func (s *Service) Login(ctx context.Context, clientIP, email, password string) (*AuthResult, error) {
	cleanEmail := normalizeEmail(email)
	if cleanEmail == "" || password == "" {
		return nil, fmt.Errorf("%w: email dan password wajib diisi", ErrInvalidInput)
	}

	failKey := loginFailKeyPrefix + strings.TrimSpace(clientIP) + ":" + cleanEmail
	if s.redis != nil {
		attempts, err := s.redis.Get(ctx, failKey).Int()
		if err == nil && attempts >= maxLoginFailures {
			return nil, ErrTooManyAttempts
		}
	}

	var u User
	var passwordHash string
	err := s.db.QueryRow(ctx, `
		SELECT id::text, name, email, password_hash, balance_idr, created_at
		FROM users
		WHERE email = $1
	`, cleanEmail).Scan(&u.ID, &u.Name, &u.Email, &passwordHash, &u.BalanceIDR, &u.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			s.recordLoginFailure(ctx, failKey)
			return nil, ErrInvalidCredentials
		}
		return nil, fmt.Errorf("query user: %w", err)
	}

	if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)); err != nil {
		s.recordLoginFailure(ctx, failKey)
		return nil, ErrInvalidCredentials
	}

	if s.redis != nil {
		_ = s.redis.Del(ctx, failKey).Err()
	}

	token, _, _, err := s.tokens.Issue(u.ID)
	if err != nil {
		return nil, err
	}

	return &AuthResult{Token: token, User: u}, nil
}

// Logout blacklists the JWT ID in Redis until its expiration time.
func (s *Service) Logout(ctx context.Context, jti string, expiresAt time.Time) error {
	if s.redis == nil || jti == "" {
		return nil
	}
	ttl := time.Until(expiresAt)
	if ttl <= 0 {
		return nil
	}
	return s.redis.Set(ctx, blacklistKeyPrefix+jti, "1", ttl).Err()
}

// IsBlacklisted checks whether a JWT ID has been revoked.
func (s *Service) IsBlacklisted(ctx context.Context, jti string) (bool, error) {
	if s.redis == nil || jti == "" {
		return false, nil
	}
	exists, err := s.redis.Exists(ctx, blacklistKeyPrefix+jti).Result()
	if err != nil {
		return false, err
	}
	return exists > 0, nil
}

// Me retrieves the current profile and balance for userID.
func (s *Service) Me(ctx context.Context, userID string) (*User, error) {
	var u User
	err := s.db.QueryRow(ctx, `
		SELECT id::text, name, email, balance_idr, created_at
		FROM users
		WHERE id = $1::uuid
	`, userID).Scan(&u.ID, &u.Name, &u.Email, &u.BalanceIDR, &u.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("query user profile: %w", err)
	}
	return &u, nil
}

func (s *Service) recordLoginFailure(ctx context.Context, failKey string) {
	if s.redis == nil {
		return
	}
	count, err := s.redis.Incr(ctx, failKey).Result()
	if err == nil && count == 1 {
		_ = s.redis.Expire(ctx, failKey, loginFailWindow).Err()
	}
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}
