package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/joho/godotenv"
)

// Config holds application configuration loaded from environment variables.
type Config struct {
	Port               string
	AppEnv             string
	TrustProxyHeaders  bool
	CORSAllowedOrigins []string
	PublicContainerURL string

	DatabaseURL string
	RedisURL    string
	JWTSecret   string

	SumopodPayBaseURL       string
	SumopodPayAPIKey        string
	SumopodPayWebhookSecret string
	SumopodPayWebhookToken  string

	SeedDemoAccounts  bool
	DemoAdminEmail    string
	DemoAdminPassword string
	DemoUserEmail     string
	DemoUserPassword  string

	GroqAPIKey       string
	GeminiAPIKey     string
	OpenRouterAPIKey string
}

// Load reads optional .env file and populates Config from environment variables.
func Load() (*Config, error) {
	_ = godotenv.Load()

	cfg := &Config{
		Port:                    getEnv("PORT", "8080"),
		AppEnv:                  getEnv("APP_ENV", "development"),
		TrustProxyHeaders:       strings.EqualFold(getEnv("TRUST_PROXY_HEADERS", "false"), "true"),
		CORSAllowedOrigins:      splitCSV(getEnv("CORS_ALLOWED_ORIGINS", "http://localhost:5173")),
		PublicContainerURL:      strings.TrimRight(getEnv("PUBLIC_CONTAINER_HOST", "http://localhost"), "/"),
		DatabaseURL:             os.Getenv("DATABASE_URL"),
		RedisURL:                getEnv("REDIS_URL", "redis://127.0.0.1:6379/0"),
		JWTSecret:               os.Getenv("JWT_SECRET"),
		SumopodPayBaseURL:       strings.TrimRight(getEnv("SUMOPOD_PAY_BASE_URL", "https://api-pay-sandbox.sumopod.com/api/v1"), "/"),
		SumopodPayAPIKey:        os.Getenv("SUMOPOD_PAY_API_KEY"),
		SumopodPayWebhookSecret: os.Getenv("SUMOPOD_PAY_WEBHOOK_SECRET"),
		SumopodPayWebhookToken:  os.Getenv("SUMOPOD_PAY_WEBHOOK_TOKEN"),
		SeedDemoAccounts:        strings.EqualFold(getEnv("SEED_DEMO_ACCOUNTS", "false"), "true"),
		DemoAdminEmail:          getEnv("DEMO_ADMIN_EMAIL", "admin@kosmikpod.dev"),
		DemoAdminPassword:       getEnv("DEMO_ADMIN_PASSWORD", "AdminKosmik123!"),
		DemoUserEmail:           getEnv("DEMO_USER_EMAIL", "user@kosmikpod.dev"),
		DemoUserPassword:        getEnv("DEMO_USER_PASSWORD", "UserKosmik123!"),
		GroqAPIKey:              os.Getenv("GROQ_API_KEY"),
		GeminiAPIKey:            os.Getenv("GEMINI_API_KEY"),
		OpenRouterAPIKey:        os.Getenv("OPENROUTER_API_KEY"),
	}

	if cfg.DatabaseURL == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}
	isProd := strings.EqualFold(cfg.AppEnv, "production")
	if isProd {
		if len(cfg.JWTSecret) < 32 {
			return nil, fmt.Errorf("JWT_SECRET must be at least 32 characters in production")
		}
		if cfg.SeedDemoAccounts {
			return nil, fmt.Errorf("SEED_DEMO_ACCOUNTS cannot be enabled in production")
		}
	} else if len(cfg.JWTSecret) < 16 {
		return nil, fmt.Errorf("JWT_SECRET must be at least 16 characters")
	}

	return cfg, nil
}

func getEnv(key, fallback string) string {
	if val := strings.TrimSpace(os.Getenv(key)); val != "" {
		return val
	}
	return fallback
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return []string{"http://localhost:5173"}
	}
	return out
}
