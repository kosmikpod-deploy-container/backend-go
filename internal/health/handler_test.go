package health

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthHandler(t *testing.T) {
	okProbe := func(context.Context) error { return nil }
	errProbe := func(context.Context) error { return errors.New("connection refused") }

	tests := []struct {
		name           string
		pg, redis, dkr Checker
		wantCode       int
		wantStatus     string
		wantDocker     string
	}{
		{
			name:       "all up",
			pg:         okProbe,
			redis:      okProbe,
			dkr:        okProbe,
			wantCode:   http.StatusOK,
			wantStatus: "ok",
			wantDocker: "up",
		},
		{
			name:       "core up while docker stopped",
			pg:         okProbe,
			redis:      okProbe,
			dkr:        errProbe,
			wantCode:   http.StatusOK,
			wantStatus: "ok",
			wantDocker: "down",
		},
		{
			name:       "postgres down degrades health",
			pg:         errProbe,
			redis:      okProbe,
			dkr:        okProbe,
			wantCode:   http.StatusServiceUnavailable,
			wantStatus: "degraded",
			wantDocker: "up",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHandler(tc.pg, tc.redis, tc.dkr)
			req := httptest.NewRequest(http.MethodGet, "/health", nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("got status %d, want %d", rec.Code, tc.wantCode)
			}

			var body response
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode json: %v", err)
			}
			if body.Status != tc.wantStatus {
				t.Fatalf("got body status %q, want %q", body.Status, tc.wantStatus)
			}
			if body.Services["docker"] != tc.wantDocker {
				t.Fatalf("got docker %q, want %q", body.Services["docker"], tc.wantDocker)
			}
		})
	}
}
