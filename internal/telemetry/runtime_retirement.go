package telemetry

import (
	"context"
	"path/filepath"

	"github.com/mcpdev80/baseharbor/internal/providertopology"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

// traceNetwork is the retained selected consumer binding, not a network
// discovered/adopted from arbitrary native labels or a modified Compose file.
func ExistingRuntimeInventoryAt(dataDir, namespace, traceNetwork string) (ProviderFiles, []bhruntime.ProjectResource, error) {
	files, err := ExistingProviderFilesAt(dataDir, namespace)
	if err != nil {
		return files, nil, err
	}
	members, err := providertopology.ResolveMembers(files.Compose, "otel-collector", 2)
	if err != nil {
		return files, nil, err
	}

	// Try the new native TLS layout first (current code).
	// Reconstruct member TLS material path for native TLS inventory.
	memberTLS := serviceaccess.NativeTLSFiles{
		Dir: filepath.Join(files.Dir, "members", "service-access"),
		Material: serviceaccess.TLSMaterial{
			ServerName:        "otel-collector",
			ServerCertificate: filepath.Join(files.Dir, "members", "service-access", "runtime", "server.pem"),
		},
	}

	// Use correct renderer based on member count.
	var canonical string
	if members > 1 {
		// Resolve the member PKI so the spec upstream paths are available for the
		// canonical renderer. The existing state on disk is used — no new PKI is
		// generated.
		_, material, err := managedOTLSTLSMaterial("test", files)
		if err != nil {
			return files, nil, err
		}
		gatewaySpec := serviceaccess.HTTPGatewaySpec{
			ServiceName:               managedOTLPGatewayService,
			Upstreams:                 collectorUpstreams(members),
			PublishedPortEnv:          "BASEHARBOR_OTLP_PORT",
			ContainerPort:             managedOTLPContainerPort,
			Networks:                  []string{"telemetry"},
			NetworkAliases:            []string{ManagedOTLSServerName},
			RequireClient:             true,
			UpstreamTrustFile:         material.CA,
			UpstreamServerName:        ManagedOTLSServerName,
			UpstreamClientCertificate: material.ClientCertificate,
			UpstreamClientKey:         material.ClientKey,
		}
		// Read the existing Caddyfile and material projection that EnsureProviderFiles
		// created, so the canonical renderer matches the actual compose. The gateway
		// owns its own state tree beside members/, never the member tree.
		gatewayDir := managedOTLPGatewayDir(files.Dir)
		gatewayFiles := serviceaccess.HTTPGatewayFiles{
			Dir:         gatewayDir,
			ProviderDir: files.Dir,
			Caddyfile:   filepath.Join(gatewayDir, "config", "Caddyfile"),
			Material: serviceaccess.TLSMaterial{
				CA:                filepath.Join(gatewayDir, "runtime", "ca.pem"),
				ServerCertificate: filepath.Join(gatewayDir, "runtime", "server.pem"),
				ServerKey:         filepath.Join(gatewayDir, "runtime", "server-key.pem"),
				ClientCertificate: filepath.Join(gatewayDir, "runtime", "client-cert.pem"),
				ClientKey:         filepath.Join(gatewayDir, "runtime", "client-key.pem"),
			},
		}
		canonical = providerComposeYAMLWithTraceNetworkAndNativeTLSAndGateway(traceNetwork, memberTLS, gatewayFiles, files.Network, members, gatewaySpec)
	} else {
		canonical = providerComposeYAMLWithTraceNetworkAndNativeTLS(traceNetwork, memberTLS, files.Network, members, true)
	}

	// Try inventory with the new layout first.
	resources, err := bhruntime.ExistingCanonicalProjectInventory(files.Project, files.Compose, canonical, files.Env)
	if err == nil {
		return files, resources, nil
	}

	// If the new layout doesn't match, try the old gateway-based layout
	// (from develop before native TLS migration). This allows existing
	// installations to be recognized and retired properly.
	legacyDir := filepath.Join(files.Dir, "service-access")
	legacyAccess := serviceaccess.HTTPGatewayFiles{
		Dir:       legacyDir,
		Caddyfile: filepath.Join(legacyDir, "config", "Caddyfile"),
		Material: serviceaccess.TLSMaterial{
			ServerName:        "otel-collector",
			ServerCertificate: filepath.Join(legacyDir, "runtime", "server.pem"),
		},
	}
	legacyCanonical := providerComposeYAMLWithTraceNetworkAndAccessForNetwork(traceNetwork, legacyAccess, files.Network, members)

	resources, err = bhruntime.ExistingCanonicalProjectInventory(files.Project, files.Compose, legacyCanonical, files.Env)
	if err != nil {
		// Neither layout matches; return the original error from the new layout check.
		return files, nil, err
	}

	return files, resources, nil
}

// Shared Core project siblings and attached consumer networks are not removal
// targets. Data/configuration/TLS and registration owners remain for re-add.
func RetireRuntimeAt(ctx context.Context, provider bhruntime.RuntimeServiceRetirementProvider, dataDir, namespace, traceNetwork string) (bhruntime.RuntimeRetirement, error) {
	files, resources, err := ExistingRuntimeInventoryAt(dataDir, namespace, traceNetwork)
	if err != nil {
		return bhruntime.RuntimeRetirement{}, err
	}
	selected := []bhruntime.ProjectResource{}
	for _, resource := range resources {
		if resource.Kind == "container" {
			selected = append(selected, resource)
		}
	}
	return bhruntime.RetireOwnedServices(ctx, provider, files.Project, resources, selected)
}
