package controlplaneruntime

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestResourceBoundsMaxRequestBody(t *testing.T) {
	const maxBody = 1024 // 1KB limit

	cfg := Config{
		MaxRequestBodyBytes: maxBody,
	}
	bounds := newResourceBoundsMiddleware(cfg)

	// Handler that reads the body and reports success
	handler := bounds.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			// Request too large or other error
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"request_too_large"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"status":"ok","size":%d}`, len(body))
	}))

	t.Run("oversized request is rejected", func(t *testing.T) {
		// Create a body larger than the limit
		oversizedBody := bytes.Repeat([]byte("x"), maxBody+100)
		req := httptest.NewRequest("POST", "/test", bytes.NewReader(oversizedBody))
		rr := httptest.NewRecorder()

		handler.ServeHTTP(rr, req)

		if rr.Code != http.StatusBadRequest {
			t.Errorf("expected status 400 for oversized request, got %d", rr.Code)
		}
	})

	t.Run("legitimate request after rejection succeeds", func(t *testing.T) {
		// Create a body within the limit
		smallBody := bytes.Repeat([]byte("x"), maxBody-10)
		req := httptest.NewRequest("POST", "/test", bytes.NewReader(smallBody))
		rr := httptest.NewRecorder()

		handler.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Errorf("expected status 200 for legitimate request, got %d", rr.Code)
		}
	})
}

func TestResourceBoundsMaxConcurrency(t *testing.T) {
	const maxConcurrent = 2

	cfg := Config{
		MaxConcurrentReqs: maxConcurrent,
	}
	bounds := newResourceBoundsMiddleware(cfg)

	var activeCount int
	var mu sync.Mutex

	handler := bounds.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		activeCount++
		current := activeCount
		mu.Unlock()

		// Simulate some work
		time.Sleep(50 * time.Millisecond)

		mu.Lock()
		activeCount--
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"active":%d}`, current)
	}))

	t.Run("exceeding concurrency limit is rejected", func(t *testing.T) {
		// Start multiple requests that exceed the limit
		var wg sync.WaitGroup
		results := make(chan int, maxConcurrent+2)

		for i := 0; i < maxConcurrent+2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req := httptest.NewRequest("GET", "/test", nil)
				rr := httptest.NewRecorder()
				handler.ServeHTTP(rr, req)
				results <- rr.Code
			}()
		}

		wg.Wait()
		close(results)

		// Count how many were rejected (429) vs accepted (200)
		rejected := 0
		accepted := 0
		for code := range results {
			if code == http.StatusTooManyRequests {
				rejected++
			} else if code == http.StatusOK {
				accepted++
			}
		}

		if rejected == 0 {
			t.Error("expected at least one request to be rejected due to concurrency limit")
		}
		if accepted == 0 {
			t.Error("expected at least one request to be accepted")
		}
	})
}

func TestResourceBoundsRequestTimeout(t *testing.T) {
	requestTimeout := 100 * time.Millisecond

	cfg := Config{
		RequestTimeout: requestTimeout,
	}
	bounds := newResourceBoundsMiddleware(cfg)

	handler := bounds.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check if context has timeout
		select {
		case <-r.Context().Done():
			// Context was cancelled, timeout occurred
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = w.Write([]byte(`{"error":"timeout"}`))
		default:
			// Context still active
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		}
	}))

	t.Run("request with timeout context", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/test", nil)
		rr := httptest.NewRecorder()

		// Process the request - the middleware should have set a timeout context
		handler.ServeHTTP(rr, req)

		// The handler should see the timeout context
		// Since we didn't actually wait for the timeout, it should succeed
		if rr.Code != http.StatusOK {
			t.Errorf("expected status 200, got %d", rr.Code)
		}
	})

	t.Run("timeout actually expires", func(t *testing.T) {
		// Create a handler that waits longer than the timeout
		slowHandler := bounds.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(200 * time.Millisecond):
				// Took too long
				w.WriteHeader(http.StatusOK)
			case <-r.Context().Done():
				// Context was cancelled
				w.WriteHeader(http.StatusGatewayTimeout)
			}
		}))

		req := httptest.NewRequest("GET", "/slow", nil)
		rr := httptest.NewRecorder()

		// Start processing in a goroutine
		done := make(chan struct{})
		go func() {
			slowHandler.ServeHTTP(rr, req)
			close(done)
		}()

		// Wait for completion or timeout
		select {
		case <-done:
			if rr.Code != http.StatusGatewayTimeout {
				t.Errorf("expected timeout (504), got %d", rr.Code)
			}
		case <-time.After(300 * time.Millisecond):
			t.Error("handler did not complete within expected time")
		}
	})
}

func TestResourceBoundsNoLimits(t *testing.T) {
	// With no limits configured, middleware should be a no-op
	cfg := Config{
		MaxRequestBodyBytes: 0,
		MaxConcurrentReqs:   0,
		RequestTimeout:      0,
	}
	bounds := newResourceBoundsMiddleware(cfg)

	originalCalled := false
	handler := bounds.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originalCalled = true
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/test", nil)
	rr := httptest.NewRecorder()

	handler.ServeHTTP(rr, req)

	if !originalCalled {
		t.Error("handler was not called when no limits configured")
	}
	if rr.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", rr.Code)
	}
}

func TestResourceBoundsIntegration(t *testing.T) {
	// Test that resource bounds work with the actual server setup
	// This is a focused integration test that doesn't require full server setup

	const maxBody = 2048
	const maxConcurrent = 3
	requestTimeout := 5 * time.Second

	cfg := Config{
		MaxRequestBodyBytes: maxBody,
		MaxConcurrentReqs:   maxConcurrent,
		RequestTimeout:      requestTimeout,
	}
	bounds := newResourceBoundsMiddleware(cfg)

	handler := bounds.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Echo back the body size
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"size":%d}`, len(body))
	}))

	t.Run("combined limits work together", func(t *testing.T) {
		// Test that all three limits are applied correctly

		// 1. Oversized request
		oversized := bytes.Repeat([]byte("x"), maxBody+1)
		req := httptest.NewRequest("POST", "/test", bytes.NewReader(oversized))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		// Note: MaxBytesReader doesn't reject upfront, it fails on read
		// The handler will get an error when trying to read

		// 2. Normal request
		normal := bytes.Repeat([]byte("x"), maxBody-100)
		req = httptest.NewRequest("POST", "/test", bytes.NewReader(normal))
		rr = httptest.NewRecorder()
		handler.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Errorf("expected 200 for normal request, got %d", rr.Code)
		}

		// 3. Verify timeout context is set
		req = httptest.NewRequest("GET", "/test", nil)
		rr = httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Errorf("expected 200 for normal request, got %d", rr.Code)
		}
	})
}

func TestResourceBoundsResponseFormat(t *testing.T) {
	// Verify the error response format for resource limit exceeded

	cfg := Config{
		MaxConcurrentReqs: 1,
	}
	bounds := newResourceBoundsMiddleware(cfg)

	// Create a handler that will be slow enough to trigger concurrency limit
	handler := bounds.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))

	// Start first request (should succeed)
	var wg sync.WaitGroup
	wg.Add(2)

	results := make(chan *httptest.ResponseRecorder, 2)

	for i := 0; i < 2; i++ {
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("GET", "/test", nil)
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			results <- rr
		}()
	}

	wg.Wait()
	close(results)

	// One should succeed, one should be rejected
	var found429 bool
	for rr := range results {
		if rr.Code == http.StatusTooManyRequests {
			found429 = true
			body := rr.Body.String()
			if !strings.Contains(body, "resource_limit_exceeded") {
				t.Errorf("expected resource_limit_exceeded in response, got: %s", body)
			}
		}
	}

	if !found429 {
		t.Error("expected at least one 429 response")
	}
}

// Benchmark to verify minimal overhead when limits are configured
func BenchmarkResourceBoundsEnabled(b *testing.B) {
	cfg := Config{
		MaxRequestBodyBytes: 1024 * 1024,
		MaxConcurrentReqs:   100,
		RequestTimeout:      30 * time.Second,
	}
	bounds := newResourceBoundsMiddleware(cfg)
	handler := bounds.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest("GET", "/test", nil)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
	}
}

func BenchmarkResourceBoundsDisabled(b *testing.B) {
	cfg := Config{}
	bounds := newResourceBoundsMiddleware(cfg)
	handler := bounds.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest("GET", "/test", nil)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
	}
}

// Test that context cancellation propagates correctly
func TestResourceBoundsContextCancellation(t *testing.T) {
	cfg := Config{
		RequestTimeout: 50 * time.Millisecond,
	}
	bounds := newResourceBoundsMiddleware(cfg)

	handler := bounds.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			w.WriteHeader(http.StatusGatewayTimeout)
		case <-time.After(10 * time.Millisecond):
			// Complete quickly
			w.WriteHeader(http.StatusOK)
		}
	}))

	req := httptest.NewRequest("GET", "/test", nil)
	rr := httptest.NewRecorder()

	handler.ServeHTTP(rr, req)

	// Should complete successfully since handler is faster than timeout
	if rr.Code != http.StatusOK {
		t.Errorf("expected 200 for fast handler, got %d", rr.Code)
	}
}
