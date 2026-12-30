package middleware

import (
	"encoding/json"
	"math"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	chimw "github.com/go-chi/chi/v5/middleware"
)

type rateBucket struct {
	count   int
	resetAt time.Time
}

// RateLimiter implements a thread-safe fixed-window per-IP HTTP rate limiter with X-RateLimit-* headers.
type RateLimiter struct {
	limit   int
	window  time.Duration
	now     func() time.Time
	mu      sync.Mutex
	buckets map[string]*rateBucket
}

// NewRateLimiter creates a per-IP fixed-window limiter allowing up to limit requests per window.
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	if limit < 1 {
		limit = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	return &RateLimiter{
		limit:   limit,
		window:  window,
		now:     func() time.Time { return time.Now().UTC() },
		buckets: make(map[string]*rateBucket),
	}
}

// WithClock overrides the clock function for deterministic testing.
func (rl *RateLimiter) WithClock(now func() time.Time) *RateLimiter {
	if now != nil {
		rl.now = now
	}
	return rl
}

// Middleware returns a chi-compatible HTTP middleware enforcing the configured per-IP rate limit.
func (rl *RateLimiter) Middleware() func(http.Handler) http.Handler {
	return rl.middlewareWithKey(func(r *http.Request) string {
		return "ip:" + clientIP(r)
	})
}

// UserOrIPMiddleware enforces the configured rate limit keyed by authenticated user ID when present, falling back to IP.
func (rl *RateLimiter) UserOrIPMiddleware() func(http.Handler) http.Handler {
	return rl.middlewareWithKey(func(r *http.Request) string {
		if claims, ok := ClaimsFromContext(r.Context()); ok {
			return "user:" + claims.UserID.String()
		}
		return "ip:" + clientIP(r)
	})
}

func (rl *RateLimiter) middlewareWithKey(keyFn func(*http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := keyFn(r)
			allowed, remaining, resetAt := rl.allow(key)

			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(rl.limit))
			w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))

			if !allowed {
				retryAfter := int(math.Ceil(resetAt.Sub(rl.now()).Seconds()))
				if retryAfter < 1 {
					retryAfter = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{
						"code":    "rate_limit_exceeded",
						"message": "Rate limit exceeded. Try again later.",
					},
				})
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

func (rl *RateLimiter) allow(key string) (allowed bool, remaining int, resetAt time.Time) {
	now := rl.now()

	rl.mu.Lock()
	defer rl.mu.Unlock()

	if len(rl.buckets) > 2048 {
		for k, b := range rl.buckets {
			if !now.Before(b.resetAt) {
				delete(rl.buckets, k)
			}
		}
	}

	b, ok := rl.buckets[key]
	if !ok || !now.Before(b.resetAt) {
		b = &rateBucket{
			count:   0,
			resetAt: now.Add(rl.window),
		}
		rl.buckets[key] = b
	}

	if b.count >= rl.limit {
		return false, 0, b.resetAt
	}

	b.count++
	return true, rl.limit - b.count, b.resetAt
}

func clientIP(r *http.Request) string {
	if ip := chimw.GetClientIP(r.Context()); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}
