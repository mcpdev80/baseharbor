package devgateway

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGatewayVerificationUsesRecordedBindAndRealmPath(t *testing.T) {
	called := false
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/admin/dev/console/" {
			http.Error(w, "wrong realm landing", 500)
			return
		}
		called = true
		w.WriteHeader(200)
	}))
	listener, err := net.Listen("tcp4", "127.0.0.2:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = server.Listener.Close()
	server.Listener = listener
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	_, raw, _ := net.SplitHostPort(listener.Addr().String())
	port, _ := strconv.Atoi(raw)
	route := Route{Host: "example.com", LandingPath: "/admin/dev/console/"}
	if err := verifyRouteBound(context.Background(), roots, route, port, "127.0.0.2"); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("recorded LAN binding was not reached")
	}
}

func TestGatewayVerificationRejectsMisdirectedRequests(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMisdirectedRequest)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	_, raw, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatal(err)
	}
	err = verifyRoute(t.Context(), roots, Route{Host: "example.com"}, port)
	if err == nil || !strings.Contains(err.Error(), "HTTP 421") {
		t.Fatalf("misdirected request must fail route verification, got %v", err)
	}
}

func TestGatewayVerificationRetriesStalledAdminWithoutSkippingOtherRoutes(t *testing.T) {
	var admin, account, health atomic.Int32
	var persistentlyStalled atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/admin/dev/console/":
			if admin.Add(1) == 1 || persistentlyStalled.Load() {
				<-r.Context().Done()
				return
			}
		case "/realms/dev/account/":
			if account.Add(1) == 1 {
				<-r.Context().Done()
				return
			}
		case "/ready":
			health.Add(1)
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	const target = "gateway-verification-retry"
	files, err := FilesFor(target)
	if err != nil {
		t.Fatal(err)
	}
	port := server.Listener.Addr().(*net.TCPAddr).Port
	if err := saveState(files.State, state{HostPort: port, Routes: []Route{
		{Key: "identity/admin", Host: "example.com", PathPrefix: "/admin", LandingPath: "/admin/dev/console/"},
		{Key: "identity/login", Host: "example.com", PathPrefix: "/realms", LandingPath: "/realms/dev/account/"},
		{Key: "workload/ready", Host: "example.com", LandingPath: "/ready"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(files.CA), 0o700); err != nil {
		t.Fatal(err)
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(files.CA, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	err = Verify(ctx, target)
	if err != nil || admin.Load() < 2 || account.Load() < 2 || health.Load() != 1 {
		t.Fatalf("want retried admin and account routes and one successful workload probe, got admin=%d account=%d workload=%d: %v",
			admin.Load(), account.Load(), health.Load(), err)
	}
	persistentlyStalled.Store(true)
	health.Store(0)
	deadline, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	if err := Verify(deadline, target); !errors.Is(err, context.DeadlineExceeded) || health.Load() == 0 {
		t.Fatalf("want the persistent admin failure with the reachable workload still checked, got workload=%d: %v",
			health.Load(), err)
	}
}

func TestGatewayDirectIPVerificationFollowsOwnedRedirectPort(t *testing.T) {
	reached := false
	destination := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true; w.WriteHeader(200) }))
	defer destination.Close()
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/start" {
			http.Error(w, "wrong listener", 500)
			return
		}
		http.Redirect(w, r, destination.URL+"/finish", 302)
	}))
	defer source.Close()
	port := func(raw string) int { u, _ := url.Parse(raw); n, _ := strconv.Atoi(u.Port()); return n }
	roots := x509.NewCertPool()
	roots.AddCert(source.Certificate())
	roots.AddCert(destination.Certificate())
	route := Route{Owner: "shared/identity", ManagementKey: "identity", DirectIPPort: port(source.URL), LandingPath: "/start"}
	current := state{IPAccessAddress: "127.0.0.1", Routes: []Route{route, {Owner: route.Owner, DirectIPPort: port(destination.URL)}}}
	if err := verifyDirectIPRoute(context.Background(), roots, current, route); err != nil {
		t.Fatal(err)
	}
	if !reached {
		t.Fatal("redirect was incorrectly sent to the original port")
	}
}
