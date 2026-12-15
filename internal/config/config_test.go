package config

import "testing"

func TestLoadValidationAndDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("JWT_SECRET", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected error when DATABASE_URL is missing")
	}

	t.Setenv("DATABASE_URL", "postgres://user:pass@localhost:5432/db")
	t.Setenv("JWT_SECRET", "short")
	if _, err := Load(); err == nil {
		t.Fatal("expected error when JWT_SECRET is too short")
	}

	t.Setenv("JWT_SECRET", "valid-secret-at-least-16-chars")
	t.Setenv("CORS_ALLOWED_ORIGINS", "http://localhost:5173, https://kosmikpod.pages.dev")
	t.Setenv("PUBLIC_CONTAINER_HOST", "https://app.example.com/")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Port != "8080" {
		t.Fatalf("got port %q, want 8080", cfg.Port)
	}
	if len(cfg.CORSAllowedOrigins) != 2 || cfg.CORSAllowedOrigins[1] != "https://kosmikpod.pages.dev" {
		t.Fatalf("unexpected CORS origins: %#v", cfg.CORSAllowedOrigins)
	}
	if cfg.PublicContainerURL != "https://app.example.com" {
		t.Fatalf("got PublicContainerURL %q, want trimmed trailing slash", cfg.PublicContainerURL)
	}
}
