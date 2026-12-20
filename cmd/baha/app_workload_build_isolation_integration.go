package main

import (
	"context"

	"github.com/mcpdev80/baseharbor/internal/runtime"
)

// buildProviderWithCredentialValues is an optional interface that providers
// can implement to receive additional credential values for build-error
// scrubbing (card 0429-032, runtime secret isolation). This allows providers
// to redact workload-only credential values that were collected from
// secrets.required/secrets.optional names carrying no detectable marker.
type buildProviderWithCredentialValues interface {
	BuildProjectFilesSelectedProgressWithCredentialValues(
		ctx context.Context,
		project, workdir string,
		environment map[string]string,
		services []string,
		onProgress func(string),
		credentialValues []string,
		composeFiles ...string,
	) error
}

// buildProjectFilesWithCredentialValues calls BuildProjectFilesSelectedProgress
// on the provider, passing additional credential values if the provider supports
// it. If the provider does not implement the extended interface, it falls back
// to the standard BuildProjectFilesSelectedProgress method.
func buildProjectFilesWithCredentialValues(
	ctx context.Context,
	provider runtime.RuntimeProvider,
	project, workdir string,
	environment map[string]string,
	services []string,
	onProgress func(string),
	credentialValues []string,
	composeFiles ...string,
) error {
	// Try the extended interface first
	if extended, ok := provider.(buildProviderWithCredentialValues); ok {
		return extended.BuildProjectFilesSelectedProgressWithCredentialValues(
			ctx, project, workdir, environment, services, onProgress, credentialValues, composeFiles...,
		)
	}

	// Fall back to standard interface
	return provider.BuildProjectFilesSelectedProgress(
		ctx, project, workdir, environment, services, onProgress, composeFiles...,
	)
}
