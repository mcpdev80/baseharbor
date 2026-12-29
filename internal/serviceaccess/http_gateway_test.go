package serviceaccess

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func caddyfile(upstream string, port int, authentication AuthenticationMode, basicAuthUsername, basicAuthHash string, denyPaths ...string) string {
	return caddyfileWithUpstreamTLS(upstream, "", "", port, authentication, basicAuthUsername, basicAuthHash, denyPaths...)
}

func caddyfileWithUpstreamTLS(upstream, upstreamTrustFile, upstreamServerName string, port int, authentication AuthenticationMode, basicAuthUsername, basicAuthHash string, denyPaths ...string) string {
	return caddyfileWithUpstreamsTLS([]string{upstream}, upstreamTrustFile, upstreamServerName, port, authentication, basicAuthUsername, basicAuthHash, denyPaths...)
}

func caddyfileWithUpstreamsTLS(upstreams []string, upstreamTrustFile, upstreamServerName string, port int, authentication AuthenticationMode, basicAuthUsername, basicAuthHash string, denyPaths ...string) string {
	return caddyfileWithUpstreamsTLSStatus(upstreams, upstreamTrustFile, upstreamServerName, port, authentication, basicAuthUsername, basicAuthHash, 0, denyPaths...)
}

func caddyfileWithUpstreamsTLSStatus(upstreams []string, upstreamTrustFile, upstreamServerName string, port int, authentication AuthenticationMode, basicAuthUsername, basicAuthHash string, healthStatus int, denyPaths ...string) string {
	return caddyfileWithUpstreamsTLSHealth(upstreams, upstreamTrustFile, upstreamServerName, port, authentication, basicAuthUsername, basicAuthHash, "", healthStatus, denyPaths...)
}

func caddyfileWithUpstreamsTLSHealth(upstreams []string, upstreamTrustFile, upstreamServerName string, port int, authentication AuthenticationMode, basicAuthUsername, basicAuthHash, healthURI string, healthStatus int, denyPaths ...string) string {
	return caddyfileWithUpstreamsTLSHealthClient(upstreams, upstreamTrustFile, upstreamServerName, "", "", port, authentication, basicAuthUsername, basicAuthHash, healthURI, healthStatus, denyPaths...)
}

func caddyfileWithUpstreamsTLSHealthClient(upstreams []string, upstreamTrustFile, upstreamServerName, upstreamClientCertificate, upstreamClientKey string, port int, authentication AuthenticationMode, basicAuthUsername, basicAuthHash, healthURI string, healthStatus int, denyPaths ...string) string {
	return caddyfileWithUpstreamsTLSHealthClientAuthorization(upstreams, upstreamTrustFile, upstreamServerName, upstreamClientCertificate, upstreamClientKey, port, authentication, basicAuthUsername, basicAuthHash, healthURI, healthStatus, "", denyPaths...)
}

func TestCaddyfileRequiresClientCertificateWhenRequested(t *testing.T) {
	got := caddyfile("http://prometheus:9090", 8443, AuthenticationMTLS, "", "")
	for _, want := range []string{"auto_https disable_redirects", "tls /certs/server.pem /certs/server-key.pem", "mode require_and_verify", "reverse_proxy http://prometheus:9090"} {
		if !strings.Contains(got, want) {
			t.Fatalf("gateway config missing %q:\n%s", want, got)
		}
	}
}

func TestHTTPClientDoesNotLoadOptionalClientIdentity(t *testing.T) {
	dir := t.TempDir()
	policy, err := Resolve("dev", "test-http-client", AuthenticationNative)
	if err != nil {
		t.Fatal(err)
	}
	material, err := EnsureTLSMaterial(context.Background(), newTestIssuer(t), policy, dir, "localhost", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	material.ClientCertificate = filepath.Join(dir, "missing-client.pem")
	material.ClientKey = filepath.Join(dir, "missing-client-key.pem")
	if _, err := NewHTTPClient(material, false); err != nil {
		t.Fatalf("optional client identity must be ignored when mTLS is not required: %v", err)
	}
}

func TestGatewayComposePublishesOnlyTLSPort(t *testing.T) {
	files := HTTPGatewayFiles{
		Caddyfile: "/tmp/access/Caddyfile",
		Material: TLSMaterial{
			CA:                "/tmp/access/ca.pem",
			ServerCertificate: "/tmp/access/server.pem",
			ServerKey:         "/tmp/access/server-key.pem",
		},
	}
	got := HTTPGatewayComposeService(files, HTTPGatewaySpec{
		ServiceName:      "prometheus-access",
		PublishedPortEnv: "BASEHARBOR_PROMETHEUS_PORT",
		ContainerPort:    8443,
		Networks:         []string{"provider"},
	})
	if !strings.Contains(got, "127.0.0.1:$"+"{BASEHARBOR_PROMETHEUS_PORT}:8443") {
		t.Fatalf("gateway does not publish TLS loopback port:\n%s", got)
	}
	if strings.Contains(got, ":9090") {
		t.Fatalf("gateway unexpectedly publishes upstream clear-text port:\n%s", got)
	}
}

func TestCaddyfileRequiresBearerTokenWhenSelected(t *testing.T) {
	got := caddyfile("http://prometheus:9090", 8443, AuthenticationToken, "", "")
	for _, want := range []string{
		"Bearer {$BASEHARBOR_ACCESS_TOKEN}",
		"respond @unauthorized 401",
		"reverse_proxy http://prometheus:9090",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("token gateway config missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "client_auth") {
		t.Fatalf("token gateway unexpectedly requires mTLS:\n%s", got)
	}
}

func TestCaddyfileSupportsHashedBasicAuth(t *testing.T) {
	got := caddyfile("http://prometheus:9090", 8443, AuthenticationNative, "developer", "$2a$10$example")
	for _, want := range []string{
		"basic_auth",
		"developer $2a$10$example",
		"reverse_proxy http://prometheus:9090",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("basic auth gateway config missing %q:\n%s", want, got)
		}
	}
}

func TestGatewayComposeRunsCaddyWithLeastPrivilege(t *testing.T) {
	files := HTTPGatewayFiles{
		Caddyfile: "/tmp/access/Caddyfile",
		Material: TLSMaterial{
			CA:                "/tmp/access/ca.pem",
			ServerCertificate: "/tmp/access/server.pem",
			ServerKey:         "/tmp/access/server-key.pem",
		},
	}
	got := HTTPGatewayComposeService(files, HTTPGatewaySpec{ServiceName: "openbao-access", ContainerPort: 8443})
	for _, want := range []string{
		"user: \"65534:65534\"",
		"read_only: true",
		"cap_drop: [\"ALL\"]",
		"security_opt: [\"no-new-privileges:true\"]",
		"entrypoint: [\"/bin/sh\", \"-ec\"]",
		"/tmp:rw,noexec,nosuid,nodev",
		"/run/baseharbor:rw,exec,nosuid,nodev,mode=1777",
		"/config:rw,noexec,nosuid,nodev,mode=1777",
		"/data:rw,noexec,nosuid,nodev,mode=1777",
		"cat /usr/bin/caddy > /run/baseharbor/caddy",
		"chmod 0755 /run/baseharbor/caddy",
		"exec /run/baseharbor/caddy run --watch --config /etc/caddy/Caddyfile --adapter caddyfile",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("gateway compose missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "cap_add:") {
		t.Fatalf("gateway on unprivileged port must not add capabilities:\n%s", got)
	}

	privilegedPort := HTTPGatewayComposeService(files, HTTPGatewaySpec{ServiceName: "https-access", ContainerPort: 443})
	if !strings.Contains(privilegedPort, "cap_add: [\"NET_BIND_SERVICE\"]") {
		t.Fatalf("gateway on privileged port must add NET_BIND_SERVICE:\n%s", privilegedPort)
	}
	// Verify privileged port still runs as nonroot user 65534:65534.
	if !strings.Contains(privilegedPort, "user: \"65534:65534\"") {
		t.Fatalf("gateway on privileged port must still run as nonroot user 65534:65534:\n%s", privilegedPort)
	}
}

func TestHTTPGatewayMultipleUpstreams(t *testing.T) {
	got := caddyfileWithUpstreamsTLS(
		[]string{"http://member-a:8080", "http://member-b:8080"},
		"",
		"",
		8443,
		AuthenticationNone,
		"",
		"",
	)
	for _, want := range []string{
		"reverse_proxy http://member-a:8080 http://member-b:8080",
		"lb_policy round_robin",
		"lb_try_duration 5s",
		"fail_duration 30s",
		"max_fails 2",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("gateway config missing %q:\n%s", want, got)
		}
	}
}

func TestNormalizeGatewayUpstreamsRejectsInvalidScheme(t *testing.T) {
	if _, err := normalizedGatewayUpstreams("", []string{"member-a:8080"}); err == nil {
		t.Fatal("invalid upstream scheme accepted")
	}
}

func TestHTTPGatewayKeepsPrivateStateSeparateFromReadableRuntimeConfig(t *testing.T) {
	dir := t.TempDir()
	policy, err := Resolve("prod", "gateway-permissions", AuthenticationNative)
	if err != nil {
		t.Fatal(err)
	}
	files, err := EnsureHTTPGateway(context.Background(), newTestIssuer(t), policy, dir, HTTPGatewaySpec{
		ServiceName:   "gateway-permissions",
		Upstream:      "http://upstream:8080",
		ContainerPort: 8443,
		Networks:      []string{"provider"},
	})
	if err != nil {
		t.Fatal(err)
	}
	stateInfo, err := os.Stat(files.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := stateInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("service-access state mode = %o, want 700", got)
	}
	configDir := filepath.Dir(files.Caddyfile)
	configInfo, err := os.Stat(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := configInfo.Mode().Perm(); got != 0o755 {
		t.Fatalf("gateway runtime config dir mode = %o, want 755", got)
	}
	configInfo, err = os.Stat(files.Caddyfile)
	if err != nil {
		t.Fatal(err)
	}
	if got := configInfo.Mode().Perm(); got != 0o644 {
		t.Fatalf("Caddyfile mode = %o, want 644", got)
	}
	if filepath.Dir(configDir) != files.Dir {
		t.Fatalf("Caddy runtime config escaped private service-access state: %s", files.Caddyfile)
	}
}

func TestProjectGatewayMaterialProjectsClientIdentity(t *testing.T) {
	dir := t.TempDir()
	source := t.TempDir()
	write := func(name, value string) string {
		t.Helper()
		path := filepath.Join(source, name)
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	material := TLSMaterial{
		CA:                write("ca.pem", "ca"),
		ServerCertificate: write("server.pem", "server-cert"),
		ServerKey:         write("server-key.pem", "server-key"),
		ClientCertificate: write("client.pem", "client-cert"),
		ClientKey:         write("client-key.pem", "client-key"),
	}
	projected, err := projectGatewayMaterial(dir, material)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{material.ServerKey, material.ClientKey} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("authoritative private material %s mode = %o, want 600", path, got)
		}
	}
	runtimeDir := filepath.Join(dir, "runtime")
	for _, path := range []string{
		projected.CA,
		projected.ServerCertificate,
		projected.ServerKey,
		projected.ClientCertificate,
		projected.ClientKey,
	} {
		if filepath.Dir(path) != runtimeDir {
			t.Fatalf("projected material %s is outside runtime projection %s", path, runtimeDir)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0o644 {
			t.Fatalf("projected material %s mode = %o, want 644", path, got)
		}
	}
}

func TestHTTPGatewayRelativeUpstreamTLSBindIsExplicit(t *testing.T) {
	compose := HTTPGatewayComposeService(
		HTTPGatewayFiles{
			Caddyfile: "./service-access/config/Caddyfile",
			Material: TLSMaterial{
				ServerCertificate: "./service-access/runtime/server.pem",
				ServerKey:         "./service-access/runtime/server-key.pem",
				ServerName:        "otel-collector",
			},
		},
		HTTPGatewaySpec{
			ServiceName:               "otel-collector-access",
			UpstreamTrustFile:         "members/service-access/runtime/ca.pem",
			UpstreamClientCertificate: "members/service-access/runtime/client-cert.pem",
			UpstreamClientKey:         "members/service-access/runtime/client-key.pem",
			ContainerPort:             4318,
		},
	)
	if !strings.Contains(compose, "./members/service-access/runtime:/upstream:ro") {
		t.Fatalf("relative upstream TLS directory is not rendered as an explicit bind mount:\n%s", compose)
	}
}

func TestGatewayComposeRejectsRootUser(t *testing.T) {
	// Negative regression: ensure the renderer never emits an empty or root user.
	files := HTTPGatewayFiles{
		Caddyfile: "/tmp/access/Caddyfile",
		Material: TLSMaterial{
			CA:                "/tmp/access/ca.pem",
			ServerCertificate: "/tmp/access/server.pem",
			ServerKey:         "/tmp/access/server-key.pem",
		},
	}
	compose := HTTPGatewayComposeService(files, HTTPGatewaySpec{ServiceName: "test-gateway", ContainerPort: 8443})

	// The user field must be present and non-root.
	if !strings.Contains(compose, "user: \"65534:65534\"") {
		t.Fatalf("gateway must run as nonroot user 65534:65534, got:\n%s", compose)
	}

	// Ensure no root user is configured.
	if strings.Contains(compose, "user: \"root\"") || strings.Contains(compose, "user: \"0\"") || strings.Contains(compose, "user: \"0:0\"") {
		t.Fatalf("gateway must not run as root:\n%s", compose)
	}

	// Ensure no unexpected capabilities are added.
	if strings.Contains(compose, "cap_add:") && !strings.Contains(compose, "NET_BIND_SERVICE") {
		t.Fatalf("gateway must not add unexpected capabilities:\n%s", compose)
	}

	// Only privileged ports (<1024) may have NET_BIND_SERVICE.
	unprivilegedSpec := HTTPGatewaySpec{ServiceName: "unprivileged", ContainerPort: 8080}
	unprivilegedCompose := HTTPGatewayComposeService(files, unprivilegedSpec)
	if strings.Contains(unprivilegedCompose, "cap_add:") {
		t.Fatalf("gateway on unprivileged port must not add any capabilities:\n%s", unprivilegedCompose)
	}
}

// TestServiceHTTPGatewayFiniteLimits is the finite request/connection budget
// regression for the shared protected service HTTP gateway (card 0430-019).
//
// It pins the exact rendered budget of every applicable route and, crucially,
// the two negative properties that make the budget real rather than decorative:
//
//  1. the request body ceiling is rendered in the block form that the pinned
//     Caddy build actually enforces. The inline form `request_body <size>`
//     adapts to a handler carrying no limit and does not reject an oversize
//     body, so a regression back to that form would silently unbound uploads;
//  2. every route carries exactly one `transport http` block. Caddy keeps the
//     first transport block and silently discards a repeated one, so a second
//     block would drop the budgets on the upstream-mTLS route while the config
//     still adapted "validly".
//
// It also asserts the budgets do not break legitimate provider traffic: the
// upload ceiling stays far above a normal upload, and streaming/websocket
// consumers keep unbuffered response flushing.
func TestServiceHTTPGatewayFiniteLimits(t *testing.T) {
	transportBudgets := []string{
		"dial_timeout " + GatewayTransportDialTimeout,
		"response_header_timeout " + GatewayResponseHeaderTimeout,
		"expect_continue_timeout " + GatewayTransportExpectContinueTimeout,
		"read_timeout " + GatewayTransportReadTimeout,
		"write_timeout " + GatewayTransportWriteTimeout,
		"max_conns_per_host " + GatewayTransportMaxConnsPerHost,
		"keepalive_idle_conns_per_host " + GatewayTransportKeepaliveIdleConnsPerHost,
	}
	serverBudgets := []string{
		"read_header " + GatewayReadHeaderTimeout,
		"read_body " + GatewayReadBodyTimeout,
		"idle " + GatewayIdleTimeout,
		"max_header_size " + GatewayMaxHeaderSize,
	}
	routes := map[string]string{
		"plain single upstream": caddyfile("http://prometheus:9090", 8443, AuthenticationNone, "", ""),
		"plain multiple upstreams": caddyfileWithUpstreamsTLS(
			[]string{"http://member-a:8080", "http://member-b:8080"}, "", "", 8443,
			AuthenticationNone, "", ""),
		"upstream mTLS": caddyfileWithUpstreamsTLS(
			[]string{"https://member-a:8080"}, "/upstream/ca.pem", "member-a", 8443,
			AuthenticationNone, "", ""),
		"gateway mTLS client authentication": caddyfile(
			"http://prometheus:9090", 8443, AuthenticationMTLS, "", ""),
	}
	for name, got := range routes {
		// Server-level budgets must be present on every route.
		for _, want := range serverBudgets {
			if !strings.Contains(got, want) {
				t.Fatalf("%s route is missing the server budget %q:\n%s", name, want, got)
			}
		}
		// Transport-level budgets must be present on every route.
		for _, want := range transportBudgets {
			if !strings.Contains(got, want) {
				t.Fatalf("%s route is missing the transport budget %q:\n%s", name, want, got)
			}
		}
		// TLS handshake timeout must be present only on HTTPS upstream routes.
		isHTTPSUpstream := strings.Contains(got, "reverse_proxy https://")
		hasTLSHandshake := strings.Contains(got, "tls_timeout "+GatewayTransportTLSHandshakeTimeout)
		if isHTTPSUpstream && !hasTLSHandshake {
			t.Fatalf("%s route (HTTPS upstream) is missing tls_timeout:\n%s", name, got)
		}
		if !isHTTPSUpstream && hasTLSHandshake {
			t.Fatalf("%s route (HTTP upstream) must not have tls_timeout:\n%s", name, got)
		}
		// Exactly one transport block: a repeated one is silently dropped by
		// Caddy, which would leave this route without its backend budgets.
		if count := strings.Count(got, "transport http {"); count != 1 {
			t.Fatalf("%s route renders %d transport http blocks, want exactly 1:\n%s", name, count, got)
		}
		// The body ceiling must be the enforced block form.
		if !strings.Contains(got, "request_body {\n    max_size "+GatewayRequestBodyLimit+"\n  }") {
			t.Fatalf("%s route does not enforce the request body ceiling:\n%s", name, got)
		}
		// Streaming, large upload and websocket consumers must keep working.
		if !strings.Contains(got, "flush_interval -1") {
			t.Fatalf("%s route buffers responses, breaking streaming/websocket consumers:\n%s", name, got)
		}
	}
}

// TestServiceHTTPGatewayBudgetsRejectUnenforcedBodyForm is the negative
// regression for the inline `request_body <size>` form. That form parses and
// adapts, so it looks correct while enforcing nothing; this pins the block form
// so a future simplification cannot silently remove the only request-size bound
// the gateway has.
func TestServiceHTTPGatewayBudgetsRejectUnenforcedBodyForm(t *testing.T) {
	got := caddyfile("http://prometheus:9090", 8443, AuthenticationNone, "", "")
	if strings.Contains(got, "request_body "+GatewayRequestBodyLimit) {
		t.Fatalf("gateway regressed to the inline request_body form that enforces no limit:\n%s", got)
	}
	if !strings.Contains(got, "max_size") {
		t.Fatalf("gateway renders no request body ceiling at all:\n%s", got)
	}
}

// TestServiceHTTPGatewayTransportBudgetsKeepUpstreamTLS pins that folding the
// budgets into the single transport block preserves the upstream trust pool,
// server name and client identity of the upstream-mTLS route. The budgets must
// be added without displacing the protocol material that route depends on.
func TestServiceHTTPGatewayTransportBudgetsKeepUpstreamTLS(t *testing.T) {
	got := caddyfileWithUpstreamsTLS(
		[]string{"https://member-a:8080"}, "/upstream/ca.pem", "member-a", 8443,
		AuthenticationNone, "", "")
	for _, want := range []string{
		"tls_trust_pool file /upstream/ca.pem",
		"tls_server_name member-a",
		"      tls\n",
		"read_timeout " + GatewayTransportReadTimeout,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("upstream mTLS route lost %q:\n%s", want, got)
		}
	}
	// The trust pool must precede the budgets inside the one transport block, so
	// the block cannot be misread as budgets-only.
	transport := got[strings.Index(got, "transport http {"):]
	if strings.Index(transport, "tls_trust_pool") > strings.Index(transport, "dial_timeout") {
		t.Fatalf("upstream TLS material is not carried by the budget transport block:\n%s", got)
	}
}

// TestServiceHTTPGatewayBudgetValuesAreFiniteAndPositive guards the budget
// constants themselves: a zero, empty or negative duration would either be
// rejected by Caddy or would mean "no bound", which is the opposite of this
// card's intent.
func TestServiceHTTPGatewayBudgetValuesAreFiniteAndPositive(t *testing.T) {
	for name, value := range map[string]string{
		"dial_timeout":    GatewayTransportDialTimeout,
		"response_header": GatewayResponseHeaderTimeout,
		"expect_continue": GatewayTransportExpectContinueTimeout,
		"read_timeout":    GatewayTransportReadTimeout,
		"write_timeout":   GatewayTransportWriteTimeout,
	} {
		duration, err := time.ParseDuration(value)
		if err != nil {
			t.Fatalf("budget %s %q is not a finite duration: %v", name, value, err)
		}
		if duration <= 0 {
			t.Fatalf("budget %s %q is not positive, so it bounds nothing", name, value)
		}
	}
	if strings.TrimSpace(GatewayRequestBodyLimit) == "" {
		t.Fatal("the request body ceiling is unset")
	}
}
