package application

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

const (
	valkeySentinelMasterName    = "baseharbor"
	valkeyProviderImage         = "localhost/baseharbor-valkey:9.1.2-arbitrary-uid1"
	valkeyProviderBuildDir      = "valkey-image"
	valkeyDataPermissionPrelude = `umask 0007
mkdir -p /data/appendonlydir
data_uid="$(stat -c '%u' /data/appendonlydir)"
data_gid="$(stat -c '%g' /data/appendonlydir)"
if [ "$$data_uid" = "$(id -u)" ]; then
  chgrp -R 0 /data/appendonlydir
  chmod -R g=u /data/appendonlydir
elif [ "$$data_gid" != 0 ] || [ ! -w /data/appendonlydir ]; then
  echo 'Valkey AOF data is not writable by the assigned UID or GID 0' >&2
  exit 1
fi`
)

//go:embed assets/valkey-image/Dockerfile
var valkeyProviderDockerfile []byte

func ensureValkeyProviderBuildContext(runtimeDir string) error {
	buildDir := filepath.Join(runtimeDir, valkeyProviderBuildDir)
	if err := os.MkdirAll(buildDir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(buildDir, "Dockerfile")
	if err := os.WriteFile(path, valkeyProviderDockerfile, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func writeValkeyImageBuild(b *strings.Builder) {
	b.WriteString("    build:\n      context: ./" + valkeyProviderBuildDir + "\n      dockerfile: Dockerfile\n")
}

func writeValkeyDataPermissionPrelude(b *strings.Builder) {
	for _, line := range strings.Split(valkeyDataPermissionPrelude, "\n") {
		b.WriteString("        " + line + "\n")
	}
}

func valkeyAvailabilityComponent(m Manifest, instance string) string {
	for _, name := range KeyValueInstanceNames(m) {
		if name == instance {
			return "key_value"
		}
	}
	return "cache"
}

func valkeyMemberCount(m Manifest, instance string) int {
	return managedHAMemberCount(m, valkeyAvailabilityComponent(m, instance), 3)
}

func valkeyMemberServiceName(instance string, ordinal int) string {
	base := runtimeServiceName("valkey", instance)
	if ordinal <= 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, ordinal+1)
}

func valkeyMemberVolumeName(instance string, ordinal int) string {
	return valkeyMemberServiceName(instance, ordinal) + "-data"
}

func valkeySentinelServiceName(instance string, ordinal int) string {
	base := runtimeServiceName("valkey", instance) + "-sentinel"
	if ordinal <= 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, ordinal+1)
}

func valkeyGatewayUpstreams(m Manifest, instance string) []serviceaccess.TCPGatewayUpstream {
	count := valkeyMemberCount(m, instance)
	out := make([]serviceaccess.TCPGatewayUpstream, 0, count)
	for ordinal := 0; ordinal < count; ordinal++ {
		service := valkeyMemberServiceName(instance, ordinal)
		out = append(out, serviceaccess.TCPGatewayUpstream{Name: service, Host: service, Port: 6379})
	}
	return out
}

func valkeyGatewaySpec(m Manifest, instance string) serviceaccess.TCPGatewaySpec {
	spec := serviceaccess.TCPGatewaySpec{
		ServiceName:      valkeyAccessService(instance),
		UpstreamHost:     runtimeServiceName("valkey", instance),
		UpstreamPort:     6379,
		Upstreams:        valkeyGatewayUpstreams(m, instance),
		PublishedPortEnv: valkeyRuntimeKey(instance, "HOST_PORT"),
		ContainerPort:    6379,
	}
	if valkeyMemberCount(m, instance) > 1 {
		spec.Environment = map[string]string{
			"VALKEY_HEALTH_PASSWORD": "${" + valkeyRuntimeKey(instance, "PASSWORD") + "}",
		}
		spec.BackendDirectives = []string{
			"option tcp-check",
			"tcp-check connect",
			"tcp-check send-lf \"AUTH %[env(VALKEY_HEALTH_PASSWORD)]\\r\\n\"",
			"tcp-check expect string +OK",
			"tcp-check send-lf \"INFO replication\\r\\n\"",
			"tcp-check expect string role:master",
			"tcp-check send-lf \"QUIT\\r\\n\"",
			"tcp-check expect string +OK",
		}
		spec.ServerDirectives = []string{"init-state fully-down", "inter 1s", "rise 1", "fall 1"}
	}
	return spec
}

// Resolve while the primary is available. Valkey resolves replicaof hostnames
// synchronously on every reconnect, which can stall the replica event loop
// when a stopped container disappears from runtime DNS. Sentinel manages
// subsequent primary changes using resolved member IP addresses. Its discovery
// retains stable member names so a recreated member can rejoin at a new IP.
func writeValkeyPrimaryAddressBootstrap(b *strings.Builder, primary string) {
	b.WriteString("        primary_ip=\"\"\n")
	b.WriteString("        attempt=0\n")
	b.WriteString("        until [ -n \"$$primary_ip\" ]; do\n")
	fmt.Fprintf(b, "          primary_addr=\"$(VALKEYCLI_AUTH=\"$$VALKEY_PASSWORD\" valkey-cli -h %s -p 6379 --raw CLIENT INFO 2>/dev/null || true)\"\n", primary)
	b.WriteString("          primary_ip=\"$(printf '%s\\n' \"$$primary_addr\" | tr ' ' '\\n' | sed -n 's/^laddr=\\([^:]*\\):.*/\\1/p' | head -n1)\"\n")
	b.WriteString("          if [ -z \"$$primary_ip\" ]; then attempt=$$((attempt+1)); [ \"$$attempt\" -lt 60 ] || exit 1; sleep 1; fi\n")
	b.WriteString("        done\n")
}

func writeValkeyHAComposeServices(b *strings.Builder, m Manifest, instance string) {
	passwordKey := valkeyRuntimeKey(instance, "PASSWORD")
	count := valkeyMemberCount(m, instance)
	primary := valkeyMemberServiceName(instance, 0)
	haNetwork := primary + "-ha"
	for ordinal := 0; ordinal < count; ordinal++ {
		service := valkeyMemberServiceName(instance, ordinal)
		fmt.Fprintf(b, "  %s:\n", service)
		b.WriteString("    image: " + valkeyProviderImage + "\n")
		writeValkeyImageBuild(b)
		b.WriteString("    restart: unless-stopped\n")
		b.WriteString("    read_only: true\n")
		b.WriteString("    cap_drop: [\"ALL\"]\n")
		b.WriteString("    security_opt: [\"no-new-privileges:true\"]\n")
		b.WriteString("    tmpfs:\n      - /tmp:rw,noexec,nosuid,nodev\n")
		b.WriteString("    environment:\n")
		fmt.Fprintf(b, "      VALKEY_PASSWORD: ${%s}\n", passwordKey)
		b.WriteString("    command:\n      - sh\n      - -ec\n      - |\n")
		writeValkeyDataPermissionPrelude(b)
		if ordinal > 0 {
			writeValkeyPrimaryAddressBootstrap(b, primary)
		}
		b.WriteString("        {\n")
		b.WriteString("          printf 'requirepass %s\\n' \"$$VALKEY_PASSWORD\"\n")
		b.WriteString("          printf 'masterauth %s\\n' \"$$VALKEY_PASSWORD\"\n")
		b.WriteString("          printf 'appendonly yes\\n'\n")
		b.WriteString("          printf 'dir /data\\n'\n")
		// Native TLS only for single (count == 1); HA uses plaintext gateway.
		if count == 1 {
			b.WriteString("          printf 'tls-port 6379\\n'\n")
			b.WriteString("          printf 'port 0\\n'\n")
			b.WriteString("          printf 'tls-ca-cert-file /run/baseharbor/tls/ca.pem\\n'\n")
			b.WriteString("          printf 'tls-cert-file /run/baseharbor/tls-source/server-cert.pem\\n'\n")
			b.WriteString("          printf 'tls-key-file /run/baseharbor/tls-source/server-key.pem\\n'\n")
			b.WriteString("          printf 'tls-auth-clients no\\n'\n")
		}
		fmt.Fprintf(b, "          printf 'replica-announce-ip %s\\n'\n", service)
		if ordinal > 0 {
			b.WriteString("          printf 'replicaof %s 6379\\n' \"$$primary_ip\"\n")
		}
		b.WriteString("        } > /tmp/valkey.conf\n")
		b.WriteString("        exec valkey-server /tmp/valkey.conf\n")
		b.WriteString("    volumes:\n")
		fmt.Fprintf(b, "      - %s:/data\n", valkeyMemberVolumeName(instance, ordinal))
		fmt.Fprintf(b, "      - ./bindings/valkey/%s/ca.pem:/run/baseharbor/tls/ca.pem:ro\n", instance)
		// Native TLS material for single (count == 1) only.
		if count == 1 {
			tlsRoot := "./" + filepath.ToSlash(filepath.Join("providers", "valkey", instance, "runtime"))
			fmt.Fprintf(b, "      - %s/server-cert.pem:/run/baseharbor/tls-source/server-cert.pem:ro\n", tlsRoot)
			fmt.Fprintf(b, "      - %s/server-key.pem:/run/baseharbor/tls-source/server-key.pem:ro\n", tlsRoot)
			b.WriteString("    ports:\n")
			fmt.Fprintf(b, "      - \"127.0.0.1:${%s}:6379\"\n", valkeyRuntimeKey(instance, "HOST_PORT"))
		}
		if count > 1 {
			fmt.Fprintf(b, "    networks:\n      default: {}\n      %s: {}\n", haNetwork)
		} else if valkeySingleUIAccessAlias(m, instance) {
			// The application management UI connects to the native Valkey member under
			// its existing internal access name. The native realization has no separate
			// gateway container, so expose that name as a network alias on the member
			// itself; otherwise the name does not resolve on the shared backend network
			// and the UI's backend connection cannot reach Valkey. The matching DNS
			// subject alternative name is issued in EnsureBackendServiceAccess.
			fmt.Fprintf(b, "    networks:\n      default:\n        aliases:\n          - %s\n", valkeyAccessService(instance))
		}
		b.WriteString("    healthcheck:\n")
		// HA members use plaintext; the gateway handles TLS termination for consumers.
		// Single instances use native TLS and need TLS healthchecks.
		if count == 1 {
			b.WriteString("      test: [\"CMD-SHELL\", \"valkey-cli --tls --cacert /run/baseharbor/tls/ca.pem ping 2>&1 | grep -Eq '^PONG$|^NOAUTH '\" ]\n")
		} else {
			b.WriteString("      test: [\"CMD-SHELL\", \"valkey-cli ping 2>&1 | grep -Eq '^PONG$|^NOAUTH '\" ]\n")
		}
		b.WriteString("      interval: 5s\n      timeout: 5s\n      retries: 12\n      start_period: 5s\n\n")
	}
	if count <= 1 {
		return
	}
	for ordinal := 0; ordinal < 3; ordinal++ {
		service := valkeySentinelServiceName(instance, ordinal)
		fmt.Fprintf(b, "  %s:\n", service)
		b.WriteString("    image: " + valkeyProviderImage + "\n")
		writeValkeyImageBuild(b)
		b.WriteString("    restart: unless-stopped\n")
		b.WriteString("    read_only: true\n")
		b.WriteString("    cap_drop: [\"ALL\"]\n")
		b.WriteString("    security_opt: [\"no-new-privileges:true\"]\n")
		b.WriteString("    tmpfs:\n      - /tmp:rw,noexec,nosuid,nodev\n")
		b.WriteString("    environment:\n")
		fmt.Fprintf(b, "      VALKEY_PASSWORD: ${%s}\n", passwordKey)
		b.WriteString("    command:\n      - sh\n      - -ec\n      - |\n")
		writeValkeyPrimaryAddressBootstrap(b, primary)
		b.WriteString("        {\n")
		b.WriteString("          printf 'port 26379\\n'\n")
		b.WriteString("          printf 'protected-mode no\\n'\n")
		b.WriteString("          printf 'sentinel resolve-hostnames yes\\n'\n")
		b.WriteString("          printf 'sentinel announce-hostnames no\\n'\n")
		fmt.Fprintf(b, "          printf 'sentinel monitor %s %s 6379 2\\n'\n", valkeySentinelMasterName, primary)
		fmt.Fprintf(b, "          printf 'sentinel auth-pass %s %%s\\n' \"$$VALKEY_PASSWORD\"\n", valkeySentinelMasterName)
		fmt.Fprintf(b, "          printf 'sentinel down-after-milliseconds %s 5000\\n'\n", valkeySentinelMasterName)
		fmt.Fprintf(b, "          printf 'sentinel failover-timeout %s 15000\\n'\n", valkeySentinelMasterName)
		fmt.Fprintf(b, "          printf 'sentinel parallel-syncs %s 1\\n'\n", valkeySentinelMasterName)
		b.WriteString("        } > /tmp/sentinel.conf\n")
		b.WriteString("        exec valkey-sentinel /tmp/sentinel.conf\n")
		// Docker keeps forwarding missing names from internal networks unless
		// ndots is explicit. Sentinel uses only unqualified member names;
		// keep their negative answers local and suppress host search domains.
		b.WriteString("    dns_opt: [\"ndots:1\"]\n    dns_search: [\".\"]\n")
		// Internal DNS answers missing member names locally. Forwarding them
		// to external DNS can block Sentinel's event loop and force TILT.
		fmt.Fprintf(b, "    networks:\n      %s: {}\n", haNetwork)
		b.WriteString("    healthcheck:\n")
		b.WriteString("      test: [\"CMD-SHELL\", \"valkey-cli -p 26379 ping | grep -q '^PONG$'\"]\n")
		b.WriteString("      interval: 5s\n      timeout: 5s\n      retries: 12\n      start_period: 5s\n\n")
	}
}

func sharedValkeyMemberCount(resource sharedValkeyResource) int {
	if resource.Instances > 1 {
		return resource.Instances
	}
	return 1
}

func writeSharedValkeyHANetworks(b *strings.Builder, state sharedBackendState, appKeys []string) {
	if state.ValkeyAdminCredential != "" {
		if state.ValkeyMembers > 1 {
			fmt.Fprintf(b, "  %s-ha:\n    internal: true\n", sharedValkeyMemberServiceName(coreSharedValkeyApp(state), defaultServiceInstance, 0))
		}
		return
	}
	for _, key := range appKeys {
		app := state.Applications[key]
		var instances []string
		for instance, resource := range app.Cache {
			if sharedValkeyMemberCount(resource) > 1 {
				instances = append(instances, instance)
			}
		}
		sort.Strings(instances)
		for _, instance := range instances {
			fmt.Fprintf(b, "  %s-ha:\n    internal: true\n", sharedValkeyMemberServiceName(app, instance, 0))
		}
	}
}

func sharedValkeyMemberServiceName(app sharedBackendAppState, instance string, ordinal int) string {
	base := sharedValkeyServiceFor(app.Application, app.Environment, instance)
	if ordinal <= 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, ordinal+1)
}

func sharedValkeyMemberVolumeName(app sharedBackendAppState, instance string, ordinal int) string {
	return sharedValkeyMemberServiceName(app, instance, ordinal) + "-data"
}

func sharedValkeySentinelServiceName(app sharedBackendAppState, instance string, ordinal int) string {
	base := sharedValkeyServiceFor(app.Application, app.Environment, instance) + "-sentinel"
	if ordinal <= 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, ordinal+1)
}

func sharedValkeyGatewaySpec(app sharedBackendAppState, instance string) serviceaccess.TCPGatewaySpec {
	resource := app.Cache[instance]
	service := sharedValkeyServiceFor(app.Application, app.Environment, instance)
	spec := serviceaccess.TCPGatewaySpec{
		ServiceName:      sharedValkeyAccessServiceFor(app.Application, app.Environment, instance),
		UpstreamHost:     service,
		UpstreamPort:     6379,
		PublishedPortEnv: sharedValkeyPortEnvFor(app.Application, app.Environment, instance),
		ContainerPort:    6379,
		Network:          "shared-backend",
	}
	count := sharedValkeyMemberCount(resource)
	if count <= 1 {
		return spec
	}
	spec.Upstreams = make([]serviceaccess.TCPGatewayUpstream, 0, count)
	for ordinal := 0; ordinal < count; ordinal++ {
		member := sharedValkeyMemberServiceName(app, instance, ordinal)
		spec.Upstreams = append(spec.Upstreams, serviceaccess.TCPGatewayUpstream{Name: member, Host: member, Port: 6379})
	}
	spec.Environment = map[string]string{
		"VALKEY_HEALTH_PASSWORD": "${" + sharedValkeyPasswordEnvFor(app.Application, app.Environment, instance) + "}",
	}
	spec.BackendDirectives = []string{
		"option tcp-check",
		"tcp-check connect",
		"tcp-check send-lf \"AUTH %[env(VALKEY_HEALTH_PASSWORD)]\\r\\n\"",
		"tcp-check expect string +OK",
		"tcp-check send-lf \"INFO replication\\r\\n\"",
		"tcp-check expect string role:master",
		"tcp-check send-lf \"QUIT\\r\\n\"",
		"tcp-check expect string +OK",
	}
	spec.ServerDirectives = []string{"init-state fully-down", "inter 1s", "rise 1", "fall 1"}
	return spec
}
