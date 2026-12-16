package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type fakeAuthService struct {
	blacklisted map[string]bool
	user        *User
	registerErr error
	loginErr    error
}

func (f *fakeAuthService) Register(_ context.Context, name, email, _ string) (*AuthResult, error) {
	if f.registerErr != nil {
		return nil, f.registerErr
	}
	return &AuthResult{
		Token: "tok-register",
		User:  User{ID: "u-1", Name: name, Email: email, Role: "user", BalanceIDR: 0},
	}, nil
}

func (f *fakeAuthService) Login(_ context.Context, _, email, _ string) (*AuthResult, error) {
	if f.loginErr != nil {
		return nil, f.loginErr
	}
	return &AuthResult{
		Token: "tok-login",
		User:  User{ID: "u-1", Name: "Aria", Email: email, Role: "user", BalanceIDR: 50000},
	}, nil
}

func (f *fakeAuthService) Logout(_ context.Context, jti string, _ time.Time) error {
	if f.blacklisted == nil {
		f.blacklisted = map[string]bool{}
	}
	f.blacklisted[jti] = true
	return nil
}

func (f *fakeAuthService) IsBlacklisted(_ context.Context, jti string) (bool, error) {
	return f.blacklisted[jti], nil
}

func (f *fakeAuthService) Me(_ context.Context, _ string) (*User, error) {
	if f.user == nil {
		return nil, ErrNotFound
	}
	return f.user, nil
}

func TestTokenManagerIssueAndVerify(t *testing.T) {
	tm := NewTokenManager("super-secret-jwt-key-12345", time.Hour)
	token, jti, exp, err := tm.Issue("user-123", "admin")
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	if jti == "" || exp.Before(time.Now()) {
		t.Fatalf("unexpected jti=%q or exp=%v", jti, exp)
	}

	claims, err := tm.Verify(token)
	if err != nil {
		t.Fatalf("verify token: %v", err)
	}
	if claims.Subject != "user-123" || claims.ID != jti || claims.Role != "admin" {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	other := NewTokenManager("wrong-secret-jwt-key-99999", time.Hour)
	if _, err := other.Verify(token); err == nil {
		t.Fatal("expected verify failure with wrong secret")
	}
}

func TestAuthMiddlewareAndLogoutFlow(t *testing.T) {
	tm := NewTokenManager("super-secret-jwt-key-12345", time.Hour)
	svc := &fakeAuthService{
		blacklisted: map[string]bool{},
		user:        &User{ID: "user-123", Name: "Budi", Email: "budi@kosmikpod.id", Role: "user", BalanceIDR: 25000},
	}
	h := NewHandler(svc, tm)

	token, _, _, err := tm.Issue("user-123", "user")
	if err != nil {
		t.Fatalf("issue: %v", err)
	}

	// Missing Authorization header -> 401
	reqNoAuth := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	recNoAuth := httptest.NewRecorder()
	h.RequireAuth(http.HandlerFunc(h.Me)).ServeHTTP(recNoAuth, reqNoAuth)
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", recNoAuth.Code)
	}

	// Valid token -> 200 on /me
	reqMe := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	reqMe.Header.Set("Authorization", "Bearer "+token)
	recMe := httptest.NewRecorder()
	h.RequireAuth(http.HandlerFunc(h.Me)).ServeHTTP(recMe, reqMe)
	if recMe.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", recMe.Code, recMe.Body.String())
	}

	// Logout revokes token -> subsequent /me returns 401
	reqLogout := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	reqLogout.Header.Set("Authorization", "Bearer "+token)
	recLogout := httptest.NewRecorder()
	h.RequireAuth(http.HandlerFunc(h.Logout)).ServeHTTP(recLogout, reqLogout)
	if recLogout.Code != http.StatusOK {
		t.Fatalf("logout got %d, want 200", recLogout.Code)
	}

	recAfter := httptest.NewRecorder()
	h.RequireAuth(http.HandlerFunc(h.Me)).ServeHTTP(recAfter, reqMe)
	if recAfter.Code != http.StatusUnauthorized {
		t.Fatalf("after logout got %d, want 401", recAfter.Code)
	}
}

func TestRegisterAndLoginErrorStatusMapping(t *testing.T) {
	tm := NewTokenManager("super-secret-jwt-key-12345", time.Hour)
	svc := &fakeAuthService{registerErr: ErrEmailTaken, loginErr: ErrTooManyAttempts}
	h := NewHandler(svc, tm)

	regBody, _ := json.Marshal(registerRequest{Name: "A", Email: "a@b.com", Password: "password123"})
	recReg := httptest.NewRecorder()
	h.Register(recReg, httptest.NewRequest(http.MethodPost, "/api/auth/register", bytes.NewReader(regBody)))
	if recReg.Code != http.StatusConflict {
		t.Fatalf("got %d, want 409", recReg.Code)
	}

	loginBody, _ := json.Marshal(loginRequest{Email: "a@b.com", Password: "wrong"})
	recLogin := httptest.NewRecorder()
	h.Login(recLogin, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody)))
	if recLogin.Code != http.StatusTooManyRequests {
		t.Fatalf("got %d, want 429", recLogin.Code)
	}
}

func TestRequireAdminMiddleware(t *testing.T) {
	tm := NewTokenManager("super-secret-jwt-key-12345", time.Hour)
	svc := &fakeAuthService{blacklisted: map[string]bool{}}
	h := NewHandler(svc, tm)

	protected := h.RequireAuth(h.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	userTok, _, _, _ := tm.Issue("u-1", "user")
	reqUser := httptest.NewRequest(http.MethodGet, "/api/admin/overview", nil)
	reqUser.Header.Set("Authorization", "Bearer "+userTok)
	recUser := httptest.NewRecorder()
	protected.ServeHTTP(recUser, reqUser)
	if recUser.Code != http.StatusForbidden {
		t.Fatalf("user role got %d, want 403", recUser.Code)
	}

	adminTok, _, _, _ := tm.Issue("a-1", "admin")
	reqAdmin := httptest.NewRequest(http.MethodGet, "/api/admin/overview", nil)
	reqAdmin.Header.Set("Authorization", "Bearer "+adminTok)
	recAdmin := httptest.NewRecorder()
	protected.ServeHTTP(recAdmin, reqAdmin)
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("admin role got %d, want 200", recAdmin.Code)
	}
}
