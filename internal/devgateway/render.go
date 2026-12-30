package devgateway

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Finite request budgets for the development gateway (card 0430-020).
// These bounds prevent untrusted forwarded headers from enabling resource exhaustion
// and ensure bounded concurrent request handling with proper rejection semantics.
//
// Caddy 2.11.4 syntax (verified with `caddy adapt` against the pinned version):
//   - max_header_size and the timeouts sub-block live inside the global
//     `servers` options block; they are not site-block directives.
//   - The timeout option names are read_header, read_body and idle.
//   - The upstream transport TLS handshake option is tls_timeout.
const (
	// Request body size limit (enforced block form; inline form adapts but enforces nothing)
	gatewayRequestBodyLimit = "64MiB"
	// Maximum header size to prevent header-based attacks
	gatewayMaxHeaderSize = "1MiB"
	// Read header timeout (prevents slowloris-style attacks)
	gatewayReadHeaderTimeout = "5s"
	// Read body timeout (prevents slow body uploads)
	gatewayReadBodyTimeout = "30s"
	// Idle timeout to prevent connection hoarding
	gatewayIdleTimeout = "30s"
	// Transport-level timeouts for upstream communication
	gatewayTransportDialTimeout           = "5s"
	gatewayTransportExpectContinueTimeout = "5s"
	gatewayTransportReadTimeout           = "10m"
	gatewayTransportWriteTimeout          = "30s"
	gatewayTransportTLSHandshakeTimeout   = "5s"
)

// renderGlobalServerBounds renders the global servers options block that
// enforces header and server timeouts for every listener, including the
// direct-IP management listeners.
func renderGlobalServerBounds() string {
	return "{\n  auto_https off\n  servers {\n" +
		"    max_header_size " + gatewayMaxHeaderSize + "\n" +
		"    timeouts {\n" +
		"      read_header " + gatewayReadHeaderTimeout + "\n" +
		"      read_body " + gatewayReadBodyTimeout + "\n" +
		"      idle " + gatewayIdleTimeout + "\n" +
		"    }\n" +
		"  }\n" +
		"  log {\n    sampling {\n      interval 1m\n      first 3\n      thereafter 100\n    }\n  }\n}\n"
}

func renderCaddyfile(routes []Route, listenPort int, ipAddresses ...string) string {
	var b strings.Builder
	// Global servers options block: header size and server timeouts apply to
	// every listener including direct-IP management listeners (card 0430-020).
	b.WriteString(renderGlobalServerBounds())
	renderListener := func(port int) {
		fmt.Fprintf(&b, "\n:%d {\n  tls /gateway/server.pem /gateway/server-key.pem\n", port)
		// Enforce request body size limits (card 0430-020)
		fmt.Fprintf(&b, "  request_body {\n    max_size %s\n  }\n", gatewayRequestBodyLimit)
		for i, route := range routes {
			fmt.Fprintf(&b, "  @route%d {\n    host %s\n", i, route.Host)
			if route.PathPrefix != "" {
				fmt.Fprintf(&b, "    path %s %s/*\n", route.PathPrefix, route.PathPrefix)
			}
			b.WriteString("  }\n")
			fmt.Fprintf(&b, "  handle @route%d {\n", i)
			if route.PathPrefix != "" {
				fmt.Fprintf(&b, "    uri strip_prefix %s\n", route.PathPrefix)
			}
			writeReverseProxy(&b, route, i, "    ")
			b.WriteString("  }\n")
		}
		b.WriteString("  respond 404\n}\n")
	}
	renderListener(listenPort)
	if len(ipAddresses) > 0 && strings.TrimSpace(ipAddresses[0]) != "" {
		for i, route := range routes {
			if route.ManagementKey == "" || route.DirectIPPort == 0 {
				continue
			}
			fmt.Fprintf(&b, "\n:%d {\n  tls /gateway/server.pem /gateway/server-key.pem\n", route.DirectIPPort)
			// Enforce request body size limits on direct-IP listeners (card 0430-020)
			fmt.Fprintf(&b, "  request_body {\n    max_size %s\n  }\n", gatewayRequestBodyLimit)
			writeDirectIPReverseProxy(&b, routes, route, i, ipAddresses[0], listenPort, "  ")
			b.WriteString("}\n")
		}
	}
	return b.String()
}

func writeDirectIPReverseProxy(b *strings.Builder, routes []Route, route Route, index int, address string, canonicalPort int, indent string) {
	if strings.HasPrefix(route.Upstream, "https://") {
		fmt.Fprintf(b, "%sreverse_proxy %s {\n", indent, route.Upstream)
		writeUpstreamClientAuthority(b, route, indent)
		for _, candidate := range routes {
			if candidate.Owner != route.Owner || candidate.ManagementKey == "" || candidate.DirectIPPort == 0 {
				continue
			}
			fmt.Fprintf(b, "%s  header_down Location https://%s:%d https://%s:%d\n", indent, candidate.Host, canonicalPort, address, candidate.DirectIPPort)
		}
		// Configure transport timeouts for upstream communication (card 0430-020)
		fmt.Fprintf(b, "%stransport http {\n%s  dial_timeout %s\n", indent, indent, gatewayTransportDialTimeout)
		fmt.Fprintf(b, "%s  expect_continue_timeout %s\n", indent, gatewayTransportExpectContinueTimeout)
		fmt.Fprintf(b, "%s  read_timeout %s\n", indent, gatewayTransportReadTimeout)
		fmt.Fprintf(b, "%s  write_timeout %s\n", indent, gatewayTransportWriteTimeout)
		fmt.Fprintf(b, "%s  tls_timeout %s\n", indent, gatewayTransportTLSHandshakeTimeout)
		fmt.Fprintf(b, "%s  tls\n", indent)
		fmt.Fprintf(b, "%s  tls_trust_pool file /gateway/trust/route-%03d.pem\n", indent, index)
		fmt.Fprintf(b, "%s  tls_server_name %s\n", indent, route.ServerName)
		writeUpstreamClientIdentity(b, route, indent)
		fmt.Fprintf(b, "%s}\n%s}\n", indent, indent)
		return
	}
	fmt.Fprintf(b, "%sreverse_proxy %s\n", indent, route.Upstream)
}

func writeReverseProxy(b *strings.Builder, route Route, index int, indent string) {
	if strings.HasPrefix(route.Upstream, "https://") {
		fmt.Fprintf(b, "%sreverse_proxy %s {\n", indent, route.Upstream)
		writeUpstreamClientAuthority(b, route, indent)
		// Configure transport timeouts for upstream communication (card 0430-020)
		fmt.Fprintf(b, "%stransport http {\n%s  dial_timeout %s\n", indent, indent, gatewayTransportDialTimeout)
		fmt.Fprintf(b, "%s  expect_continue_timeout %s\n", indent, gatewayTransportExpectContinueTimeout)
		fmt.Fprintf(b, "%s  read_timeout %s\n", indent, gatewayTransportReadTimeout)
		fmt.Fprintf(b, "%s  write_timeout %s\n", indent, gatewayTransportWriteTimeout)
		fmt.Fprintf(b, "%s  tls_timeout %s\n", indent, gatewayTransportTLSHandshakeTimeout)
		fmt.Fprintf(b, "%s  tls\n", indent)
		fmt.Fprintf(b, "%s  tls_trust_pool file /gateway/trust/route-%03d.pem\n", indent, index)
		fmt.Fprintf(b, "%s  tls_server_name %s\n", indent, route.ServerName)
		writeUpstreamClientIdentity(b, route, indent)
		fmt.Fprintf(b, "%s}\n%s}\n", indent, indent)
		return
	}
	fmt.Fprintf(b, "%sreverse_proxy %s\n", indent, route.Upstream)
}

func writeUpstreamClientAuthority(b *strings.Builder, route Route, indent string) {
	if route.projectedClientIdentity != "" {
		// The provider enforces Host/SNI agreement on its mTLS listener.
		// The outer gateway still forwards the browser authority separately.
		fmt.Fprintf(b, "%s  header_up Host %q\n", indent, route.ServerName)
	}
}

func writeUpstreamClientIdentity(b *strings.Builder, route Route, indent string) {
	if name := route.projectedClientIdentity; name != "" {
		path := "/gateway/upstream-clients/" + name
		fmt.Fprintf(b, "%stls_client_auth %s-cert.pem %s-key.pem\n", indent, path, path)
	}
}

func renderCompose(files Files, routes []Route, trust map[string]string, hostPort int) string {
	return renderComposeBound(files, routes, trust, hostPort, "127.0.0.1")
}

// renderComposeBound is called only after the explicit non-loopback listener
// has been validated. The default development gateway remains loopback-only.
func renderComposeBound(files Files, routes []Route, _ map[string]string, hostPort int, bindHost string, ipAddresses ...string) string {
	networks := map[string]string{}
	routeNetwork := map[string]string{}
	for _, route := range routes {
		if logical, ok := networks[route.Network]; ok {
			routeNetwork[route.Key] = logical
			continue
		}
		logical := "route" + strconv.Itoa(len(networks))
		networks[route.Network] = logical
		routeNetwork[route.Key] = logical
	}
	var b strings.Builder
	b.WriteString("services:\n  dev-gateway:\n")
	b.WriteString("    image: docker.io/library/caddy:2.11.4-alpine\n")
	b.WriteString("    restart: unless-stopped\n    read_only: true\n")
	b.WriteString("    cap_drop: [\"ALL\"]\n    cap_add: [\"NET_BIND_SERVICE\"]\n    security_opt: [\"no-new-privileges:true\"]\n")
	b.WriteString("    tmpfs:\n      - /tmp:rw,noexec,nosuid,nodev\n      - /run/baseharbor:rw,exec,nosuid,nodev,mode=1777\n      - /config:rw,noexec,nosuid,nodev,mode=1777\n      - /data:rw,noexec,nosuid,nodev,mode=1777\n")
	b.WriteString("    entrypoint: [\"/bin/sh\", \"-ec\"]\n")
	b.WriteString("    command:\n      - cat /usr/bin/caddy > /run/baseharbor/caddy && chmod 0755 /run/baseharbor/caddy && exec /run/baseharbor/caddy run --watch --config /gateway/Caddyfile --adapter caddyfile\n")
	fmt.Fprintf(&b, "    ports:\n      - \"%s:%d:%d\"\n", bindHost, hostPort, hostPort)
	if len(ipAddresses) > 0 && strings.TrimSpace(ipAddresses[0]) != "" {
		for _, route := range routes {
			if route.ManagementKey == "" || route.DirectIPPort == 0 {
				continue
			}
			fmt.Fprintf(&b, "      - \"%s:%d:%d\"\n", ipAddresses[0], route.DirectIPPort, route.DirectIPPort)
		}
	}
	b.WriteString("    volumes:\n")
	fmt.Fprintf(&b, "      - %q\n", filepath.Dir(files.Caddyfile)+":/gateway:ro")
	b.WriteString("    networks:\n")
	seen := map[string]bool{}
	for _, route := range routes {
		logical := routeNetwork[route.Key]
		if seen[logical] {
			continue
		}
		seen[logical] = true
		fmt.Fprintf(&b, "      %s:\n", logical)
		b.WriteString("        aliases:\n")
		for _, candidate := range routes {
			if routeNetwork[candidate.Key] == logical {
				fmt.Fprintf(&b, "          - %q\n", candidate.Host)
			}
		}
	}
	b.WriteString("\nnetworks:\n")
	actuals := make([]string, 0, len(networks))
	for actual := range networks {
		actuals = append(actuals, actual)
	}
	sort.Strings(actuals)
	for _, actual := range actuals {
		logical := networks[actual]
		fmt.Fprintf(&b, "  %s:\n    external: true\n    name: %q\n", logical, actual)
	}
	return b.String()
}

func trustMountName(routes []Route, key string) string {
	for i, route := range routes {
		if route.Key == key {
			return fmt.Sprintf("route-%03d.pem", i)
		}
	}
	return "missing.pem"
}
