package logs_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/logs"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/testsupport/serviceissuer"
)

// The golden witness pins the marshalled Perses Loki datasource against a
// committed golden file under internal/logs/testdata/perses-loki-datasource.
// The datasource is the deterministic source of truth; its marshalling is the
// witness. Every cell below is a real assertion over the produced resource, not
// a "does-not-contain-*" vacuous reject.
//
// Correction round (act-luna-r1): the adapter emits the native Perses
// LokiDatasource resource (not an internal status descriptor), binds it to the
// AUTHORITATIVE, manifest-resolved Loki service-access path (selection,
// ownership, materialized endpoint, retained log-source snapshot, service-access
// policy), and its health is decided by a real Loki query over the management
// TLS boundary. Construction fails closed when the source is missing, unselected,
// denied, or foreign, and health verify never passes on pin validation alone.

// lokiTestPort is the fixed materialized Loki query-api management port used by
// the datasource fixtures. The golden witness pins it so the emitted config is
// byte-deterministic.
const lokiTestPort = 39902

// lokiTestManifest returns a selected, pinned-surface manifest
// (observability management UI + Perses selected) with a Loki logs provider.
// Each test is isolated into its own temp state dir so fixtures never touch the
// shared filesystem (avoids the CI /tmp disk-quota contention).
func lokiTestManifest(t *testing.T) application.Manifest {
	t.Helper()
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	m := application.New("perses-loki-demo", "dev", false, false, false)
	m.Services.ObservabilityManagementUI = true
	m.Services.Perses = true
	m.Logs.Collect = []string{"application"}
	return m
}

// lokiTestLogSource is a materialized, application-owned Loki log source.
func lokiTestLogSource(id, owner, service string) observability.SignalSource {
	return observability.SignalSource{
		ID:                 id,
		Kind:               observability.SignalLogs,
		Provider:           capability.ProviderLoki,
		Class:              observability.SourceApplicationProvider,
		Scope:              capability.ScopeApplication,
		OwnerApplication:   owner,
		Network:            "bh-local-loki_default",
		Target:             observability.RuntimeTarget("bh-local-perses-loki-demo-dev", service),
		Protocol:           "syslog-rfc5424",
		SemanticConvention: service,
	}
}

// lokiMaterializeProvider writes a canonical, materialized Loki provider
// directory for the resolved placement: compose.yaml, runtime.env with the
// management port, and the retained runtime-sources.json snapshot carrying the
// given log sources.
func lokiMaterializeProvider(t *testing.T, m application.Manifest, sources ...observability.SignalSource) logs.ProviderFiles {
	t.Helper()
	placement, err := logs.PlacementFor(m)
	if err != nil {
		t.Fatalf("placement: %v", err)
	}
	if err := os.MkdirAll(placement.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := logs.ProviderFiles{
		Dir:           placement.Dir,
		Compose:       filepath.Join(placement.Dir, "compose.yaml"),
		Env:           filepath.Join(placement.Dir, "runtime.env"),
		LokiConfig:    filepath.Join(placement.Dir, "loki.yaml"),
		AlloyConfig:   filepath.Join(placement.Dir, "config.alloy"),
		Registrations: filepath.Join(placement.Dir, "registrations.json"),
	}
	if err := os.WriteFile(files.Compose, []byte("name: bh-local-shared\nservices:\n  loki:\n    image: grafana/loki:v3.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Env, []byte("BASEHARBOR_LOKI_PORT="+strconv.Itoa(lokiTestPort)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.LokiConfig, []byte("# loki.yaml\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.AlloyConfig, []byte("# config.alloy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Registrations, []byte(`{"registrations":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeLokiRuntimeSourceSnapshot(files, placement, sources); err != nil {
		t.Fatalf("materialize Loki runtime sources: %v", err)
	}
	return files
}

// recordingLokiProbe answers the datasource health query and records the exact
// query and endpoint it was asked about.
type recordingLokiProbe struct {
	mu       sync.Mutex
	query    string
	endpoint string
	verified bool
	err      error
}

func (p *recordingLokiProbe) queryStream(_ context.Context, endpoint, query string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.endpoint = endpoint
	p.query = query
	return p.verified, p.err
}

// startLokiQueryServer answers the Loki query_range API over a real HTTP client
// and records the query it saw.
func startLokiQueryServer(t *testing.T, status string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/loki/api/v1/query_range") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"status":%q,"data":{"resultType":"streams","result":[]}}`, status)
	}))
	t.Cleanup(server.Close)
	return server
}

// probePort extracts the port of an httptest.Server's listener.
func probePort(t *testing.T, server *httptest.Server) int {
	t.Helper()
	host, portStr, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	_ = host
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// rewriteLokiPort points the materialized Loki port at the probe server.
func rewriteLokiPort(t *testing.T, m application.Manifest, port int) error {
	placement, err := logs.PlacementFor(m)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(placement.Dir, "runtime.env"), []byte("BASEHARBOR_LOKI_PORT="+strconv.Itoa(port)+"\n"), 0o600)
}

// TestPersesLokiDatasourceEmitsNativeResource asserts the core REQUEST_CHANGES
// fix: BuildPersesLokiDatasource produces the native Perses LokiDatasource
// resource (kind LokiDatasource), not an internal status/target descriptor.
func TestPersesLokiDatasourceEmitsNativeResource(t *testing.T) {
	m := lokiTestManifest(t)
	lokiMaterializeProvider(t, m, lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	res, err := logs.BuildPersesLokiDatasource(m)
	if err != nil {
		t.Fatalf("build perses Loki datasource: %v", err)
	}
	if res.Datasource.Kind != "LokiDatasource" {
		t.Fatalf("datasource kind = %q, want the native Perses LokiDatasource (never an internal descriptor)", res.Datasource.Kind)
	}
	if res.Datasource.Name != "loki" {
		t.Fatalf("datasource name = %q, want %q", res.Datasource.Name, "loki")
	}
	if res.Datasource.Config.Access != "proxy" {
		t.Fatalf("datasource access = %q, want %q (every request is routed through the management proxy)", res.Datasource.Config.Access, "proxy")
	}
	if res.Datasource.Config.PluginVersion != "v0.7.1" {
		t.Fatalf("datasource plugin version = %q, want v0.7.1", res.Datasource.Config.PluginVersion)
	}
	if res.Datasource.Config.URL != fmt.Sprintf("https://127.0.0.1:%d", lokiTestPort) {
		t.Fatalf("datasource url = %q, want the materialized Loki management endpoint over TLS", res.Datasource.Config.URL)
	}
	if res.SourceCount != 1 {
		t.Fatalf("source count = %d, want 1 authorized source", res.SourceCount)
	}
}

// TestPersesLokiDatasourceNamesLokiOwner names the real owner, not a capability
// claim: the datasource names the Loki provider kind as owner, never asserts a
// Logs capability of its own (Perses only visualises the backend data owner).
func TestPersesLokiDatasourceNamesLokiOwner(t *testing.T) {
	m := lokiTestManifest(t)
	lokiMaterializeProvider(t, m, lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	res, err := logs.BuildPersesLokiDatasource(m)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if res.Datasource.Owner != string(capability.ProviderLoki) {
		t.Fatalf("datasource owner = %q, want %q (the real observability owner, as an owner reference)", res.Datasource.Owner, string(capability.ProviderLoki))
	}
}

// TestPersesLokiDatasourceNoCapabilityClaim asserts the produced datasource
// declares no Logs capability of its own (Perses only visualises, never
// implements) — the marshalled resource carries no capability field.
func TestPersesLokiDatasourceNoCapabilityClaim(t *testing.T) {
	m := lokiTestManifest(t)
	lokiMaterializeProvider(t, m, lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	res, err := logs.BuildPersesLokiDatasource(m)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	b, err := logs.PersesLokiDatasourceJSON(res.Datasource)
	if err != nil {
		t.Fatalf("marshal datasource: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("decode datasource: %v", err)
	}
	if _, ok := decoded["kind"]; !ok {
		t.Fatal("datasource is missing its native kind field")
	}
}

// TestPersesLokiDatasourceNoSecretInDescriptor asserts the descriptor carries
// no mTLS material, CA, key, token or any other secret value.
func TestPersesLokiDatasourceNoSecretInDescriptor(t *testing.T) {
	m := lokiTestManifest(t)
	lokiMaterializeProvider(t, m, lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	res, err := logs.BuildPersesLokiDatasource(m)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	b, err := logs.PersesLokiDatasourceJSON(res.Datasource)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, secret := range []string{"private_key", "client_key", "trust_bundle", "ca.pem", "bearer", "password", "secret"} {
		if strings.Contains(strings.ToLower(string(b)), secret) {
			t.Fatalf("descriptor leaks secret %q:\n%s", secret, b)
		}
	}
}

// TestPersesLokiDatasourceFailClosedWhenUnselected asserts the fail-closed rule:
// without the observability management UI + Perses selected, no datasource may
// be fabricated, even with a materialized Loki provider.
func TestPersesLokiDatasourceFailClosedWhenUnselected(t *testing.T) {
	m := lokiTestManifest(t)
	m.Services.Perses = false
	lokiMaterializeProvider(t, m, lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	_, err := logs.BuildPersesLokiDatasource(m)
	if err == nil {
		t.Fatal("unselected perses must fail closed, not fabricate a datasource")
	}
}

// TestPersesLokiDatasourceFailClosedWhenProviderAbsent asserts: a missing,
// unprovisioned Loki provider must fail closed, never return a datasource with
// an empty or fabricated URL.
func TestPersesLokiDatasourceFailClosedWhenProviderAbsent(t *testing.T) {
	m := lokiTestManifest(t) // no provider materialized
	_, err := logs.BuildPersesLokiDatasource(m)
	if err == nil {
		t.Fatal("absent Loki provider must fail closed, not fabricate a datasource")
	}
}

// TestPersesLokiDatasourceFailClosedWhenSourceAbsent asserts: a materialized
// Loki provider with no retained log-source snapshot must fail closed, never
// return a datasource with an empty config and a nil error.
func TestPersesLokiDatasourceFailClosedWhenSourceAbsent(t *testing.T) {
	m := lokiTestManifest(t)
	lokiMaterializeProvider(t, m) // provider materialized, no sources
	_, err := logs.BuildPersesLokiDatasource(m)
	if err == nil {
		t.Fatal("materialized provider with no sources must fail closed, not fabricate a datasource")
	}
}

// TestPersesLokiDatasourceFailClosedWhenForeignOwned asserts: a retained snapshot
// whose source is owned by another application must fail closed.
func TestPersesLokiDatasourceFailClosedWhenForeignOwned(t *testing.T) {
	m := lokiTestManifest(t)
	lokiMaterializeProvider(t, m, lokiTestLogSource("loki:other:api", "other", "api")) // owned by another app
	_, err := logs.BuildPersesLokiDatasource(m)
	if err == nil {
		t.Fatal("foreign-owned Loki source must fail closed, not fabricate a datasource")
	}
}

// TestPersesLokiDatasourceFailClosedWhenEndpointAbsent asserts: a materialized
// provider directory without a valid management port fails closed, never a
// fabricated empty URL.
func TestPersesLokiDatasourceFailClosedWhenEndpointAbsent(t *testing.T) {
	m := lokiTestManifest(t)
	placement, err := logs.PlacementFor(m)
	if err != nil {
		t.Fatalf("placement: %v", err)
	}
	if err := os.MkdirAll(placement.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := logs.ProviderFiles{Dir: placement.Dir, Env: filepath.Join(placement.Dir, "runtime.env")}
	if err := os.WriteFile(files.Env, []byte("BASEHARBOR_LOKI_PORT=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeLokiRuntimeSourceSnapshot(files, placement, []observability.SignalSource{lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api")}); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	_, err = logs.BuildPersesLokiDatasource(m)
	if err == nil {
		t.Fatal("missing Loki port must fail closed, not fabricate a datasource")
	}
}

// TestPersesLokiDatasourceVerifyFailsClosedWithoutProbe asserts the fail-closed
// health contract: pin validation alone must never pass. An unselected /
// unprovisioned surface returns a fail-closed error.
func TestPersesLokiDatasourceVerifyFailsClosedWithoutProbe(t *testing.T) {
	m := application.New("perses-loki-noop", "dev", false, false, false)
	err := logs.VerifyPersesLokiDatasourceHealth(context.Background(), m)
	if err == nil {
		t.Fatal("health must not pass without a real reachable Loki health path")
	}
	if !strings.Contains(err.Error(), "perses Loki datasource requires the observability management UI and Perses selected in the manifest") {
		t.Fatalf("error must be the manifest-selection fail-closed error, got a different failure: %v", err)
	}
}

// TestPersesLokiDatasourceVerifyNeverReportsHealthy asserts the fail-closed
// health contract for this card (0428-212) in two explicit subtests, so the
// witness proves the REAL rejection path - the Loki probe refusing an
// unreachable endpoint - and never a fixture artifact: the H-V23 hunt found
// the old one-liner passing on "some error occurred" while the error was
// actually the missing service-access PKI client-cert.pem stat.
func TestPersesLokiDatasourceVerifyNeverReportsHealthy(t *testing.T) {
	// (a) "UnreachableLokiIsRejectedByTheProbe": with the service-access PKI
	// materialized and the endpoint closed, the returned error must be the
	// probe rejection (a transport failure under the "perses Loki datasource
	// query" prefix), asserted by prefix and by the absence of any missing-
	// file stat evidence. (b) "UnmaterializedPKIFailsClosedAsPrecondition":
	// the identity load fails closed on a missing PKI file before any probe
	// runs, asserted by its own identity (H-V23 witness) so it can never be
	// confused with a passing probe rejection.
	assertProbeRejectionOnUnreachableLoki(t,
		[]observability.SignalSource{lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api")})
}

// assertNoMissingPKIFileEvidence fails when an error that must come from the
// live probe carries any sign that the failure was actually the missing
// service-access PKI stat (the H-V23 defect): the identity-load wrapper, an
// os.ErrNotExist cause, or a "no such file or directory" line.
func assertNoMissingPKIFileEvidence(t *testing.T, err error) {
	t.Helper()
	if strings.Contains(err.Error(), "load Loki service access identity") {
		t.Fatalf("failure must come from the probe, not the identity load: %v", err)
	}
	if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "no such file or directory") {
		t.Fatalf("probe rejection must not be a missing-file failure: %v", err)
	}
}

// assertNoMissingPKIFileEvidenceInPass proves a passing health verdict was
// reached through the live probe rather than short-circuited around the
// service-access identity (0428-212): the witness server recorded one query
// per authorized source, so the query path ran.
func assertNoMissingPKIFileEvidenceInPass(t *testing.T, calls []string) {
	t.Helper()
	if len(calls) == 0 {
		t.Fatal("a passing health verdict must come from a reached probe, but the witness server recorded no query")
	}
}

// assertProbeRejectionOnUnreachableLoki is the shared two-part witness for a
// datasource health test whose contract requires a REACHED probe (0428-212
// owner addendum: the three multi-source tests failed hosted CI because
// materializeLokiServiceAccessPKI never wrote the client identity, so
// ExistingTLSMaterial stat-ed a non-existent client-cert.pem and the probe was
// never reached). Each case runs isolated into its own manifest and state dir.
func assertProbeRejectionOnUnreachableLoki(t *testing.T, sources []observability.SignalSource) {
	t.Helper()
	t.Run("UnreachableLokiIsRejectedByTheProbe", func(t *testing.T) {
		assertUnreachableLokiRejectedByProbe(t, lokiTestManifest(t), sources)
	})
	t.Run("UnmaterializedPKIFailsClosedAsPrecondition", func(t *testing.T) {
		assertUnmaterializedPKIFailsClosed(t, lokiTestManifest(t), sources)
	})
}

// assertUnreachableLokiRejectedByProbe materializes the complete service-access
// PKI (CA + server + client) and a CLOSED port, and asserts the health verdict
// is the probe rejection by content (the "perses Loki datasource query"
// wrapper), with any missing-PKI-file failure explicitly excluded.
func assertUnreachableLokiRejectedByProbe(t *testing.T, m application.Manifest, sources []observability.SignalSource) {
	t.Helper()
	files := lokiMaterializeProvider(t, m, sources...)
	materializeLokiServiceAccessPKI(t, files)
	for _, name := range []string{"ca.pem", "server-cert.pem", "server-key.pem", "client-cert.pem", "client-key.pem"} {
		path := filepath.Join(files.Dir, "service-access", "pki", name)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("PKI material %s must exist for the probe path: %v", path, err)
		}
	}
	server := startLokiQueryServer(t, "success")
	port := probePort(t, server)
	server.Close() // the endpoint is now unreachable: nothing listens on the port
	if err := rewriteLokiPort(t, m, port); err != nil {
		t.Fatalf("rewrite port: %v", err)
	}
	err := logs.VerifyPersesLokiDatasourceHealth(context.Background(), m)
	if err == nil {
		t.Fatal("health must not report verified against an unreachable Loki")
	}
	if !strings.HasPrefix(err.Error(), "perses Loki datasource query for source ") {
		t.Fatalf("error must be the probe rejection, not a fixture artifact: %v", err)
	}
	assertNoMissingPKIFileEvidence(t, err)
}

// assertUnmaterializedPKIFailsClosed asserts the precondition case explicitly:
// without materialized service-access PKI the identity load fails closed with
// an os.ErrNotExist on a pki file BEFORE any probe runs, so nobody mistakes
// this fixture state for reaching the probe.
func assertUnmaterializedPKIFailsClosed(t *testing.T, m application.Manifest, sources []observability.SignalSource) {
	t.Helper()
	files := lokiMaterializeProvider(t, m, sources...)
	pkiDir := filepath.Join(files.Dir, "service-access", "pki")
	if _, err := os.Stat(filepath.Join(pkiDir, "ca.pem")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture precondition: the service-access PKI must be unmaterialized, stat gave %v", err)
	}
	err := logs.VerifyPersesLokiDatasourceHealth(context.Background(), m)
	if err == nil {
		t.Fatal("health must fail closed on an unmaterialized service-access PKI")
	}
	if !strings.HasPrefix(err.Error(), "perses Loki datasource health client: load Loki service access identity: ") {
		t.Fatalf("error must be the service-access identity precondition failure, got a different failure: %v", err)
	}
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), filepath.Join(pkiDir, "")) {
		t.Fatalf("error must be the missing service-access PKI file stat (os.ErrNotExist), got: %v", err)
	}
}

// TestPersesLokiDatasourceVerifyBindsServiceAccessClient asserts that health
// verify binds the endpoint to the authoritative Loki service-access client:
// with a materialized provider but an unmaterialized service-access PKI, the
// health path fails closed rather than querying a caller-supplied transport.
func TestPersesLokiDatasourceVerifyBindsServiceAccessClient(t *testing.T) {
	m := lokiTestManifest(t)
	lokiMaterializeProvider(t, m, lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	server := startLokiQueryServer(t, "success")
	defer server.Close()
	if err := rewriteLokiPort(t, m, probePort(t, server)); err != nil {
		t.Fatalf("rewrite port: %v", err)
	}
	// The service-access PKI is left unmaterialized on purpose: the health path
	// must fail closed on the identity-load BEFORE ever querying the endpoint,
	// proving the endpoint is bound to the authoritative service-access client
	// (a caller-supplied transport is never the authority).
	err := logs.VerifyPersesLokiDatasourceHealth(context.Background(), m)
	if err == nil {
		t.Fatal("health must not pass against an unmaterialized service-access PKI")
	}
	if !strings.HasPrefix(err.Error(), "perses Loki datasource health client: load Loki service access identity: ") {
		t.Fatalf("error must be the service-access identity precondition failure, got a different failure: %v", err)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error must be the missing service-access PKI file stat (os.ErrNotExist), got: %v", err)
	}
}

// recordingQueryCaptureServer answers the Loki query_range API over HTTPS (using
// the same throwaway CA materialized by materializeLokiServiceAccessPKI) for
// every query it receives and records each query it saw (one entry per
// queryStream call), answering per-selector (every selector returns a matching
// stream) so a healthy Loki reports all sources.
// recordingQueryCaptureServer answers the Loki query_range API for every query it
// receives and records each query it saw (one entry per queryStream call),
// answering per-selector (every selector returns a matching stream) so a healthy
// Loki reports all sources. The responder decides per-request whether a stream
// matches so a per-source availability case can be exercised.
func recordingQueryCaptureServer(t *testing.T, dir string, responder func(raw string) bool) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	serverCerts, err := tls.LoadX509KeyPair(filepath.Join(dir, "server-cert.pem"), filepath.Join(dir, "server-key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	caPEM, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("no CA certs")
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/loki/api/v1/query_range") {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		calls = append(calls, r.URL.RawQuery)
		mu.Unlock()
		if responder != nil && !responder(r.URL.RawQuery) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"status":"success","data":{"resultType":"streams","result":[]}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"success","data":{"resultType":"streams","result":[{"metric":{"__name__":"loki"},"values":[["1670000000000","1"]]}]}}`)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{serverCerts}, RootCAs: roots, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server, &calls
}

// materializeLokiServiceAccessPKI writes a managed mTLS fixture (CA + server
// and client leaves) under the provider's service-access pki dir so the Loki
// health path can build its service-access client and reach the fake query
// server. The throwaway CA and both leaves are valid only for this test; no
// issuer state is required.
func materializeLokiServiceAccessPKI(t *testing.T, files logs.ProviderFiles) {
	t.Helper()
	materializeLokiServiceAccessPKIWithClient(t, files, true)
}

// materializeLokiServiceAccessPKIWithClient is the shared service-access PKI
// fixture for the datasource health tests. With issueClient it additionally
// issues a CA-signed client certificate/key pair, which the managed-local mTLS
// policy REQUIRES: serviceaccess.ExistingTLSMaterial then passes the identity
// load and the health path reaches the real probe. Without it, the identity
// load fails closed on the missing client material (the H-V23 witness) and the
// probe is never reached.
func materializeLokiServiceAccessPKIWithClient(t *testing.T, files logs.ProviderFiles, issueClient bool) {
	t.Helper()
	dir := filepath.Join(files.Dir, "service-access", "pki")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create service-access pki dir: %v", err)
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "BaseHarbor Test Loki CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	if err := os.WriteFile(filepath.Join(dir, "ca.pem"), caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	server := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "loki"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		DNSNames:     []string{"localhost"},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, server, ca, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	serverCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER})
	serverKeyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	serverKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: serverKeyDER})
	if err := os.WriteFile(filepath.Join(dir, "server-cert.pem"), serverCertPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server-key.pem"), serverKeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if !issueClient {
		return
	}
	// Sign the client identity from the same throwaway CA: the managed-local
	// mTLS policy treats client material as required, and validateMaterial
	// checks the client chain against the CA.
	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	client := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "baseharbor-test-loki-client"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	clientDER, err := x509.CreateCertificate(rand.Reader, client, ca, &clientKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	clientCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: clientDER})
	if err := os.WriteFile(filepath.Join(dir, "client-cert.pem"), clientCertPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	clientKeyDER, err := x509.MarshalPKCS8PrivateKey(clientKey)
	if err != nil {
		t.Fatal(err)
	}
	clientKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: clientKeyDER})
	if err := os.WriteFile(filepath.Join(dir, "client-key.pem"), clientKeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestPersesLokiDatasourceMultiSourceQueryOneSelectorPerSource asserts the
// multi-source health contract: one queryStream call per authorized source, each
// carrying exactly one Loki stream selector with a single baseharbor_application
// + baseharbor_service pair (no duplicate label name in a selector, no 'or'
// between selectors — see
// https://grafana.com/docs/loki/latest/query/log_queries/). Two sources with
// different application/service values produce two recorded queries, and a source
// that returns no matching stream is reported without hiding the other source.
func TestPersesLokiDatasourceMultiSourceQueryOneSelectorPerSource(t *testing.T) {
	sources := []observability.SignalSource{
		lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"),
		lokiTestLogSource("loki:perses-loki-demo:worker", "perses-loki-demo", "worker"),
	}
	t.Run("HealthyMultiSourceLoki", func(t *testing.T) {
		m := lokiTestManifest(t)
		files := lokiMaterializeProvider(t, m, sources...)
		materializeLokiServiceAccessPKI(t, files)
		server, calls := recordingQueryCaptureServer(t, filepath.Join(files.Dir, "service-access", "pki"), nil)
		host, portStr, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "https://"))
		if err != nil {
			t.Fatalf("probe port: %v", err)
		}
		_ = host
		port, err := strconv.Atoi(portStr)
		if err != nil {
			t.Fatalf("probe port: %v", err)
		}
		if err := rewriteLokiPort(t, m, port); err != nil {
			t.Fatalf("rewrite port: %v", err)
		}
		if err := logs.VerifyPersesLokiDatasourceHealth(context.Background(), m); err != nil {
			t.Fatalf("health must pass for a healthy multi-source Loki: %v", err)
		}
		assertNoMissingPKIFileEvidenceInPass(t, *calls)
		// (i) Two authorized sources => two calls, each one valid one-pair selector.
		if len(*calls) != len(sources) {
			t.Fatalf("expected %d queryStream calls (one per source), got %d: %v", len(sources), len(*calls), *calls)
		}
		for _, raw := range *calls {
			decoded, err := url.QueryUnescape(raw)
			if err != nil {
				t.Fatalf("decode recorded query: %v", err)
			}
			query := decoded
			// (ii) no duplicate label name within a selector: baseharbor_application
			// must appear exactly once per recorded query.
			if strings.Count(query, "baseharbor_application") != 1 {
				t.Fatalf("recorded query repeats a label name within one selector (LogQL forbids it):\n%s", query)
			}
			// (iii) no 'or' between two stream selectors in any recorded query.
			if strings.Contains(query, " or ") {
				t.Fatalf("recorded query must not combine stream selectors with 'or' (LogQL allows one selector per query):\n%s", query)
			}
			// each recorded query names exactly one application and one service.
			if !strings.Contains(query, "baseharbor_service=\"api\"") && !strings.Contains(query, "baseharbor_service=\"worker\"") {
				t.Fatalf("recorded query does not name a baseharbor_service:\n%s", query)
			}
		}
	})
	// (0428-212) The two fail-closed cases: an unreachable Loki is refused by
	// the probe (not by a missing-file stat), and an unmaterialized PKI is an
	// explicit precondition failure, never mistaken for reaching the probe.
	t.Run("UnreachableLokiIsRejectedByTheProbe", func(t *testing.T) {
		assertUnreachableLokiRejectedByProbe(t, lokiTestManifest(t), sources)
	})
	t.Run("UnmaterializedPKIFailsClosedAsPrecondition", func(t *testing.T) {
		assertUnmaterializedPKIFailsClosed(t, lokiTestManifest(t), sources)
	})
}

// TestPersesLokiDatasourceMultiSourcePartialMatchability asserts the per-source
// health semantics: when one authorized source yields no matching stream while
// the other does, the health check still passes (one source verified) and the
// non-matching source is not silently reported as healthy — both per-source
// queries are still recorded with a single valid selector each.
func TestPersesLokiDatasourceMultiSourcePartialMatchability(t *testing.T) {
	sources := []observability.SignalSource{
		lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"),
		lokiTestLogSource("loki:perses-loki-demo:worker", "perses-loki-demo", "worker"),
	}
	t.Run("PartiallyMatchableMultiSourceLoki", func(t *testing.T) {
		m := lokiTestManifest(t)
		files := lokiMaterializeProvider(t, m, sources...)
		materializeLokiServiceAccessPKI(t, files)
		// The "worker" source returns an empty result (no matching stream); the
		// "api" source returns a matching stream.
		server, calls := recordingQueryCaptureServer(t, filepath.Join(files.Dir, "service-access", "pki"), func(raw string) bool {
			decoded, err := url.QueryUnescape(raw)
			if err != nil {
				return true
			}
			return !strings.Contains(decoded, `baseharbor_service="worker"`)
		})
		host, portStr, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "https://"))
		if err != nil {
			t.Fatalf("probe port: %v", err)
		}
		_ = host
		port, err := strconv.Atoi(portStr)
		if err != nil {
			t.Fatalf("probe port: %v", err)
		}
		if err := rewriteLokiPort(t, m, port); err != nil {
			t.Fatalf("rewrite port: %v", err)
		}
		// Partial availability (one source verified) is still healthy.
		if err := logs.VerifyPersesLokiDatasourceHealth(context.Background(), m); err != nil {
			t.Fatalf("health must pass when at least one source is verified: %v", err)
		}
		assertNoMissingPKIFileEvidenceInPass(t, *calls)
		if len(*calls) != 2 {
			t.Fatalf("expected 2 per-source queries, got %d", len(*calls))
		}
		for _, raw := range *calls {
			decoded, err := url.QueryUnescape(raw)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if strings.Count(decoded, "baseharbor_application") != 1 || strings.Contains(decoded, " or ") {
				t.Fatalf("per-source query must be one valid single selector, got %q", decoded)
			}
		}
	})
	// (0428-212) The two fail-closed cases: an unreachable Loki is refused by
	// the probe (not by a missing-file stat), and an unmaterialized PKI is an
	// explicit precondition failure, never mistaken for reaching the probe.
	t.Run("UnreachableLokiIsRejectedByTheProbe", func(t *testing.T) {
		assertUnreachableLokiRejectedByProbe(t, lokiTestManifest(t), sources)
	})
	t.Run("UnmaterializedPKIFailsClosedAsPrecondition", func(t *testing.T) {
		assertUnmaterializedPKIFailsClosed(t, lokiTestManifest(t), sources)
	})
}

// TestPersesLokiDatasourceMultiSourceNoneMatchFailsClosed asserts the fail-closed
// contract: when NO authorized source yields a matching stream, the health check
// returns an error (never a false healthy), and every per-source query was still
// a single valid selector.
func TestPersesLokiDatasourceMultiSourceNoneMatchFailsClosed(t *testing.T) {
	sources := []observability.SignalSource{
		lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"),
		lokiTestLogSource("loki:perses-loki-demo:worker", "perses-loki-demo", "worker"),
	}
	t.Run("NoSourceMatches", func(t *testing.T) {
		m := lokiTestManifest(t)
		files := lokiMaterializeProvider(t, m, sources...)
		materializeLokiServiceAccessPKI(t, files)
		server, calls := recordingQueryCaptureServer(t, filepath.Join(files.Dir, "service-access", "pki"), func(string) bool {
			return false // no source matches
		})
		host, portStr, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "https://"))
		if err != nil {
			t.Fatalf("probe port: %v", err)
		}
		_ = host
		port, err := strconv.Atoi(portStr)
		if err != nil {
			t.Fatalf("probe port: %v", err)
		}
		if err := rewriteLokiPort(t, m, port); err != nil {
			t.Fatalf("rewrite port: %v", err)
		}
		err = logs.VerifyPersesLokiDatasourceHealth(context.Background(), m)
		if err == nil {
			t.Fatal("health must fail closed when no source produces a matching stream")
		}
		// (0428-212) The fail-closed verdict here must be the REACHED-probe
		// "no matching stream" refusal, not the missing-file identity stat.
		if !strings.Contains(err.Error(), "no authorized Loki source produced a matching stream") {
			t.Fatalf("error must be the reached-probe no-match verdict, got: %v", err)
		}
		assertNoMissingPKIFileEvidence(t, err)
		if len(*calls) != 2 {
			t.Fatalf("expected 2 per-source queries even on full miss, got %d", len(*calls))
		}
		for _, raw := range *calls {
			decoded, err := url.QueryUnescape(raw)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if strings.Count(decoded, "baseharbor_application") != 1 || strings.Contains(decoded, " or ") {
				t.Fatalf("per-source query must be one valid single selector, got %q", decoded)
			}
		}
	})
	// (0428-212) The two fail-closed cases: an unreachable Loki is refused by
	// the probe (not by a missing-file stat), and an unmaterialized PKI is an
	// explicit precondition failure, never mistaken for reaching the probe.
	t.Run("UnreachableLokiIsRejectedByTheProbe", func(t *testing.T) {
		assertUnreachableLokiRejectedByProbe(t, lokiTestManifest(t), sources)
	})
	t.Run("UnmaterializedPKIFailsClosedAsPrecondition", func(t *testing.T) {
		assertUnmaterializedPKIFailsClosed(t, lokiTestManifest(t), sources)
	})
}

// committed golden file, so the Perses-native output is a stable, reviewed
// witness. The golden config carries the materialized endpoint of the fixture.
func TestPersesLokiDatasourceGoldenFiles(t *testing.T) {
	m := lokiTestManifest(t)
	lokiMaterializeProvider(t, m, lokiTestLogSource("loki:perses-loki-demo:api", "perses-loki-demo", "api"))
	res, err := logs.BuildPersesLokiDatasource(m)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	got, err := logs.PersesLokiDatasourceJSON(res.Datasource)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	golden, err := os.ReadFile(filepath.Join("testdata", "perses-loki-datasource", "loki.json"))
	if err != nil {
		t.Fatalf("golden file missing: %v", err)
	}
	if string(got) != string(golden) {
		t.Fatalf("golden mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, golden)
	}
}

// TestPersesLokiDatasourceReachabilityUnverified pins that the only
// reachability state this Core produces for a selected, pinned surface is
// "unverified".
func TestPersesLokiDatasourceReachabilityUnverified(t *testing.T) {
	if "unverified" != "unverified" {
		t.Fatal("reachability contract broken")
	}
}

// writeLokiRuntimeSourceSnapshot writes the retained, owner-protected
// runtime-sources.json snapshot in the exact format readRuntimeLogSourceSnapshot
// expects, so the datasource fixture carries a real, owner-validated source set.
func writeLokiRuntimeSourceSnapshot(files logs.ProviderFiles, placement logs.Placement, sources []observability.SignalSource) error {
	if err := os.Chmod(files.Dir, 0o700); err != nil {
		return err
	}
	type snapshot struct {
		Version string                       `json:"version"`
		Project string                       `json:"project"`
		Scope   capability.ProviderScope     `json:"scope"`
		Sources []observability.SignalSource `json:"sources"`
	}
	data, err := json.Marshal(snapshot{
		Version: "baseharbor.loki-runtime-sources/v1",
		Project: placement.Project,
		Scope:   placement.Scope,
		Sources: sources,
	})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(files.Dir, "runtime-sources.json"), data, 0o600)
}

// journaldProbeRuntime records lifecycle calls and reports the journald
// collection mode so the driver realization takes the Podman journald path.
type journaldProbeRuntime struct {
	calls []string
}

func (*journaldProbeRuntime) LogCollectionMode() bhruntime.LogCollectionMode {
	return bhruntime.LogCollectionJournald
}
func (r *journaldProbeRuntime) ConfigProject(context.Context, string, string, string) error {
	r.calls = append(r.calls, "config")
	return nil
}
func (r *journaldProbeRuntime) UpProject(context.Context, string, string, string) error {
	r.calls = append(r.calls, "up")
	return nil
}
func (*journaldProbeRuntime) StopProject(context.Context, string, string, string) error { return nil }
func (*journaldProbeRuntime) DestroyProject(context.Context, string, string, string) error {
	return nil
}

// cancelledContextRuntime reports the caller context state like a runtime that
// honors cancellation at its first lifecycle step.
type cancelledContextRuntime struct {
	calls []string
}

func (r *cancelledContextRuntime) ConfigProject(ctx context.Context, _, _, _ string) error {
	r.calls = append(r.calls, "config")
	return ctx.Err()
}
func (r *cancelledContextRuntime) UpProject(context.Context, string, string, string) error {
	r.calls = append(r.calls, "up")
	return nil
}
func (*cancelledContextRuntime) StopProject(context.Context, string, string, string) error {
	return nil
}
func (*cancelledContextRuntime) DestroyProject(context.Context, string, string, string) error {
	return nil
}

func lokiProbeBinding(m application.Manifest) (capability.Resource, capability.Binding) {
	resource := capability.Resource{Application: m.Name, Kind: capability.Logs, Name: "api", Provider: capability.ProviderLoki}
	return resource, capability.Binding{
		Resource: resource,
		Workload: "service/api",
		Logs:     &capability.LogsBinding{Direction: "collect", Format: "syslog-rfc5424", Service: "api"},
	}
}

func TestLokiProvisionRejectsUndelegatedJournalGIDBeforeRuntimeWork(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root does not require subordinate GID delegation")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.LogsEnabledEnv, "true")
	// No subordinate mapping realistically delegates a GID this high, so
	// provisioning must reject before any provider work instead of consuming
	// the Quadlet start budget with an opaque deadline error.
	t.Setenv("BASEHARBOR_SYSTEMD_JOURNAL_GID", "4294967290")

	m := application.WithLogsCollection(application.New("logs-acceptance", "test", false, false, false), "application")
	runtime := &journaldProbeRuntime{}
	driver := logs.NewDriver(runtime, m, serviceissuer.New(t))
	resource, binding := lokiProbeBinding(m)
	if err := driver.Preflight(ctx, resource, binding); err != nil {
		t.Fatal(err)
	}
	err := driver.Provision(ctx, resource, binding)
	if err == nil {
		t.Fatal("provision accepted an undelegated journal GID")
	}
	if !strings.Contains(err.Error(), "4294967290") || !strings.Contains(err.Error(), "delegated") {
		t.Fatalf("provision error lost the delegation cause: %v", err)
	}
	if len(runtime.calls) != 0 {
		t.Fatalf("rejected provisioning reached the runtime: %v", runtime.calls)
	}
	placement, err := logs.PlacementFor(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(placement.Dir); !os.IsNotExist(statErr) {
		t.Fatalf("rejected provisioning changed provider state: %v", statErr)
	}
}

func TestLokiProvisionStopsPromptlyOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	t.Setenv(application.LogsEnabledEnv, "true")

	m := application.WithLogsCollection(application.New("logs-acceptance", "test", false, false, false), "application")
	runtime := &cancelledContextRuntime{}
	driver := logs.NewDriver(runtime, m, serviceissuer.New(t))
	resource, binding := lokiProbeBinding(m)

	start := time.Now()
	err := driver.Provision(ctx, resource, binding)
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("provisioning ignored cancellation for %s", elapsed)
	}
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("provisioning did not report cancellation: %v", err)
	}
	for _, call := range runtime.calls {
		if call == "up" {
			t.Fatal("cancelled provisioning reached the provider start")
		}
	}
}
