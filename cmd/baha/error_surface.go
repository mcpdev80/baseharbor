package main

import (
	"context"
	"errors"

	"github.com/mcpdev80/baseharbor/internal/apierror"
	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/development"
	"github.com/mcpdev80/baseharbor/internal/machine"
	"github.com/mcpdev80/baseharbor/internal/operatorauth"
	"github.com/mcpdev80/baseharbor/internal/orgconfig"
)

// machineSurfaceAuthenticationSites enumerates the authentication_failed
// denials of the machine surface (akte F2 variant list) as one shared
// canonical seam plus its site-specific message half. The canonical vocabulary
// itself lives in machine.CanonicalAuthenticationNext and
// machine.NewAuthenticationDenied, which every production site in cmd/baha and
// internal/operatorauth now constructs through; the source-of-record scan
// assertCanonicalAuthenticationVocabulary (error_surface_literals.go) fails if
// any production authentication_failed site diverges from that seam again.
func machineSurfaceAuthenticationSites() map[string]func() error {
	siteMessages := map[string]string{
		"node enrollment authorization": "node enrollment requires a valid Core operator session",
		"node lifecycle status":         "node lifecycle requires a valid Core operator session",
		"node disconnect session":       "Node lifecycle requires a valid Core operator session.",
		"tenant scoped denial":          "Tenant-scoped machine operations require an authenticated operator.",
		"managed environment denial":    "Managed-environment machine operations require an authenticated BaseHarbor operator.",
		"operator identity expired":     "The authenticated operator session has expired.",
	}
	sites := make(map[string]func() error, len(siteMessages))
	for name, message := range siteMessages {
		message := message
		sites[name] = func() error { return machine.NewAuthenticationDenied(message) }
	}
	// One live production guard proves the seam end to end with the real
	// constructor: requestNodeAuthorization fails closed on a provably absent
	// operator session and returns its production denial.
	sites["live node authorization guard"] = nodeAuthenticationEnrollmentSite
	return sites
}

func nodeAuthenticationEnrollmentSite() error {
	if _, err := requestNodeAuthorization(context.Background(), "error-surface-absent-core-target", "dev", "https://core.invalid:8443", "error-surface-missing-ca.pem", "target-1", "node-1", nodeGrantLifetime, nodeCertificateLifetime); err != nil {
		return err
	}
	return errors.New("the absent-session guard must fail closed")
}

// init centralizes machine error classification for the CLI/JSON/MCP surface
// (0428-323 F2/F4/F8). Every exported internal sentinel reachable from a
// machine command registers its canonical code, Next and remediation class
// here, once, instead of relying on hand-enumeration at each call site or the
// internal_error fallthrough. cmd/baha/main.go classifyMachineCLIError keeps
// its precedence-carrying branches; machineSurfaceSentinels() below is the
// declaration the completeness floor in error_surface_sentinel_test.go checks.
func init() {
	registerMachineSentinelClassifications()
}

// machineSurfaceSentinels is the central declaration of every exported
// internal sentinel that is reachable from the CLI/JSON/MCP machine error
// surface (0428-323 F4). registerMachineSentinelClassifications gives each
// entry its canonical classification; the two lists must stay in sync — the
// completeness test fails on any drift in either direction.
func machineSurfaceSentinels() map[string]error {
	return map[string]error{
		"operatorauth.ErrAuthenticationRequired":                   operatorauth.ErrAuthenticationRequired,
		"operatorauth.ErrConfigurationRequired":                    operatorauth.ErrConfigurationRequired,
		"orgconfig.ErrNotConfigured":                               orgconfig.ErrNotConfigured,
		"orgconfig.ErrUnsupportedSource":                           orgconfig.ErrUnsupportedSource,
		"orgconfig.ErrSourceUnavailable":                           orgconfig.ErrSourceUnavailable,
		"orgconfig.ErrOrgSourceRegistryDisabled":                   orgconfig.ErrOrgSourceRegistryDisabled,
		"orgconfig.ErrOrgSourceRegistryDefault":                    orgconfig.ErrOrgSourceRegistryDefault,
		"application.ErrRepositoryManifestNotFound":                application.ErrRepositoryManifestNotFound,
		"application.ErrRuntimeNotApplied":                         application.ErrRuntimeNotApplied,
		"application.ErrWorkloadComposeNotFound":                   application.ErrWorkloadComposeNotFound,
		"application.ErrWorkloadComposeAmbiguous":                  application.ErrWorkloadComposeAmbiguous,
		"application.ErrExists":                                    application.ErrExists,
		"application.ErrRuntimeDefinitionChanged":                  application.ErrRuntimeDefinitionChanged,
		"application.ErrUnsupportedService":                        application.ErrUnsupportedService,
		"application.ErrPersesOwnershipUnknown":                    application.ErrPersesOwnershipUnknown,
		"application.ErrMaintenanceAuthorityForeign":               application.ErrMaintenanceAuthorityForeign,
		"application.ErrRuntimeIdentityRequiresExplicitPermission": application.ErrRuntimeIdentityRequiresExplicitPermission,
		"application.ErrRuntimeAPIURL":                             application.ErrRuntimeAPIURL,
		"application.ErrNoUpdateMetadata":                          application.ErrNoUpdateMetadata,
		"application.ErrNoBackupMetadata":                          application.ErrNoBackupMetadata,
		"application.ErrNoRecoveryMetadata":                        application.ErrNoRecoveryMetadata,
		"application.ErrMaintenanceHistoryAppendFailed":            application.ErrMaintenanceHistoryAppendFailed,
		"development.ErrWorkspaceModelMissing":                     development.ErrWorkspaceModelMissing,
		"development.ErrWorkspaceSourceMissing":                    development.ErrWorkspaceSourceMissing,
		"development.ErrWorkspaceLastSource":                       development.ErrWorkspaceLastSource,
		"development.ErrSourcePullBlocked":                         development.ErrSourcePullBlocked,
		"development.ErrSourcePathEscapes":                         development.ErrSourcePathEscapes,
		"development.ErrSymlinkEscapes":                            development.ErrSymlinkEscapes,
		"deployment.ErrConfigurationChanged":                       deployment.ErrConfigurationChanged,
		"deployment.ErrDuplicateApplicationName":                   deployment.ErrDuplicateApplicationName,
		"deployment.ErrDuplicateApplicationID":                     deployment.ErrDuplicateApplicationID,
		"deployment.ErrRegistryConflict":                           deployment.ErrRegistryConflict,
		"deployment.ErrTargetDetachedWithOrphans":                  deployment.ErrTargetDetachedWithOrphans,
		"deployment.ErrDeploymentOwnerMissing":                     deployment.ErrDeploymentOwnerMissing,
		"deployment.ErrDeploymentOwnerForeign":                     deployment.ErrDeploymentOwnerForeign,
		"deployment.ErrConflictingOneWriter":                       deployment.ErrConflictingOneWriter,
		"deployment.ErrUnauthorizedMutation":                       deployment.ErrUnauthorizedMutation,
		"deployment.ErrEnvironmentAlreadyExists":                   deployment.ErrEnvironmentAlreadyExists,
		"deployment.ErrAssociationAlreadyExists":                   deployment.ErrAssociationAlreadyExists,
		"deployment.ErrEnvironmentBindingMismatch":                 deployment.ErrEnvironmentBindingMismatch,
		"deployment.ErrManagedCredentialAlreadyExists":             deployment.ErrManagedCredentialAlreadyExists,
		"deployment.ErrRegistryConcurrentWrite":                    deployment.ErrRegistryConcurrentWrite,
		"deployment.ErrTargetUIDCollision":                         deployment.ErrTargetUIDCollision,
		"deployment.ErrDeploymentOwnerAccessDenied":                deployment.ErrDeploymentOwnerAccessDenied,
		"deployment.ErrDeploymentOwnerMalformedState":              deployment.ErrDeploymentOwnerMalformedState,
		"apierror.ErrConfigMissing":                                apierror.ErrConfigMissing,
		"apierror.ErrConfigEmpty":                                  apierror.ErrConfigEmpty,
	}
}

func registerMachineSentinelClassifications() {
	// Authentication boundary. Every authentication_failed denial names the
	// concrete command through machine.CanonicalAuthenticationNext (F2).
	machine.RegisterSentinelClassification(operatorauth.ErrAuthenticationRequired,
		machine.ErrorAuthenticationFailed, machine.CanonicalAuthenticationNext(), false)
	machine.RegisterSentinelClassification(operatorauth.ErrConfigurationRequired,
		machine.ErrorAuthenticationFailed, "Configure operator OIDC for the selected Target/environment, then "+machine.CanonicalAuthenticationNext(), false)

	// Organization configuration sources.
	machine.RegisterSentinelClassification(orgconfig.ErrNotConfigured,
		machine.ErrorValidationFailed, "Run 'baha platform organization set' and retry.", false)
	machine.RegisterSentinelClassification(orgconfig.ErrUnsupportedSource,
		machine.ErrorUnsupported, "Use one of the supported organization source kinds: oci, git, local or system.", false)
	machine.RegisterSentinelClassification(orgconfig.ErrOrgSourceRegistryDisabled,
		machine.ErrorPolicyDenied, "Set BASEHARBOR_ORG_OCI_ENABLED=true only after accepting the public OCI default, or configure an enterprise registry source.", false)
	machine.RegisterSentinelClassification(orgconfig.ErrOrgSourceRegistryDefault,
		machine.ErrorPolicyDenied, "Configure a dedicated enterprise organization registry source; the public OCI default is never an enterprise source.", false)
	// This specific policy sentinel can be wrapped together with the broad
	// ErrSourceUnavailable sentinel. Register it first so the registry keeps the
	// non-retryable policy denial instead of masking it as a provider outage.
	machine.RegisterSentinelClassification(orgconfig.ErrSourceUnavailable,
		machine.ErrorProviderUnavailable, "Verify the configured organization source and network/runtime access, then retry.", true)

	// Repository and workspace source model.
	machine.RegisterSentinelClassification(application.ErrRepositoryManifestNotFound,
		machine.ErrorSourceMissing, "Run the workspace operation inside a repository containing baseharbor.yaml, or pass an explicit manifest path.", false)
	machine.RegisterSentinelClassification(development.ErrWorkspaceModelMissing,
		machine.ErrorSourceMissing, "Run 'baha app source init --source ID=REPOSITORY --component NAME=ID' and retry.", false)
	machine.RegisterSentinelClassification(development.ErrWorkspaceSourceMissing,
		machine.ErrorSourceMissing, "Run 'baha app source map SOURCE PATH' and retry. BaseHarbor will not clone or mutate Git state.", false)
	machine.RegisterSentinelClassification(development.ErrWorkspaceLastSource,
		machine.ErrorValidationFailed, "Keep at least one workspace source, or destroy the deployment record instead.", false)
	machine.RegisterSentinelClassification(development.ErrSourcePullBlocked,
		machine.ErrorConflict, "Resolve the reported working-tree, branch, upstream or divergence condition, then retry 'baha app pull'.", false)
	machine.RegisterSentinelClassification(development.ErrSourcePathEscapes,
		machine.ErrorValidationFailed, "Point the source at a path inside its declared root and retry.", false)
	machine.RegisterSentinelClassification(development.ErrSymlinkEscapes,
		machine.ErrorValidationFailed, "Remove the escaping symlink from the captured source context and retry.", false)

	// Application lifecycle and registry state.
	machine.RegisterSentinelClassification(application.ErrRuntimeNotApplied,
		machine.ErrorNotFound, "Run 'baha apply' for this application before reading its runtime state.", false)
	machine.RegisterSentinelClassification(application.ErrWorkloadComposeNotFound,
		machine.ErrorSourceMissing, "Add the declared Compose file to the application workload directory and retry.", false)
	machine.RegisterSentinelClassification(application.ErrWorkloadComposeAmbiguous,
		machine.ErrorConflict, "Keep exactly one Compose file per application workload or set the explicit workload path.", false)
	machine.RegisterSentinelClassification(application.ErrExists,
		machine.ErrorConflict, "Use the existing application name or destroy the registered application before re-creating it.", false)
	machine.RegisterSentinelClassification(application.ErrRuntimeDefinitionChanged,
		machine.ErrorConflict, "Converge with 'baha apply' or restore the managed runtime definition, then retry.", false)
	machine.RegisterSentinelClassification(application.ErrUnsupportedService,
		machine.ErrorUnsupported, "Remove or replace the unsupported service in the application intent, then retry.", false)
	machine.RegisterSentinelClassification(application.ErrPersesOwnershipUnknown,
		machine.ErrorOwnershipAmbiguous, "Establish a verified operator identity for the Target/environment, then retry.", false)
	machine.RegisterSentinelClassification(application.ErrMaintenanceAuthorityForeign,
		machine.ErrorOwnershipAmbiguous, "Inspect the retained maintenance window owner; never act on another deployment's window.", false)
	machine.RegisterSentinelClassification(application.ErrRuntimeIdentityRequiresExplicitPermission,
		machine.ErrorPolicyDenied, "Declare the explicit runtime permission for the application identity and retry.", false)
	machine.RegisterSentinelClassification(application.ErrRuntimeAPIURL,
		machine.ErrorValidationFailed, "Correct the application runtime API URL to a valid HTTPS origin and retry.", false)
	machine.RegisterSentinelClassification(application.ErrNoUpdateMetadata,
		machine.ErrorNotFound, "Run 'baha apply' at least once so update metadata exists, then retry.", false)
	machine.RegisterSentinelClassification(application.ErrNoBackupMetadata,
		machine.ErrorNotFound, "Create a verified backup before reading backup metadata.", false)
	machine.RegisterSentinelClassification(application.ErrNoRecoveryMetadata,
		machine.ErrorNotFound, "Complete a verified recovery-point operation before reading recovery metadata.", false)
	machine.RegisterSentinelClassification(application.ErrMaintenanceHistoryAppendFailed,
		machine.ErrorVerificationFailed, "Check the protected maintenance-history storage owner and retry.", true)

	// Deployment state and Target ownership.
	machine.RegisterSentinelClassification(deployment.ErrConfigurationChanged,
		machine.ErrorConflict, "Re-read the current configuration and repeat the change against the current plan.", false)
	machine.RegisterSentinelClassification(deployment.ErrDuplicateApplicationName,
		machine.ErrorConflict, "Disambiguate the deployment with -e/--environment or --uuid, then retry.", false)
	machine.RegisterSentinelClassification(deployment.ErrDuplicateApplicationID,
		machine.ErrorOwnershipAmbiguous, "Retire the duplicate registration by uuid, then verify with 'baha app list'.", false)
	machine.RegisterSentinelClassification(deployment.ErrRegistryConflict,
		machine.ErrorOwnershipAmbiguous, "Repair the registry with 'baha app registry repair' before any other deployment operation.", false)
	machine.RegisterSentinelClassification(deployment.ErrTargetDetachedWithOrphans,
		machine.ErrorOwnershipAmbiguous, "Restore the Target owner and let 'baha app setup destroy' collect the records; see the concrete refusal for why.", false)
	machine.RegisterSentinelClassification(deployment.ErrDeploymentOwnerMissing,
		machine.ErrorNotFound, "Restore the protected deployment owner from the owning installation, then retry.", false)
	machine.RegisterSentinelClassification(deployment.ErrDeploymentOwnerForeign,
		machine.ErrorOwnershipAmbiguous, "Select the installation that owns this deployment; foreign owners are never mutated.", false)
	machine.RegisterSentinelClassification(deployment.ErrConflictingOneWriter,
		machine.ErrorConflict, "Retry after the concurrent deployment writer completed.", true)
	machine.RegisterSentinelClassification(deployment.ErrUnauthorizedMutation,
		machine.ErrorPolicyDenied, "Use the authorized operator path for this deployment owner.", false)
	machine.RegisterSentinelClassification(deployment.ErrEnvironmentAlreadyExists,
		machine.ErrorConflict, "Reuse the existing environment identity or choose a different name.", false)
	machine.RegisterSentinelClassification(deployment.ErrAssociationAlreadyExists,
		machine.ErrorConflict, "Reuse the existing environment association instead of creating a second one.", false)
	machine.RegisterSentinelClassification(deployment.ErrEnvironmentBindingMismatch,
		machine.ErrorOwnershipAmbiguous, "Rebind the environment to its matching deployment identity before retrying.", false)
	machine.RegisterSentinelClassification(deployment.ErrManagedCredentialAlreadyExists,
		machine.ErrorConflict, "Rotate the existing managed credential explicitly instead of creating a second one.", false)
	machine.RegisterSentinelClassification(deployment.ErrRegistryConcurrentWrite,
		machine.ErrorConflict, "Retry the registry write after the concurrent writer completed.", true)
	machine.RegisterSentinelClassification(deployment.ErrTargetUIDCollision,
		machine.ErrorOwnershipAmbiguous, "Inspect both Target registrations; never reuse a colliding target uid.", false)
	machine.RegisterSentinelClassification(deployment.ErrDeploymentOwnerAccessDenied,
		machine.ErrorPolicyDenied, "Repair host access to the protected deployment owner, then retry.", false)
	machine.RegisterSentinelClassification(deployment.ErrDeploymentOwnerMalformedState,
		machine.ErrorVerificationFailed, "Inspect the damaged deployment state; do not delete it to force a generic inspection.", false)

	// Configuration roots (the explicit Classify arms keep precedence for the
	// message; the registry carries the family for wraps that lose it and
	// proves coverage in the completeness test).
	machine.RegisterSentinelClassification(apierror.ErrConfigMissing,
		machine.ErrorSourceMissing, "Configure or repair the BaseHarbor config.yaml at the populated config root and retry.", false)
	machine.RegisterSentinelClassification(apierror.ErrConfigEmpty,
		machine.ErrorSourceMissing, "Configure or repair the BaseHarbor config.yaml at the populated config root and retry.", false)
}
