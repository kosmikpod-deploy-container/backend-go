package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRequestSubjectKeyIsolation(t *testing.T) {
	reqIP := httptest.NewRequest(http.MethodPost, "/api/auth/register", nil)
	reqIP.RemoteAddr = "203.0.113.5:54321"
	if got := requestSubjectKey(reqIP, false); got != "ip:203.0.113.5" {
		t.Fatalf("unexpected IP key: %q", got)
	}

	reqA := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqA.RemoteAddr = "203.0.113.5:54321"
	reqA.Header.Set("Authorization", "Bearer sk-kosmik-aaa")

	reqB := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqB.RemoteAddr = "203.0.113.5:54321"
	reqB.Header.Set("Authorization", "Bearer sk-kosmik-bbb")

	keyA := requestSubjectKey(reqA, true)
	keyB := requestSubjectKey(reqB, true)
	if keyA == keyB {
		t.Fatalf("expected distinct auth-scoped keys for different tokens, got %q", keyA)
	}

	// Nil Redis client fails open cleanly
	mw := Middleware(nil, Options{Prefix: "test", Limit: 1, Window: time.Minute})
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, reqIP)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 fail-open with nil redis, got %d", rec.Code)
	}
}
