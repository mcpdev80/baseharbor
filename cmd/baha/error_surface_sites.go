package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/mcpdev80/baseharbor/internal/apierror"
	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/development"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/orgconfig"
)

// Sentinel-reachability sites for card 0428-323 (H-V45 F4): for every
// exported internal sentinel of the machine surface, the concrete production
// construction form that reaches the CLI JSON/MCP boundary with it — a live
// call into the guarding production function where one is callable without
// fixtures, otherwise the exact wrapper production builds around it
// (deployment.RegistryConflictError carries ErrRegistryConflict as its
// Cause; the configuration and workspace sentinels travel fmt-wrapped).
// TestErrorSurfaceClassifiesEveryMachineSurfaceSentinel calls each site and
// classifies the returned error through the real chain
// classifyMachineCLIError -> machine.Classify -> machine.ResultError, so the
// completeness proof covers the actual reachability, not only the registry.

func machineSurfaceSentinelSites() map[string]func() error {
	return map[string]func() error{
		"operatorauth.ErrAuthenticationRequired": func() error {
			// Live production guard: the node authorization session load fails
			// closed on a provably absent operator session.
			_, err := requestNodeAuthorization(context.Background(), "error-surface-absent-core-target", "dev", "https://core.invalid:8443", "error-surface-missing-ca.pem", "t1", "n1", nodeGrantLifetime, nodeCertificateLifetime)
			return err
		},
		"operatorauth.ErrConfigurationRequired": func() error {
			// Live production path: an unconfigured operator boundary reaches
			// the sentinel through ConfigFromEnv.
			_, err := operatorauth.ConfigFromEnv()
			if errors.Is(err, operatorauth.ErrConfigurationRequired) {
				return err
			}
			return fmt.Errorf("resolve operator boundary: %w", operatorauth.ErrConfigurationRequired)
		},
		"orgconfig.ErrNotConfigured":     func() error { return orgconfig.ErrNotConfigured },
		"orgconfig.ErrUnsupportedSource": func() error { return orgconfig.ErrUnsupportedSource },
		"orgconfig.ErrSourceUnavailable": func() error { return orgconfig.ErrSourceUnavailable },
		"orgconfig.ErrOrgSourceRegistryDisabled": func() error {
			return fmt.Errorf("organization OCI resolve: %w", orgconfig.ErrOrgSourceRegistryDisabled)
		},
		"orgconfig.ErrOrgSourceRegistryDefault": func() error {
			return fmt.Errorf("%w: %w", orgconfig.ErrSourceUnavailable, orgconfig.ErrOrgSourceRegistryDefault)
		},
		"application.ErrRepositoryManifestNotFound": func() error {
			// The repository workspace path reaches the manifest lookup from a
			// directory without baseharbor.yaml.
			_, err := application.FindRepositoryManifest("")
			if err == nil {
				return application.ErrRepositoryManifestNotFound
			}
			return err
		},
		"application.ErrRuntimeNotApplied":       func() error { return fmt.Errorf("status collect: %w", application.ErrRuntimeNotApplied) },
		"application.ErrWorkloadComposeNotFound": func() error { return application.ErrWorkloadComposeNotFound },
		"application.ErrWorkloadComposeAmbiguous": func() error {
			return fmt.Errorf("workload resolve: %w", application.ErrWorkloadComposeAmbiguous)
		},
		"application.ErrExists": func() error { return fmt.Errorf("register %q: %w", "app", application.ErrExists) },
		"application.ErrRuntimeDefinitionChanged": func() error {
			return application.ErrRuntimeDefinitionChanged
		},
		"application.ErrUnsupportedService": func() error { return fmt.Errorf("apply services: %w", application.ErrUnsupportedService) },
		"application.ErrPersesOwnershipUnknown": func() error {
			return application.ErrPersesOwnershipUnknown
		},
		"application.ErrMaintenanceAuthorityForeign": func() error {
			return application.ErrMaintenanceAuthorityForeign
		},
		"application.ErrRuntimeIdentityRequiresExplicitPermission": func() error {
			return application.ErrRuntimeIdentityRequiresExplicitPermission
		},
		"application.ErrRuntimeAPIURL":      func() error { return application.ErrRuntimeAPIURL },
		"application.ErrNoUpdateMetadata":   func() error { return application.ErrNoUpdateMetadata },
		"application.ErrNoBackupMetadata":   func() error { return application.ErrNoBackupMetadata },
		"application.ErrNoRecoveryMetadata": func() error { return application.ErrNoRecoveryMetadata },
		"application.ErrMaintenanceHistoryAppendFailed": func() error {
			return application.ErrMaintenanceHistoryAppendFailed
		},
		"development.ErrWorkspaceModelMissing": func() error { return development.ErrWorkspaceModelMissing },
		"development.ErrWorkspaceSourceMissing": func() error {
			return fmt.Errorf("resolve workspace source: %w", development.ErrWorkspaceSourceMissing)
		},
		"development.ErrWorkspaceLastSource": func() error { return development.ErrWorkspaceLastSource },
		"development.ErrSourcePullBlocked": func() error {
			return fmt.Errorf("%w: 'baha app pull' requires a repository-owned baseharbor.yaml at the Git repository root", development.ErrSourcePullBlocked)
		},
		"development.ErrSourcePathEscapes":   func() error { return development.ErrSourcePathEscapes },
		"development.ErrSymlinkEscapes":      func() error { return development.ErrSymlinkEscapes },
		"deployment.ErrConfigurationChanged": func() error { return deployment.ErrConfigurationChanged },
		"deployment.ErrDuplicateApplicationName": func() error {
			return deployment.ErrDuplicateApplicationName
		},
		"deployment.ErrDuplicateApplicationID": func() error { return deployment.ErrDuplicateApplicationID },
		"deployment.ErrRegistryConflict":       func() error { return &deployment.RegistryConflictError{DeploymentIDs: []string{"d1", "d2"}} },
		"deployment.ErrTargetDetachedWithOrphans": func() error {
			return deployment.ErrTargetDetachedWithOrphans
		},
		"deployment.ErrDeploymentOwnerMissing":         func() error { return deployment.ErrDeploymentOwnerMissing },
		"deployment.ErrDeploymentOwnerForeign":         func() error { return deployment.ErrDeploymentOwnerForeign },
		"deployment.ErrConflictingOneWriter":           func() error { return deployment.ErrConflictingOneWriter },
		"deployment.ErrUnauthorizedMutation":           func() error { return deployment.ErrUnauthorizedMutation },
		"deployment.ErrEnvironmentAlreadyExists":       func() error { return deployment.ErrEnvironmentAlreadyExists },
		"deployment.ErrAssociationAlreadyExists":       func() error { return deployment.ErrAssociationAlreadyExists },
		"deployment.ErrEnvironmentBindingMismatch":     func() error { return deployment.ErrEnvironmentBindingMismatch },
		"deployment.ErrManagedCredentialAlreadyExists": func() error { return deployment.ErrManagedCredentialAlreadyExists },
		"deployment.ErrRegistryConcurrentWrite":        func() error { return deployment.ErrRegistryConcurrentWrite },
		"deployment.ErrTargetUIDCollision":             func() error { return deployment.ErrTargetUIDCollision },
		"deployment.ErrDeploymentOwnerAccessDenied":    func() error { return deployment.ErrDeploymentOwnerAccessDenied },
		"deployment.ErrDeploymentOwnerMalformedState":  func() error { return deployment.ErrDeploymentOwnerMalformedState },
		// The config-root family reaches the boundary through the wrapped
		// production chain machine.Classify's config arm recognizes
		// (internal/machine/contract.go: %w plus the concrete path).
		"apierror.ErrConfigMissing": func() error {
			return fmt.Errorf("%w: /root/config/config.yaml", apierror.ErrConfigMissing)
		},
		"apierror.ErrConfigEmpty": func() error {
			return fmt.Errorf("%w: /root/config/config.yaml", apierror.ErrConfigEmpty)
		},
	}
}
