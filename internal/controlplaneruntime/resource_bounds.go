package controlplaneruntime

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"
)

// resourceBoundsMiddleware enforces explicit resource limits on control-plane
// requests. It wraps the security-protected handler to add request size limits,
// concurrency control, and per-request timeouts without modifying existing
// authentication or authorization logic.
type resourceBoundsMiddleware struct {
	maxBodyBytes   int64
	maxConcurrent  int
	requestTimeout time.Duration
	inFlight       atomic.Int64
}

// newResourceBoundsMiddleware creates a middleware that enforces resource limits.
// Limits are only applied when the corresponding config value is non-zero.
func newResourceBoundsMiddleware(cfg Config) *resourceBoundsMiddleware {
	return &resourceBoundsMiddleware{
		maxBodyBytes:   cfg.MaxRequestBodyBytes,
		maxConcurrent:  cfg.MaxConcurrentReqs,
		requestTimeout: cfg.RequestTimeout,
	}
}

// Wrap returns a handler that enforces resource bounds before delegating to next.
// The middleware is a no-op if no limits are configured.
// Health and readiness probes (/healthz, /readyz) are never subject to bounds
// to prevent orchestrator readiness flapping under load.
func (m *resourceBoundsMiddleware) Wrap(next http.Handler) http.Handler {
	// If no limits are configured, return the handler unchanged.
	if m.maxBodyBytes == 0 && m.maxConcurrent == 0 && m.requestTimeout == 0 {
		return next
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Health and readiness probes bypass all resource bounds.
		// This ensures orchestrators can always check server health
		// even under high load or resource exhaustion.
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}

		// Enforce concurrency limit if configured.
		if m.maxConcurrent > 0 {
			current := m.inFlight.Add(1)
			defer m.inFlight.Add(-1)

			if int(current) > m.maxConcurrent {
				writeResourceLimitExceeded(w, "too many concurrent requests")
				return
			}
		}

		// Enforce request body size limit if configured.
		// Note: This is in addition to any per-handler MaxBytesReader limits.
		// The handler-specific limits remain authoritative for their endpoints.
		if m.maxBodyBytes > 0 && r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, m.maxBodyBytes)
		}

		// Enforce per-request timeout if configured.
		// Note: This is in addition to server-level ReadTimeout/WriteTimeout.
		if m.requestTimeout > 0 {
			var cancel func()
			ctx := r.Context()
			ctx, cancel = context.WithTimeout(ctx, m.requestTimeout)
			defer cancel()
			r = r.WithContext(ctx)
		}

		next.ServeHTTP(w, r)
	})
}

// writeResourceLimitExceeded writes a 429 Too Many Requests response.
func writeResourceLimitExceeded(w http.ResponseWriter, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"error":"resource_limit_exceeded","message":"` + reason + `"}` + "\n"))
}
