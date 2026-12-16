package containers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"kosmikpod/internal/auth"
	"kosmikpod/internal/wallet"
)

func TestTemplateCatalogAndNameValidation(t *testing.T) {
	templates := ListTemplates()
	if len(templates) < 4 {
		t.Fatalf("expected at least 4 templates, got %d", len(templates))
	}

	whoami, ok := ResolveTemplate("WHOAMI")
	if !ok || whoami.Image != "traefik/whoami:v1.10" || whoami.CostIDR != 5_000 {
		t.Fatalf("unexpected whoami resolution: ok=%v tpl=%+v", ok, whoami)
	}

	if _, ok := ResolveTemplate("evil-custom-image"); ok {
		t.Fatalf("expected unknown template to be rejected")
	}

	if got, err := ValidateName(" web-demo_01 "); err != nil || got != "web-demo_01" {
		t.Fatalf("expected valid name trimmed, got=%q err=%v", got, err)
	}
	for _, bad := range []string{"", "ab", "-starts-with-dash", "has space", "../etc"} {
		if _, err := ValidateName(bad); err == nil {
			t.Fatalf("expected error for invalid container name %q", bad)
		}
	}
}

type mockContainerManager struct {
	deployErr error
	actionErr error
}

func (m *mockContainerManager) GetOverview(_ context.Context, _ string) (*Overview, error) {
	return &Overview{
		BalanceIDR:      100_000,
		DockerAvailable: true,
		Templates:       ListTemplates(),
		Containers:      []Instance{},
	}, nil
}

func (m *mockContainerManager) Deploy(_ context.Context, _, templateID, rawName string) (*Instance, error) {
	if m.deployErr != nil {
		return nil, m.deployErr
	}
	tpl, ok := ResolveTemplate(templateID)
	if !ok {
		return nil, ErrTemplateNotFound
	}
	cleanName, err := ValidateName(rawName)
	if err != nil {
		return nil, err
	}
	return &Instance{
		ID:         "11111111-1111-1111-1111-111111111111",
		Name:       cleanName,
		TemplateID: tpl.ID,
		Image:      tpl.Image,
		HostPort:   49155,
		PublicURL:  "http://localhost:49155",
		Status:     "running",
		CostIDR:    tpl.CostIDR,
		CreatedAt:  time.Now(),
	}, nil
}

func (m *mockContainerManager) Start(_ context.Context, _, id string) (*Instance, error) {
	if m.actionErr != nil {
		return nil, m.actionErr
	}
	return &Instance{ID: id, Status: "running", HostPort: 49155, PublicURL: "http://localhost:49155"}, nil
}

func (m *mockContainerManager) Stop(_ context.Context, _, id string) (*Instance, error) {
	if m.actionErr != nil {
		return nil, m.actionErr
	}
	return &Instance{ID: id, Status: "exited"}, nil
}

func (m *mockContainerManager) Delete(_ context.Context, _, _ string) error {
	return m.actionErr
}

func (m *mockContainerManager) Logs(_ context.Context, _, _ string, _ int) (string, string, error) {
	if m.actionErr != nil {
		return "", "", m.actionErr
	}
	return "running", "2026-12-16T13:10:00Z Starting server on :80", nil
}

type fakeAuthManager struct{}

func (fakeAuthManager) Register(_ context.Context, _, _, _ string) (*auth.AuthResult, error) {
	return nil, nil
}
func (fakeAuthManager) Login(_ context.Context, _, _, _ string) (*auth.AuthResult, error) {
	return nil, nil
}
func (fakeAuthManager) Logout(_ context.Context, _ string, _ time.Time) error { return nil }
func (fakeAuthManager) IsBlacklisted(_ context.Context, _ string) (bool, error) {
	return false, nil
}
func (fakeAuthManager) Me(_ context.Context, _ string) (*auth.User, error) { return nil, nil }

func TestContainerHandlersStatusAndResponses(t *testing.T) {
	tm := auth.NewTokenManager("test-secret-key-at-least-32-chars", time.Hour)
	authHandler := auth.NewHandler(fakeAuthManager{}, tm)
	svc := &mockContainerManager{}
	h := NewHandler(svc)

	r := chi.NewRouter()
	r.Group(func(pr chi.Router) {
		pr.Use(authHandler.RequireAuth)
		pr.Get("/api/containers/overview", h.GetOverview)
		pr.Post("/api/containers", h.Deploy)
		pr.Post("/api/containers/{id}/start", h.Start)
		pr.Post("/api/containers/{id}/stop", h.Stop)
		pr.Get("/api/containers/{id}/logs", h.Logs)
		pr.Delete("/api/containers/{id}", h.Delete)
	})

	tok, _, _, err := tm.Issue("user-1", "user")
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}

	reqWithAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. Deploy success -> 201
	rec := reqWithAuth(http.MethodPost, "/api/containers", `{"template_id":"whoami","name":"lab-echo"}`)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"http://localhost:49155"`) {
		t.Fatalf("expected 201 created with public URL, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. Invalid name -> 400
	badNameRec := reqWithAuth(http.MethodPost, "/api/containers", `{"template_id":"whoami","name":"x"}`)
	if badNameRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 bad name, got %d", badNameRec.Code)
	}

	// 3. Insufficient balance -> 402
	svc.deployErr = wallet.ErrInsufficientBalance
	lowBalRec := reqWithAuth(http.MethodPost, "/api/containers", `{"template_id":"whoami","name":"lab-echo"}`)
	if lowBalRec.Code != http.StatusPaymentRequired {
		t.Fatalf("expected 402 insufficient balance, got %d", lowBalRec.Code)
	}

	// 4. Docker daemon unavailable -> 503
	svc.deployErr = ErrRuntimeUnavailable
	downRec := reqWithAuth(http.MethodPost, "/api/containers", `{"template_id":"whoami","name":"lab-echo"}`)
	if downRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 runtime unavailable, got %d", downRec.Code)
	}
	svc.deployErr = nil

	// 5. Logs endpoint -> 200 with logs payload
	logsRec := reqWithAuth(http.MethodGet, "/api/containers/11111111-1111-1111-1111-111111111111/logs?tail=50", "")
	if logsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 logs, got %d", logsRec.Code)
	}
	var logPayload map[string]string
	_ = json.Unmarshal(logsRec.Body.Bytes(), &logPayload)
	if !strings.Contains(logPayload["logs"], "Starting server on :80") {
		t.Fatalf("expected logs output, got %+v", logPayload)
	}
}
