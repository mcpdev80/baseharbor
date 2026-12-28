package logs

import (
	"context"
	"errors"
	"fmt"
	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/objectstorage"
	"github.com/mcpdev80/baseharbor/internal/providertopology"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
	"os"
	"path/filepath"
	"strings"
)

const (
	providerProject      = "baseharbor-logs"
	workloadOverrideName = "workload.logging.override.yaml"
	providerOverrideName = "provider.logging.override.yaml"
)

type Placement struct {
	Scope            capability.ProviderScope
	Project          string
	Network          string
	Dir              string
	LokiVolume       string
	SharingBoundary  string
	OwnerApplication string
}

type Registration struct {
	Application        string `json:"application"`
	Environment        string `json:"environment"`
	Namespace          string `json:"namespace,omitempty"`
	SyslogPort         int    `json:"syslog_port"`
	ProviderSyslogPort int    `json:"provider_syslog_port"`
}

type ProviderFiles struct {
	Dir           string
	Compose       string
	Env           string
	LokiConfig    string
	AlloyConfig   string
	Registrations string
}

func PlacementFor(m application.Manifest) (Placement, error) {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return Placement{}, err
	}
	return PlacementForAt(dataDir, "", m)
}

func PlacementForAt(dataDir, namespace string, m application.Manifest) (Placement, error) {
	p, err := application.ResolveProviderPlacement(m, capability.ProviderLoki)
	if err != nil {
		return Placement{}, err
	}
	return retainedPlacementIdentityAt(dataDir, namespace, m, p)
}

func retainedPlacementIdentityAt(dataDir, namespace string, m application.Manifest, p capability.ProviderPlacement) (Placement, error) {
	namespace = strings.TrimSpace(strings.ReplaceAll(namespace, ".", "-"))
	prefix := ""
	if namespace != "" {
		prefix = namespace + "-"
	}
	switch p.Scope {
	case capability.ScopeShared:
		if err := bhruntime.CheckSharedProviderIdentity(dataDir, "loki"); err != nil {
			return Placement{}, err
		}
		project := bhruntime.SharedProjectName(namespace)
		dir := filepath.Join(filepath.Clean(dataDir), "providers", "loki", "shared")
		lokiVolume := "baseharbor-loki-data"
		legacyProject := providerProject
		if prefix != "" {
			legacyProject = "baseharbor-logs-" + strings.TrimSuffix(prefix, "-")
		}
		network := legacyProject + "-internal"
		return Placement{Scope: p.Scope, Project: project, Network: network, Dir: dir, LokiVolume: lokiVolume, SharingBoundary: p.SharingBoundary}, nil
	case capability.ScopeApplication:
		suffix := prefix + m.Name + "-" + m.Environment
		project := bhruntime.ApplicationProjectName(namespace, m.Name, m.Environment)
		return Placement{
			Scope:            p.Scope,
			Project:          project,
			Network:          project + "-internal",
			Dir:              filepath.Join(filepath.Clean(dataDir), "providers", "loki", "applications", m.Name, m.Environment),
			LokiVolume:       "baseharbor-loki-data-" + suffix,
			OwnerApplication: m.Name,
		}, nil
	case capability.ScopeExternal:
		return Placement{Scope: p.Scope}, nil
	default:
		return Placement{}, fmt.Errorf("unsupported Loki provider scope %q", p.Scope)
	}
}

func providerFiles(p Placement) ProviderFiles {
	return ProviderFiles{
		Dir:           p.Dir,
		Compose:       filepath.Join(p.Dir, "compose.yaml"),
		Env:           filepath.Join(p.Dir, "runtime.env"),
		LokiConfig:    filepath.Join(p.Dir, "loki.yaml"),
		AlloyConfig:   filepath.Join(p.Dir, "config.alloy"),
		Registrations: filepath.Join(p.Dir, "registrations.json"),
	}
}

func EnsureProviderFiles(ctx context.Context, issuer serviceaccess.Issuer, m application.Manifest) (ProviderFiles, error) {
	return EnsureProviderFilesForMode(ctx, issuer, m, bhruntime.LogCollectionSyslog)
}

func EnsureProviderFilesForMode(ctx context.Context, issuer serviceaccess.Issuer, m application.Manifest, mode bhruntime.LogCollectionMode) (ProviderFiles, error) {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return ProviderFiles{}, err
	}
	return EnsureProviderFilesForModeAt(ctx, issuer, dataDir, "", m, mode)
}

func EnsureProviderFilesForModeAt(ctx context.Context, issuer serviceaccess.Issuer, dataDir, namespace string, m application.Manifest, mode bhruntime.LogCollectionMode) (ProviderFiles, error) {
	return ensureProviderFilesForModeAt(ctx, issuer, dataDir, namespace, m, mode, nil)
}

func ensureProviderFilesForModeAt(ctx context.Context, issuer serviceaccess.Issuer, dataDir, namespace string, m application.Manifest, mode bhruntime.LogCollectionMode, storage *objectstorage.PlatformBucket) (ProviderFiles, error) {
	journalMapping, err := journalGroupMappingForMode(string(mode))
	if err != nil {
		return ProviderFiles{}, err
	}
	if application.ComponentHA(m, "logs") && storage == nil {
		return ProviderFiles{}, errors.New("Loki HA requires an explicitly prepared object-storage binding")
	}
	p, err := PlacementForAt(dataDir, namespace, m)
	if err != nil {
		return ProviderFiles{}, err
	}
	if p.Scope == capability.ScopeExternal {
		return ProviderFiles{}, errors.New("external Loki provider has no BaseHarbor-owned provider files")
	}
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return ProviderFiles{}, err
	}
	if err := os.Chmod(p.Dir, 0o700); err != nil {
		return ProviderFiles{}, err
	}
	files := providerFiles(p)
	single := "loki"
	if p.Scope == capability.ScopeApplication {
		single = "baseharbor-internal-loki"
	}
	if err := providertopology.RequireVariant(files.Compose, single, "loki-1", application.ComponentHA(m, "logs")); err != nil {
		return ProviderFiles{}, err
	}
	req := application.AvailabilityIntent(m).Resolve("logs")
	if req.Instances > 0 && ((req.HA && req.Instances != 3) || (!req.HA && req.Instances != 1)) {
		return ProviderFiles{}, errors.New("Loki native topology cannot satisfy the requested instance override")
	}
	var reservedPorts []int
	for _, key := range []string{"BASEHARBOR_LOKI_PORT", "BASEHARBOR_PLATFORM_PROVIDER_SYSLOG_PORT"} {
		if port, err := persistedPort(files.Env, key); err == nil {
			reservedPorts = append(reservedPorts, port)
		}
	}
	registrations, err := reconcileRegistrationAt(files.Registrations, m, namespace, true, reservedPorts...)
	if err != nil {
		return ProviderFiles{}, err
	}
	providerSources, err := providerLogSources(p, registrations, m.Environment)
	if err != nil {
		return ProviderFiles{}, err
	}
	allocatedPorts := append(syslogPorts(registrations), reservedPorts...)
	lokiPort, err := persistedOrAllocatedPort(files.Env, "BASEHARBOR_LOKI_PORT", allocatedPorts...)
	if err != nil {
		return ProviderFiles{}, err
	}
	platformSyslogPort := 0
	if mode == bhruntime.LogCollectionSyslog && hasPlatformProviderLogs(providerSources) {
		platformSyslogPort, err = persistedOrAllocatedPort(files.Env, "BASEHARBOR_PLATFORM_PROVIDER_SYSLOG_PORT", append(allocatedPorts, lokiPort)...)
		if err != nil {
			return ProviderFiles{}, err
		}
	}
	var env strings.Builder
	fmt.Fprintf(&env, "BASEHARBOR_LOKI_PORT=%d\n", lokiPort)
	if platformSyslogPort > 0 {
		fmt.Fprintf(&env, "BASEHARBOR_PLATFORM_PROVIDER_SYSLOG_PORT=%d\n", platformSyslogPort)
	}
	config := lokiConfig()
	storageNetwork := ""
	if storage != nil {
		// Loki HA members join the provider's internal network only, so they
		// resolve the S3 gateway by its Compose service name there. The shared
		// object-storage network is deliberately not joined (see render.go):
		// the gateway certificate covers this service name through
		// serviceaccess.HTTPGatewaySpec.ServiceName, so the TLS identity and
		// trust bundle are unchanged.
		endpoint := strings.TrimPrefix(storage.Endpoint, "https://")
		endpoint = strings.Replace(endpoint, "seaweedfs:", "seaweedfs-access:", 1)
		fmt.Fprintf(&env, "BASEHARBOR_LOKI_S3_ENDPOINT=%s\n", endpoint)
		fmt.Fprintf(&env, "BASEHARBOR_LOKI_S3_BUCKET=%s\n", storage.Name)
		fmt.Fprintf(&env, "BASEHARBOR_LOKI_S3_ACCESS_KEY_ID=%s\n", storage.AccessKeyID)
		fmt.Fprintf(&env, "BASEHARBOR_LOKI_S3_SECRET_ACCESS_KEY=%s\n", storage.SecretAccessKey)
		trust, err := os.ReadFile(storage.TrustBundle)
		if err != nil {
			return ProviderFiles{}, fmt.Errorf("read Loki object-storage trust bundle: %w", err)
		}
		if err := bhruntime.WriteContainerReadableProjection(filepath.Join(files.Dir, "object-storage-ca.pem"), trust); err != nil {
			return ProviderFiles{}, fmt.Errorf("project Loki object-storage trust bundle: %w", err)
		}
		config = lokiHAConfig()
		storageNetwork = storage.Network
	}
	if err := os.WriteFile(files.Env, []byte(env.String()), 0o600); err != nil {
		return ProviderFiles{}, err
	}
	if err := os.WriteFile(files.LokiConfig, []byte(config), 0o644); err != nil {
		return ProviderFiles{}, err
	}
	if err := os.Chmod(files.LokiConfig, 0o644); err != nil {
		return ProviderFiles{}, err
	}
	alloy := alloyConfigForModeSources(registrations, providerSources, mode, platformSyslogPort)
	if err := os.WriteFile(files.AlloyConfig, []byte(alloy), 0o644); err != nil {
		return ProviderFiles{}, err
	}
	if err := os.Chmod(files.AlloyConfig, 0o644); err != nil {
		return ProviderFiles{}, err
	}
	accessPolicy, err := serviceaccess.Resolve(lokiAccessEnvironment(m, registrations), "loki", serviceaccess.AuthenticationMTLS)
	if err != nil {
		return ProviderFiles{}, err
	}
	accessSpec := lokiAccessSpec()
	if storage != nil {
		accessSpec.HealthURI = "/ready"
		accessSpec.Upstream = ""
		accessSpec.Upstreams = []string{"http://loki-1:3100", "http://loki-2:3100", "http://loki-3:3100"}
		accessSpec.NetworkAliases = []string{"loki"}
		accessSpec.CertificateNames = []string{"loki"}
	}
	if p.Scope == capability.ScopeApplication {
		accessSpec.ServiceName = "baseharbor-internal-loki-access"
	}
	accessFiles, err := serviceaccess.EnsureHTTPGateway(ctx, issuer, accessPolicy, files.Dir, accessSpec)
	if err != nil {
		return ProviderFiles{}, err
	}
	if storage != nil {
		alloy = lokiHAAlloyConfig(alloy, accessPolicy.AuthenticationRequired && accessPolicy.Authentication == serviceaccess.AuthenticationMTLS)
		if err := os.WriteFile(files.AlloyConfig, []byte(alloy), 0o644); err != nil {
			return ProviderFiles{}, err
		}
	}
	if err := os.WriteFile(files.Compose, []byte(providerComposeYAMLForModeAndAccess(p, registrations, mode, accessFiles, platformSyslogPort, storageNetwork, journalMapping)), 0o600); err != nil {
		return ProviderFiles{}, err
	}
	return files, nil
}

func ExistingProviderFiles(m application.Manifest) (ProviderFiles, error) {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return ProviderFiles{}, err
	}
	return ExistingProviderFilesAt(dataDir, "", m)
}

func ExistingProviderFilesAt(dataDir, namespace string, m application.Manifest) (ProviderFiles, error) {
	p, err := PlacementForAt(dataDir, namespace, m)
	if err != nil {
		return ProviderFiles{}, err
	}
	if p.Scope == capability.ScopeExternal {
		return ProviderFiles{}, errors.New("external Loki provider has no BaseHarbor-owned provider files")
	}
	files := providerFiles(p)
	for _, path := range []string{files.Compose, files.Env, files.LokiConfig, files.AlloyConfig, files.Registrations} {
		if _, err := os.Stat(path); err != nil {
			return ProviderFiles{}, err
		}
	}
	return files, nil
}
