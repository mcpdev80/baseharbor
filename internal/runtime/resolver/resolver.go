package resolver

import (
	"context"
	"fmt"

	dockerprovider "github.com/mcpdev80/baseharbor/internal/providers/runtime/docker"
	podmanprovider "github.com/mcpdev80/baseharbor/internal/providers/runtime/podman"
	runtimecontract "github.com/mcpdev80/baseharbor/internal/runtime/contract"
)

var registry = mustRegistry(
	runtimecontract.ProviderRegistration{
		Descriptor: dockerprovider.Descriptor(),
		Factory: func(ctx context.Context) (runtimecontract.Provider, error) {
			return dockerprovider.New(ctx)
		},
	},
	runtimecontract.ProviderRegistration{
		Descriptor: podmanprovider.Descriptor(),
		Factory: func(ctx context.Context) (runtimecontract.Provider, error) {
			return podmanprovider.New(ctx)
		},
	},
)

func mustRegistry(registrations ...runtimecontract.ProviderRegistration) *runtimecontract.ProviderRegistry {
	registry, err := runtimecontract.NewProviderRegistry(registrations...)
	if err != nil {
		panic(err)
	}
	return registry
}

func Descriptor(kind runtimecontract.ProviderKind) (runtimecontract.ProviderDescriptor, error) {
	return registry.Descriptor(kind)
}

func Provider(ctx context.Context, kind runtimecontract.ProviderKind) (runtimecontract.Provider, error) {
	return registry.Resolve(ctx, kind)
}

func RuntimeProvider(ctx context.Context, kind runtimecontract.ProviderKind) (runtimecontract.RuntimeProvider, error) {
	return registry.ResolveRuntimeProvider(ctx, kind)
}

func DefaultRuntimeProvider(ctx context.Context) (runtimecontract.RuntimeProvider, error) {
	return RuntimeProvider(ctx, runtimecontract.ProviderDocker)
}

// AdditionalProjectContainerResources returns names added by the native
// renderer beyond the canonical Compose inventory. A foreign container at
// one of these names need not carry the project's ownership labels.
func AdditionalProjectContainerResources(kind runtimecontract.ProviderKind, compose, env, project string, services []string) ([]runtimecontract.ProjectResource, error) {
	if kind != runtimecontract.ProviderPodman {
		return nil, nil
	}
	rendered, err := podmanprovider.RenderComposeProjectQuadlets(compose, env, project, services...)
	if err != nil {
		return nil, err
	}
	resources := make([]runtimecontract.ProjectResource, 0, len(services))
	for _, service := range services {
		name := rendered.Containers[service]
		if name == "" {
			return nil, fmt.Errorf("no native container was rendered for %q", service)
		}
		resources = append(resources, runtimecontract.ProjectResource{Kind: "container", Name: name})
	}
	return resources, nil
}
