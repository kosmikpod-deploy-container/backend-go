package health

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// Checker probes a dependency and returns nil when healthy.
type Checker func(ctx context.Context) error

// Handler serves /health diagnostics for core dependencies.
type Handler struct {
	checkPostgres Checker
	checkRedis    Checker
	checkDocker   Checker
}

// NewHandler constructs a health Handler with dependency probes.
func NewHandler(checkPostgres, checkRedis, checkDocker Checker) *Handler {
	return &Handler{
		checkPostgres: checkPostgres,
		checkRedis:    checkRedis,
		checkDocker:   checkDocker,
	}
}

type response struct {
	Status   string            `json:"status"`
	Services map[string]string `json:"services"`
}

// ServeHTTP handles GET /health requests.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	services := map[string]string{
		"postgres": probe(ctx, h.checkPostgres),
		"redis":    probe(ctx, h.checkRedis),
		"docker":   probe(ctx, h.checkDocker),
	}

	overall := "ok"
	statusCode := http.StatusOK
	if services["postgres"] != "up" || services["redis"] != "up" {
		overall = "degraded"
		statusCode = http.StatusServiceUnavailable
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(response{
		Status:   overall,
		Services: services,
	})
}

func probe(ctx context.Context, fn Checker) string {
	if fn == nil {
		return "unconfigured"
	}
	if err := fn(ctx); err != nil {
		return "down"
	}
	return "up"
}
