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
		gatewayFiles := serviceaccess.HTTPGatewayFiles{Caddyfile: "./service-access/Caddyfile", Material: serviceaccess.TLSMaterial{CA: "./service-access/runtime/ca.pem", ServerCertificate: "./service-access/runtime/server.pem", ServerKey: "./service-access/runtime/server-key.pem"}}
		canonical = providerComposeYAMLWithTraceNetworkAndNativeTLSAndGateway(traceNetwork, memberTLS, gatewayFiles, files.Network, members, true)
	} else {
		canonical = providerComposeYAMLWithTraceNetworkAndNativeTLS(traceNetwork, memberTLS, files.Network, members, true)
	}
	resources, err := bhruntime.ExistingCanonicalProjectInventory(files.Project, files.Compose, canonical, files.Env)
	return files, resources, err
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
