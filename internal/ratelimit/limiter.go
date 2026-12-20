package ratelimit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// Options configures a fixed-window Redis HTTP rate limiter middleware.
type Options struct {
	Prefix      string
	Limit       int64
	Window      time.Duration
	OpenAIError bool
	KeyByAuth   bool
}

// Middleware enforces per-client fixed-window request quotas using Redis.
// It fails open cleanly if Redis is nil or temporarily unreachable.
func Middleware(client *redis.Client, opts Options) func(http.Handler) http.Handler {
	if opts.Limit <= 0 {
		opts.Limit = 30
	}
	if opts.Window <= 0 {
		opts.Window = time.Minute
	}
	retrySeconds := int(opts.Window.Seconds())
	if retrySeconds < 1 {
		retrySeconds = 1
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if client == nil {
				next.ServeHTTP(w, r)
				return
			}

			keyID := requestSubjectKey(r, opts.KeyByAuth)
			redisKey := fmt.Sprintf("rl:%s:%s", opts.Prefix, keyID)

			count, err := client.Incr(r.Context(), redisKey).Result()
			if err == nil {
				if count == 1 {
					_ = client.Expire(r.Context(), redisKey, opts.Window).Err()
				}
				if count > opts.Limit {
					w.Header().Set("Retry-After", fmt.Sprintf("%d", retrySeconds))
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusTooManyRequests)
					if opts.OpenAIError {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"error": map[string]any{
								"message": "Terlalu banyak permintaan dalam waktu singkat. Coba lagi sebentar.",
								"type":    "rate_limit_error",
								"param":   nil,
								"code":    "rate_limit_exceeded",
							},
						})
					} else {
						_ = json.NewEncoder(w).Encode(map[string]string{
							"error": "terlalu banyak permintaan, silakan tunggu sebentar",
						})
					}
					return
				}
			}

			next.ServeHTTP(w, r)
		})
	}
}

func requestSubjectKey(r *http.Request, keyByAuth bool) string {
	if keyByAuth {
		rawAuth := strings.TrimSpace(r.Header.Get("Authorization"))
		if rawAuth == "" {
			rawAuth = strings.TrimSpace(r.Header.Get("X-Api-Key"))
		}
		if rawAuth != "" {
			sum := sha256.Sum256([]byte(rawAuth))
			return "auth:" + hex.EncodeToString(sum[:8])
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return "ip:" + host
	}
	return "ip:" + strings.TrimSpace(r.RemoteAddr)
}
