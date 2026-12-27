package identityprovider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeycloakAdminLoginRecoversFromDatabaseReloadErrors(t *testing.T) {
	for _, status := range []int{500, 502, 503, 504} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			attempts := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Write([]byte(`{}`))
					return
				}
				attempts++
				if attempts == 1 {
					w.WriteHeader(status)
					w.Write([]byte(`{"error":"unknown_error"}`))
					return
				}
				w.Write([]byte(`{"access_token":"ready"}`))
			}))
			defer server.Close()
			driver := &KeycloakDriver{instance: KeycloakInstance{
				EndpointBaseURL: "https://identity.invalid",
				AdminBaseURL:    server.URL,
				AdminHTTPClient: server.Client(),
			}}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			admin, err := driver.adminClient(ctx)
			if err != nil || admin.token != "ready" || attempts != 2 {
				t.Fatalf("admin=%v err=%v attempts=%d", admin, err, attempts)
			}
		})
	}
}

func TestKeycloakAdminLoginRetriesOnlyItsOwnAttemptTimeout(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deadline time.Duration
		want     int32
	}{
		{name: "attempt timeout", deadline: 9 * time.Second, want: 2},
		{name: "caller timeout", deadline: time.Second, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			finished := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Write([]byte(`{}`))
					return
				}
				if attempts.Add(1) == 1 {
					select {
					case <-r.Context().Done():
					case <-finished:
					}
					return
				}
				w.Write([]byte(`{"access_token":"ready"}`))
			}))
			t.Cleanup(server.Close)
			t.Cleanup(func() { close(finished) })
			driver := &KeycloakDriver{instance: KeycloakInstance{AdminBaseURL: server.URL, AdminHTTPClient: server.Client()}}
			ctx, cancel := context.WithTimeout(t.Context(), tc.deadline)
			defer cancel()
			admin, err := driver.adminClient(ctx)
			if tc.want == 1 {
				if !errors.Is(err, context.DeadlineExceeded) || admin != nil {
					t.Fatalf("expected caller deadline, got %v", err)
				}
			} else if err != nil || admin == nil || admin.token != "ready" {
				t.Fatalf("admin login did not recover from the timed-out attempt: %v", err)
			}
			if got := attempts.Load(); got != tc.want {
				t.Fatalf("token calls = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestKeycloakAdminLoginDoesNotRetryRejectedCredentials(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{}`))
			return
		}
		attempts++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	driver := &KeycloakDriver{instance: KeycloakInstance{AdminBaseURL: server.URL, AdminHTTPClient: server.Client()}}
	_, err := driver.adminClient(context.Background())
	var loginErr *keycloakAdminLoginError
	if !errors.As(err, &loginErr) || loginErr.Status != http.StatusUnauthorized || attempts != 1 {
		t.Fatalf("err=%v attempts=%d", err, attempts)
	}
}
