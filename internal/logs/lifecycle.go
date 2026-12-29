package logs

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/objectstorage"
	"github.com/mcpdev80/baseharbor/internal/observability"
	"github.com/mcpdev80/baseharbor/internal/providertopology"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

func UnregisterApplication(ctx context.Context, runtime Runtime, issuer serviceaccess.Issuer, m application.Manifest) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return UnregisterApplicationAt(ctx, runtime, issuer, dataDir, "", m)
}

// ApplicationRegisteredAt checks the existing collector ownership registry
// without materializing provider or trust state. Retained state without its
// registry is incomplete, rather than evidence of an undeployed application.
func ApplicationRegisteredAt(dataDir, namespace string, m application.Manifest) (bool, error) {
	p, err := PlacementForAt(dataDir, namespace, m)
	if err != nil || p.Scope == capability.ScopeExternal {
		return false, err
	}
	files := providerFiles(p)
	registrations, err := readRegistrations(files.Registrations)
	if errors.Is(err, os.ErrNotExist) {
		entries, readErr := os.ReadDir(files.Dir)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return false, readErr
		}
		if len(entries) > 0 {
			return false, errors.New("log collector state is incomplete; inspect the retained provider registration before retrying destroy")
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return hasApplicationRegistration(registrations, m), nil
}

func hasApplicationRegistration(registrations []Registration, m application.Manifest) bool {
	for _, registration := range registrations {
		if registration.Application == m.Name && registration.Environment == m.Environment {
			return true
		}
	}
	return false
}

func UnregisterApplicationAt(ctx context.Context, runtime Runtime, issuer serviceaccess.Issuer, dataDir, namespace string, m application.Manifest) error {
	p, err := PlacementForAt(dataDir, namespace, m)
	if err != nil || p.Scope == capability.ScopeExternal {
		return err
	}
	files := providerFiles(p)
	existing, err := readRegistrations(files.Registrations)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !hasApplicationRegistration(existing, m) {
		return nil
	}
	// Validate the real retained shared layout before removing this owner.
	// No registration/Compose/PKI change is allowed when sibling topology or
	// its external S3 provider is missing, ambiguous or incomplete.
	ha := false
	storageNetwork := ""
	config := lokiConfig()
	for _, registration := range existing {
		if p.Scope != capability.ScopeShared || (registration.Application == m.Name && registration.Environment == m.Environment) {
			continue
		}
		ha, err = retainedLokiHA(files, p)
		if err != nil {
			return err
		}
		if ha {
			storage, err := objectstorage.ExistingProviderFilesAt(dataDir, namespace)
			if err != nil {
				return fmt.Errorf("retained Loki HA storage: %w", err)
			}
			members, err := providertopology.ExistingMembers(storage.Compose, "seaweedfs-node")
			if err != nil || (members != 1 && (members < 3 || members%2 == 0)) {
				return errors.New("retained Loki HA storage member inventory is unverified")
			}
			if info, err := os.Lstat(storage.Env); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
				return errors.New("retained Loki HA storage requires protected regular environment state")
			}
			storageNetwork = storage.Network
			config = lokiHAConfig()
		}
		break
	}
	registrations, err := reconcileRegistrationAt(files.Registrations, m, namespace, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if p.Scope == capability.ScopeApplication || len(registrations) == 0 {
		return DestroyProviderAt(ctx, runtime, dataDir, namespace, m)
	}
	providerSources, err := providerLogSources(p, registrations, m.Environment)
	if err != nil {
		return err
	}
	platformSyslogPort := 0
	if logCollectionMode(runtime) == bhruntime.LogCollectionSyslog && hasPlatformProviderLogs(providerSources) {
		lokiPort, _ := persistedPort(files.Env, "BASEHARBOR_LOKI_PORT")
		platformSyslogPort, err = persistedOrAllocatedPort(files.Env, "BASEHARBOR_PLATFORM_PROVIDER_SYSLOG_PORT", append(syslogPorts(registrations), lokiPort)...)
		if err != nil {
			return err
		}
	}
	mode := logCollectionMode(runtime)
	journalMapping, err := journalGroupMappingForMode(string(mode))
	if err != nil {
		return err
	}
	accessPolicy, err := serviceaccess.Resolve(lokiAccessEnvironment(m, registrations), "loki", serviceaccess.AuthenticationMTLS)
	if err != nil {
		return err
	}
	accessFiles, err := ensureLokiGateway(ctx, issuer, accessPolicy, files.Dir, p, ha)
	if err != nil {
		return err
	}
	alloy := lokiAlloyConfigWithAccess(alloyConfigForModeSources(registrations, providerSources, mode, platformSyslogPort))
	if err := os.WriteFile(files.AlloyConfig, []byte(alloy), 0o644); err != nil {
		return err
	}
	if err := os.Chmod(files.AlloyConfig, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(files.LokiConfig, []byte(config), 0o644); err != nil {
		return err
	}
	if err := os.Chmod(files.LokiConfig, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(files.Compose, []byte(providerComposeYAMLForModeAndAccess(p, registrations, mode, accessFiles, platformSyslogPort, storageNetwork, journalMapping)), 0o600); err != nil {
		return err
	}
	if err := runtime.ConfigProject(ctx, p.Project, files.Compose, files.Env); err != nil {
		return err
	}
	previousCollector, err := lokiCollectorIdentity(ctx, runtime, p, true)
	if err != nil {
		return err
	}
	if err := runtime.UpProject(ctx, p.Project, files.Compose, files.Env); err != nil {
		return err
	}
	return reconcileLokiCollector(ctx, runtime, p, files, previousCollector)
}

func StopProvider(ctx context.Context, runtime Runtime, m application.Manifest) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return StopProviderAt(ctx, runtime, dataDir, "", m)
}

func StopProviderAt(ctx context.Context, runtime Runtime, dataDir, namespace string, m application.Manifest) error {
	p, err := PlacementForAt(dataDir, namespace, m)
	if err != nil || p.Scope != capability.ScopeApplication {
		return err
	}
	files, err := ExistingProviderFilesAt(dataDir, namespace, m)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return runtime.StopProject(ctx, p.Project, files.Compose, files.Env)
}

func DestroyProvider(ctx context.Context, runtime Runtime, m application.Manifest) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return DestroyProviderAt(ctx, runtime, dataDir, "", m)
}

func DestroyProviderAt(ctx context.Context, runtime Runtime, dataDir, namespace string, m application.Manifest) error {
	p, err := PlacementForAt(dataDir, namespace, m)
	if err != nil || p.Scope == capability.ScopeExternal {
		return err
	}
	files := providerFiles(p)
	if _, err := os.Stat(files.Compose); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := runtime.DestroyProject(ctx, p.Project, files.Compose, files.Env); err != nil {
		return err
	}
	_ = observability.Remove("loki:" + p.Project)
	return os.RemoveAll(p.Dir)
}

func ProviderEndpoint(files ProviderFiles) (string, error) {
	data, err := os.ReadFile(files.Env)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && key == "BASEHARBOR_LOKI_PORT" {
			port, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || port < 1 || port > 65535 {
				return "", errors.New("invalid Loki API port")
			}
			return fmt.Sprintf("https://127.0.0.1:%d", port), nil
		}
	}
	return "", errors.New("Loki API port is missing")
}

func lokiAccessEnvironment(m application.Manifest, registrations []Registration) string {
	managed := !lokiDevelopmentEnvironment(m.Environment)
	for _, registration := range registrations {
		if !lokiDevelopmentEnvironment(registration.Environment) {
			managed = true
			break
		}
	}
	if managed {
		return "prod"
	}
	return "dev"
}

func lokiDevelopmentEnvironment(environment string) bool {
	switch strings.ToLower(strings.TrimSpace(environment)) {
	case "dev", "development":
		return true
	default:
		return false
	}
}

// Match the internal URL host, TLS SNI and certificate SAN. The published
// consumer keeps its separately configured external hostname.
const lokiGatewayHost = "loki-gateway"

func lokiAccessSpec() serviceaccess.HTTPGatewaySpec {
	return serviceaccess.HTTPGatewaySpec{
		ServiceName:               "loki-access",
		Upstream:                  "https://loki:3100",
		PublishedPortEnv:          "BASEHARBOR_LOKI_PORT",
		ContainerPort:             8443,
		Networks:                  []string{"logs-internal", "logs-publish"},
		NetworkAliases:            []string{lokiGatewayHost},
		CertificateNames:          []string{lokiGatewayHost},
		UpstreamTrustFile:         "./members/gateway/ca.pem",
		UpstreamServerName:        "loki-member",
		UpstreamClientCertificate: "./members/gateway/client-cert.pem",
		UpstreamClientKey:         "./members/gateway/client-key.pem",
		RequireClient:             true,
		// Loki's provider-owned certificate authorizes ingestion, scoped queries,
		// build information and metrics, not cluster administration. Its native
		// control endpoints do not enforce this distinction (including in a
		// single-tenant deployment). Keep those handlers on the trusted member
		// network; neither the published proxy nor an authenticated consumer
		// may operate them. The generic gateway applies these as path prefixes
		// before forwarding, regardless of HTTP method.
		DenyPaths: []string{
			"/config", "/services", "/log_level", "/runtime_config", "/debug",
			"/flush", "/shutdown", "/ingester", "/ring", "/memberlist",
			"/distributor/ring", "/indexgateway/ring", "/ruler", "/compactor", "/scheduler/ring", "/query-scheduler/ring",
			"/loki/api/v1/delete", "/loki/api/v1/rules", "/api/prom/rules", "/api/v1/rules",
		},
		// /ready reflects cluster-wide module readiness and can become 503
		// transiently after a member loss even while this process can serve
		// queries. The frontend health check must only evict dead processes;
		// query/ingestion continuity is verified separately by the HA gate.
		HealthURI:    "/loki/api/v1/status/buildinfo",
		HealthStatus: http.StatusOK,
	}
}

// Loki members are not consumer endpoints. A distinct private trust domain is
// needed because a valid public consumer certificate must never grant direct
// access to native Loki administration. Reuse the existing local issuer and
// native TLS lifecycle; no new service and no changes to the public issuer.
func lokiGatewaySpecFor(placement Placement, ha bool) serviceaccess.HTTPGatewaySpec {
	spec := lokiAccessSpec()
	if ha {
		spec.Upstream = ""
		spec.Upstreams = []string{"https://loki-1:3100", "https://loki-2:3100", "https://loki-3:3100"}
		spec.NetworkAliases = append(spec.NetworkAliases, "loki")
		spec.CertificateNames = append(spec.CertificateNames, "loki")
		spec.HealthURI = "/ready"
	}
	if placement.Scope == capability.ScopeApplication {
		spec.ServiceName = "baseharbor-internal-loki-access"
	}
	return spec
}

func ensureLokiGateway(ctx context.Context, issuer serviceaccess.Issuer, policy serviceaccess.Policy, dir string, placement Placement, ha bool) (serviceaccess.HTTPGatewayFiles, error) {
	members := filepath.Join(dir, "members")
	if err := os.MkdirAll(members, 0o700); err != nil {
		return serviceaccess.HTTPGatewayFiles{}, err
	}
	if info, err := os.Lstat(members); err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return serviceaccess.HTTPGatewayFiles{}, errors.New("Loki member trust requires protected owner state")
	}
	issuerDir := filepath.Join(members, "issuer")
	// Never silently replace a lost internal trust root while retained member
	// certificates or projections still exist. The normal issuer checks
	// additionally reject partial or redirected authority files.
	for _, retained := range []string{"service-access", "server", "gateway"} {
		if _, err := os.Lstat(filepath.Join(members, retained)); err == nil {
			if _, err := os.Lstat(filepath.Join(issuerDir, "issuer.pem")); err != nil {
				return serviceaccess.HTTPGatewayFiles{}, errors.New("retained Loki member trust is incomplete; recover its private issuer before reconciliation")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return serviceaccess.HTTPGatewayFiles{}, err
		}
	}
	internal, err := serviceaccess.EnsureLocalIssuer(issuerDir)
	if err != nil {
		return serviceaccess.HTTPGatewayFiles{}, fmt.Errorf("ensure private Loki member issuer: %w", err)
	}
	memberPolicy := serviceaccess.Policy{Environment: policy.Environment, Provider: "loki-member", ServerName: "loki-member", TLSRequired: true, Authentication: serviceaccess.AuthenticationMTLS, AuthenticationRequired: true, PKISource: serviceaccess.PKIManagedLocal}
	material, err := serviceaccess.EnsureNativeTLS(ctx, internal, memberPolicy, members, "loki", "loki-1", "loki-2", "loki-3")
	if err != nil {
		return serviceaccess.HTTPGatewayFiles{}, fmt.Errorf("ensure Loki member identity: %w", err)
	}
	// Never mount the issuer private key, the gateway client key in a member,
	// or the server private key in the gateway. Both mounted projections are
	// derived from owner-only PKI and are restricted to the precise consumer.
	if err := projectLokiAccess(filepath.Join(members, "server"), map[string]string{"ca.pem": material.Material.CA, "server.pem": material.Material.ServerCertificate, "server-key.pem": material.Material.ServerKey}); err != nil {
		return serviceaccess.HTTPGatewayFiles{}, err
	}
	gateway := filepath.Join(members, "gateway")
	if err := projectLokiAccess(gateway, map[string]string{"ca.pem": material.Material.CA, "client-cert.pem": material.Material.ClientCertificate, "client-key.pem": material.Material.ClientKey}); err != nil {
		return serviceaccess.HTTPGatewayFiles{}, err
	}
	spec := lokiGatewaySpecFor(placement, ha)
	spec.UpstreamTrustFile = filepath.Join(gateway, "ca.pem")
	spec.UpstreamClientCertificate = filepath.Join(gateway, "client-cert.pem")
	spec.UpstreamClientKey = filepath.Join(gateway, "client-key.pem")
	access, err := serviceaccess.EnsureHTTPGateway(ctx, issuer, policy, dir, spec)
	if err != nil {
		return serviceaccess.HTTPGatewayFiles{}, err
	}
	// Caddy enforces Host/SNI equality when client authentication is enabled.
	// Verify the actual frontend leaf covers the internal gateway URL; a
	// static/external certificate without this SAN must not trigger a trust
	// bypass or leave Alloy silently discarding every log with HTTP 421.
	data, err := os.ReadFile(access.Material.ServerCertificate)
	if err != nil {
		return serviceaccess.HTTPGatewayFiles{}, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return serviceaccess.HTTPGatewayFiles{}, errors.New("Loki gateway server certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return serviceaccess.HTTPGatewayFiles{}, err
	}
	if err := cert.VerifyHostname(lokiGatewayHost); err != nil {
		return serviceaccess.HTTPGatewayFiles{}, fmt.Errorf("Loki gateway certificate requires internal SAN %s: %w", lokiGatewayHost, err)
	}
	if err := projectLokiAccess(filepath.Join(dir, "collector-access"), map[string]string{"ca.pem": access.Material.CA, "client-cert.pem": access.Material.ClientCertificate, "client-key.pem": access.Material.ClientKey}); err != nil {
		return serviceaccess.HTTPGatewayFiles{}, err
	}
	return access, nil
}

// Each projection is a directory bind mount; atomically replace its own
// regular files so a live certificate reload never observes a partial file.
func projectLokiAccess(dir string, sources map[string]string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return errors.New("Loki runtime PKI projection is not a regular directory")
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if _, ok := sources[entry.Name()]; !ok || !entry.Type().IsRegular() {
			return errors.New("unexpected Loki runtime PKI projection entry")
		}
	}
	for name, source := range sources {
		data, err := os.ReadFile(source)
		if err != nil {
			return fmt.Errorf("read Loki runtime PKI %s: %w", name, err)
		}
		temp, err := os.CreateTemp(dir, ".project-")
		if err != nil {
			return err
		}
		path := temp.Name()
		if err := temp.Close(); err != nil {
			_ = os.Remove(path)
			return err
		}
		if err := bhruntime.WriteContainerReadableProjection(path, data); err != nil {
			_ = os.Remove(path)
			return err
		}
		if err := os.Rename(path, filepath.Join(dir, name)); err != nil {
			_ = os.Remove(path)
			return err
		}
	}
	return nil
}

// Maintenance follows the protected retained topology, not a departing
// application's current HA flag. Ambiguous or partial state fails closed.
func retainedLokiHA(files ProviderFiles, placement Placement) (bool, error) {
	services, err := providertopology.ServiceNames(files.Compose)
	if err != nil {
		return false, err
	}
	single := "loki"
	if placement.Scope == capability.ScopeApplication {
		single = "baseharbor-internal-loki"
	}
	_, hasSingle := services[single]
	memberCount := 0
	for name := range services {
		switch name {
		case "loki", "baseharbor-internal-loki":
			if name != single {
				return false, errors.New("retained Loki topology has a foreign single member")
			}
		case "loki-1", "loki-2", "loki-3":
			memberCount++
		default:
			if strings.HasPrefix(name, "loki-") && name != "loki-access" {
				return false, errors.New("retained Loki topology has an unknown member")
			}
		}
	}
	if hasSingle && memberCount == 0 {
		return false, nil
	}
	if !hasSingle && memberCount == 3 {
		return true, nil
	}
	return false, errors.New("retained Loki topology has incomplete or ambiguous member inventory")
}

// Podman journald has no per-application published syslog port. A changed
// collection graph can retain an identical container definition; starting the
// project does not reload a live Alloy process. Reconcile only the actual
// managed collector's loopback reload endpoint and record verified applied
// config identity, never a project/member restart or a published control API.
type lokiCollectorRuntime interface {
	ListRuntimeContainers(context.Context) ([]bhruntime.RuntimeContainer, error)
	ExecProject(context.Context, string, string, string, string, ...string) (string, error)
}

type lokiCollectorReceipt struct {
	Version     int    `json:"version"`
	Digest      string `json:"config_sha256"`
	ContainerID string `json:"container_id"`
}

func lokiCollectorService(placement Placement) string {
	if placement.Scope == capability.ScopeApplication {
		return "baseharbor-internal-alloy"
	}
	return "alloy"
}

func lokiCollectorIdentity(ctx context.Context, runtime Runtime, placement Placement, allowAbsent bool) (string, error) {
	native, ok := runtime.(lokiCollectorRuntime)
	if !ok {
		return "", errors.New("managed Loki collector reload requires exact runtime inventory and service execution")
	}
	rows, err := native.ListRuntimeContainers(ctx)
	if err != nil {
		return "", err
	}
	service := lokiCollectorService(placement)
	id := ""
	for _, row := range rows {
		if row.Project != placement.Project || row.Service != service || !row.Running {
			continue
		}
		if id != "" || row.ID == "" {
			return "", errors.New("Loki collector running identity is ambiguous")
		}
		id = row.ID
	}
	if id == "" && !allowAbsent {
		return "", errors.New("exact managed Loki collector is not running")
	}
	return id, nil
}

func reconcileLokiCollector(ctx context.Context, runtime Runtime, placement Placement, files ProviderFiles, previousID string) error {
	native, ok := runtime.(lokiCollectorRuntime)
	if !ok {
		return errors.New("managed Loki collector reload requires exact runtime inventory and service execution")
	}
	service := lokiCollectorService(placement)
	config, err := os.ReadFile(files.AlloyConfig)
	if err != nil {
		return err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(config))
	id, err := lokiCollectorIdentity(ctx, runtime, placement, false)
	if err != nil {
		return err
	}
	verifyMounted := func() error {
		out, err := native.ExecProject(ctx, placement.Project, files.Compose, files.Env, service, "sha256sum", "/etc/alloy/config.alloy")
		if err != nil {
			return fmt.Errorf("verify mounted Loki collector config: %w", err)
		}
		fields := strings.Fields(out)
		if len(fields) != 2 || fields[0] != digest || fields[1] != "/etc/alloy/config.alloy" {
			return errors.New("mounted Loki collector config does not match rendered digest")
		}
		return nil
	}
	if err := verifyMounted(); err != nil {
		return err
	}
	// Docker can actually replace the collector when its syslog ports change.
	// A new exact container has already loaded the mounted current config on
	// startup; reloading it again can interrupt real TCP syslog delivery.
	// Podman retains a running container with the same ID when journald's
	// registration-only graph changes, and that needs explicit reload.
	fresh := previousID != id
	path := filepath.Join(files.Dir, "collector-config-applied.json")
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			return errors.New("Loki collector applied receipt requires protected regular state")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var receipt lokiCollectorReceipt
		if err := json.Unmarshal(data, &receipt); err != nil || receipt.Version != 1 || len(receipt.Digest) != 64 || receipt.ContainerID == "" {
			return errors.New("invalid retained Loki collector applied receipt")
		}
		if !fresh && receipt.Digest == digest && receipt.ContainerID == id {
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// The pinned Alloy image provides bash, not curl/wget. Its own loopback
	// /-/ready confirms fresh initial graph load; /-/reload applies changed
	// graph to an existing collector. Only read-only readiness or a failed
	// connect (prior to sending the POST) may be retried during startup.
	const request = `set -eu
read -r mounted _ < <(sha256sum /etc/alloy/config.alloy)
if [ "$mounted" != "$1" ]; then echo CONFIG_MISMATCH; exit 0; fi
if ! { exec 3<>/dev/tcp/127.0.0.1/12345; } 2>/dev/null; then echo NOT_READY; exit 0; fi
case "$2" in
  ready) printf 'GET /-/ready HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n' >&3 ;;
  reload) printf 'POST /-/reload HTTP/1.1\r\nHost: localhost\r\nContent-Length: 0\r\nConnection: close\r\n\r\n' >&3 ;;
  *) exit 2 ;;
esac
if ! IFS= read -r -t 5 status <&3; then echo UNKNOWN_RESPONSE; exit 0; fi
printf '%s\n' "$status"`
	operation := "reload"
	if fresh {
		operation = "ready"
	}
	reloadCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		out, err := native.ExecProject(reloadCtx, placement.Project, files.Compose, files.Env, service, "/bin/bash", "-c", request, "collector", digest, operation)
		if err != nil {
			return fmt.Errorf("verify exact Loki collector %s: %w", operation, err)
		}
		status := strings.TrimSpace(out)
		parts := strings.Fields(status)
		if status == "NOT_READY" || (fresh && (status == "UNKNOWN_RESPONSE" || (len(parts) >= 2 && parts[1] == "503"))) {
			select {
			case <-reloadCtx.Done():
				return fmt.Errorf("Loki collector %s unavailable: %w", operation, reloadCtx.Err())
			case <-time.After(time.Second):
				continue
			}
		}
		if len(parts) < 2 || (parts[0] != "HTTP/1.1" && parts[0] != "HTTP/1.0") || parts[1] != "200" {
			return fmt.Errorf("Loki collector config %s not verified: %s", operation, status)
		}
		break
	}
	if err := verifyMounted(); err != nil {
		return err
	}
	current, err := os.ReadFile(files.AlloyConfig)
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(current)) != digest {
		return errors.New("Loki collector rendered config changed during reload")
	}
	currentID, err := lokiCollectorIdentity(ctx, runtime, placement, false)
	if err != nil {
		return err
	}
	if currentID != id {
		return errors.New("Loki collector identity changed during reload")
	}
	data, err := json.Marshal(lokiCollectorReceipt{Version: 1, Digest: digest, ContainerID: id})
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(files.Dir, ".collector-applied-")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if _, err := temp.Write(append(data, '\n')); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
