package docker

import (
	"context"
	"os/exec"

	"github.com/mcpdev80/baseharbor/internal/availability"
	"github.com/mcpdev80/baseharbor/internal/hostplatform"

	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	runtimecontract "github.com/mcpdev80/baseharbor/internal/runtime/contract"
)

type Provider struct{ bhruntime.Compose }

var capabilities = runtimecontract.ProviderCapabilities{
	WorkloadLifecycle: true,
	ServiceExec:       true,
	PublishedPorts:    true,
	ResourceOwnership: true,
}

func New(ctx context.Context) (*Provider, error) {
	path, err := exec.LookPath("docker")
	if err != nil {
		return nil, bhruntime.ErrRuntimeNotFound
	}
	cmd := exec.CommandContext(ctx, path, "compose", "version")
	if err := cmd.Run(); err != nil {
		return nil, bhruntime.ErrRuntimeNotFound
	}
	engine, err := bhruntime.ResolveDockerEngine(ctx, path)
	if err != nil {
		return nil, err
	}
	// A verified Desktop VM endpoint must carry a passing vm-isolation proof
	// before the runtime provider adopts it as an isolated runtime (D1/D2).
	// resolveDockerEngine already fails closed for a Desktop VM without a
	// passing proof; a nil proof on a verified endpoint means the endpoint
	// is not a vm-isolated Desktop VM and cannot be adopted here.
	if engine.VMIsolation == nil {
		return nil, hostplatform.NewUnsupported("docker.desktop.vm.isolation",
			"the selected Docker endpoint is not a vm-isolated Desktop VM",
			"verify Docker Desktop is running and its VM owns the selected endpoint",
			"activate the Docker Desktop VM and select its verified endpoint")
	}
	return &Provider{Compose: bhruntime.NewDockerCLIBackend(path, engine)}, nil
}

func Descriptor() runtimecontract.ProviderDescriptor {
	return runtimecontract.ProviderDescriptor{
		Kind:            runtimecontract.ProviderDocker,
		ContractVersion: runtimecontract.RuntimeProviderContractVersion,
		ProviderVersion: "0.4.17",
		Standards:       []string{"OCI Image Specification", "OCI Distribution Specification", "OCI Runtime Specification", "Compose Specification"},
		WorkloadSources: []string{"compose-spec"},
		Realization:     "docker-compose",
		Capabilities:    capabilities,
		Availability:    availability.Support{Level: availability.Unsupported, Limits: "Docker Compose reference runtime does not provide verified HA workload orchestration"},
	}
}

func (p Provider) Kind() runtimecontract.ProviderKind                 { return runtimecontract.ProviderDocker }
func (p Provider) Descriptor() runtimecontract.ProviderDescriptor     { return Descriptor() }
func (p Provider) Capabilities() runtimecontract.ProviderCapabilities { return capabilities }
func (p Provider) PreferredLocalHTTPSPort() int                       { return 443 }

var _ runtimecontract.RuntimeProvider = (*Provider)(nil)
