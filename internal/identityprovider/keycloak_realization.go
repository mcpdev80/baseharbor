package identityprovider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/devaccess"
	"github.com/mcpdev80/baseharbor/internal/devgateway"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
	"github.com/mcpdev80/baseharbor/internal/serviceaccess"
)

// KeycloakInstance is the runtime-neutral control surface consumed by the
// identity Core. Runtime-native deployment identity remains inside the
// realization that produced this instance.
type KeycloakInstance struct {
	StateDir         string
	EndpointBaseURL  string
	PublicBaseURL    string
	WorkloadBaseURL  string
	TrustBundle      []byte
	PublicHTTPClient *http.Client
	AdminHTTPClient  *http.Client
	AdminUsername    string
	AdminPassword    string
}

// KeycloakRealization is the deployment/runtime boundary for the managed
// Keycloak reference provider. Adding Kubernetes/OpenShift/cloud realizations
// must not require changes to Keycloak identity semantics.
type KeycloakRealization interface {
	Apply(context.Context) (KeycloakInstance, error)
	Existing(context.Context) (KeycloakInstance, error)
	Destroy(context.Context) error
}

type identityProjectDiagnostics interface {
	DiagnosticsProject(context.Context, string, string, string) string
}

type localKeycloakRealization struct {
	runtime   KeycloakRuntime
	lifecycle KeycloakLifecycle
	app       application.Manifest
	issuer    serviceaccess.Issuer
	dataDir   string
	namespace string
	files     KeycloakFiles
	// ownershipAnchor, ownershipNamespace and ownershipEnvironment are the
	// TRANSIENT, non-persisted registration-context ownership proof of card
	// 0428-190: the canonical runtime resource project
	// application.RuntimeProjectNameForStore(resolved.Store, resolved.Manifest)
	// computed once at the resolved caller edge (cmd/baha app_identity.go)
	// together with the store namespace and the manifest environment of the
	// SAME runtime configuration. registerKeycloakSignals hands all three to
	// the registration context; the registry validator reconstructs the
	// canonical project with the same builder and requires exact equality with
	// the anchor. They are never written into the registry (no persisted
	// SignalSource field): the stored Signal.Target, registration ID, Compose
	// project and Runtime/Identity/Witness attribution stay unchanged.
	ownershipAnchor      string
	ownershipNamespace   string
	ownershipEnvironment string
}

func newLocalKeycloakRealization(runtime KeycloakRuntime, app application.Manifest, issuer serviceaccess.Issuer, dataDir, namespace, ownershipAnchor, ownershipNamespace, ownershipEnvironment string) KeycloakRealization {
	return &localKeycloakRealization{
		runtime: runtime, lifecycle: NewKeycloakLifecycle(runtime), app: app,
		issuer: issuer, dataDir: dataDir, namespace: namespace, ownershipAnchor: ownershipAnchor,
		ownershipNamespace: ownershipNamespace, ownershipEnvironment: ownershipEnvironment,
	}
}

func (r *localKeycloakRealization) Apply(ctx context.Context) (KeycloakInstance, error) {
	files, err := EnsureKeycloakFilesAt(ctx, r.app, r.issuer, r.dataDir, r.namespace)
	if err != nil {
		return KeycloakInstance{}, err
	}
	r.files = files

	publicBase, err := localKeycloakPublicBaseURL(r.app, r.namespace, r.runtime, files)
	if err != nil {
		return KeycloakInstance{}, err
	}
	if err := prepareApplicationKeycloakCanonicalURL(r.runtime, r.namespace, files, publicBase); err != nil {
		return KeycloakInstance{}, err
	}
	if cleaner, ok := r.runtime.(legacyServiceCleaner); ok {
		if err := cleaner.RemoveProjectServices(ctx, files.Project, "keycloak-public", "keycloak-admin"); err != nil {
			return KeycloakInstance{}, err
		}
	}
	if err := r.lifecycle.Validate(ctx, files); err != nil {
		return KeycloakInstance{}, err
	}
	if err := r.lifecycle.Apply(ctx, files); err != nil {
		diagnosticCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if diagnostics := r.Diagnostics(diagnosticCtx); diagnostics != "" {
			return KeycloakInstance{}, fmt.Errorf("%w\n%s", err, diagnostics)
		}
		return KeycloakInstance{}, err
	}
	if isDevelopmentIdentityEnvironment(r.app.Environment) {
		if err := ensureLocalKeycloakDevelopmentRoute(ctx, r.app, r.namespace, r.runtime, r.issuer, files); err != nil {
			return KeycloakInstance{}, err
		}
		effectiveBase, err := localKeycloakPublicBaseURL(r.app, r.namespace, r.runtime, files)
		if err != nil {
			return KeycloakInstance{}, err
		}
		if effectiveBase != publicBase {
			publicBase = effectiveBase
			if err := prepareApplicationKeycloakCanonicalURL(r.runtime, r.namespace, files, publicBase); err != nil {
				return KeycloakInstance{}, err
			}
			if err := r.lifecycle.Apply(ctx, files); err != nil {
				return KeycloakInstance{}, err
			}
		}
	}
	if err := r.registerKeycloakSignals(); err != nil {
		return KeycloakInstance{}, err
	}
	return r.instance(ctx, files, publicBase)
}

// registerKeycloakSignals wires the Keycloak provider's native openmetrics
// signal into the observability signal registry the runtime fan-in reads. The
// signal is declared in the Keycloak integration descriptor
// (capability/reference.go) but the compose realizes it; this mirrors the Loki,
// Tempo and OTel collector signal registration (logs/realization.go,
// traces/tempo.go, telemetry/realization.go): the reference descriptor is the
// path, the metrics policy is the gate. Without this registration the signal is
// unreachable — perses_identity_witness can never match a real Keycloak metrics
// source and identity_dashboard_eligible can never become true. Registration is
// a no-op unless the deployment policy enables metrics collection, so a Target
// without metrics collection keeps every gate fail-closed (no regression of the
// 080 non-forgeability invariant).
func (r *localKeycloakRealization) registerKeycloakSignals() error {
	// Target-injective registration identity (review 20cb0051 P1). The
	// installation project ALONE is not collision-free: projectToken
	// normalization maps dots to hyphens (project_names.go), so the valid
	// Targets "a.b" and "a-b" build the SAME "keycloak:<project>" key — the
	// second registration replaced the first under a shared owner (losing
	// the first Target's signal) or was rejected against a foreign owner.
	// The registration ID therefore carries the RAW validated Target name —
	// the injective component deployment.TargetStateRoot keys the state-root
	// directory on and the state-root attribution names (the same Target
	// identity the metrics witness derives its expected ID from) — so
	// normalization-colliding Targets keep DISTINCT registry identities,
	// distinct baseharbor_source scrape labels and distinct dashboard
	// queries, and both records survive a shared registry.
	registrationTarget, err := keycloakSignalRegistrationTarget(r.namespace)
	if err != nil {
		return err
	}
	// Keep each Keycloak project's source distinct in the shared registry.
	// Other providers include their compose project in the registration ID too.
	registrationID := keycloakRegistrationID(r.files.Project, registrationTarget)
	// w267 CHANGES 7196719214 (PR #1855): the signal's Target carries the
	// observability registry's canonical attribution grammar
	// runtime://<project>/<service> (observability.RuntimeTarget — the same
	// grammar the environment resolver keys on and every application provider
	// registration already writes, internal/application
	// runtime_observability.go, internal/logs application_source.go), instead
	// of the bare endpoint literal "keycloak:9000" that attributed the
	// record to NO Target. The project half is this installation's OWN
	// registration project (r.files.Project — the exact value the ID
	// carries, so the environment resolver's ID-anchored environment
	// derivation is untouched). The service half is
	// "keycloak@<uri-encoded state root>:9000": the endpoint service plus
	// the Target's state-root path identity (keycloakSignalTargetRoot;
	// deployment.TargetStateRoot keys the directory on the exact validated
	// name). The network and project tokens normalize dots to hyphens
	// (identity_network.go, project_names.go projectToken) and are
	// therefore NOT injective for the valid names "a.b" and "a-b"; the root
	// path is, so it is the attribution component the witness
	// (internal/metrics identity_dashboard_witness.go) binds on, alongside
	// the unchanged real-network and state-root pin checks. A foreign
	// Target's record names its own root and never matches; pre-correction
	// plain-endpoint records ("keycloak:9000") and unattributed shapes fail
	// closed.
	placement, err := application.ResolveProviderPlacement(r.app, capability.ProviderKeycloak)
	if err != nil {
		return err
	}
	metricsPolicy, err := application.MetricsPolicy(r.app)
	if err != nil {
		return err
	}
	class := observability.SourcePlatformProvider
	if placement.Scope == capability.ScopeApplication {
		class = observability.SourceApplicationProvider
	}
	metricsEnabled := (application.HasMetricsSources(r.app) || application.HasRuntimeMetricsPermissions(r.app)) && metricsPolicy.Enabled
	if class == observability.SourceApplicationProvider {
		metricsEnabled = metricsEnabled && metricsPolicy.Collect[application.MetricsSourceApplicationProvider]
	} else {
		metricsEnabled = metricsEnabled && metricsPolicy.Collect[application.MetricsSourcePlatformProvider]
	}
	signals := map[string]observability.ProviderSignalRuntime{}
	if metricsEnabled {
		targetRoot, err := keycloakSignalTargetRoot(r.dataDir)
		if err != nil {
			return err
		}
		attribution, err := keycloakSignalAttributedService(targetRoot)
		if err != nil {
			return err
		}
		signals["keycloak-metrics"] = observability.ProviderSignalRuntime{
			Network: r.files.ConsumerNetwork,
			Target:  observability.RuntimeTarget(r.files.Project, attribution),
		}
	}

	// 0428-168 migration: the pre-scoping runtime wrote its Keycloak metrics
	// source of record under the literal id "keycloak-metrics". The new scoping
	// ID would otherwise replace that entry and drop it from the registry
	// (ListMetrics/RegistryHasSignal see nothing of record, and its own Remove
	// cannot find it). The migration runs FIRST, inside the same change-aware
	// path under the existing registry state lock: it re-books every legacy
	// source of record onto a DERIVED identity - the owning application's
	// canonical project with the legacy signal name - never onto this caller's
	// registration ID, so the registration below can neither overwrite nor
	// delete it. The record's owner and every other field stay verbatim. With
	// nothing to migrate the step writes no byte at all (idempotent,
	// no-mutation). The owner->project maps the migration consults come from
	// the Target's own Keycloak state: the caller's canonical project first
	// (so the caller's own record converges onto its canonical registration
	// identity), then every recorded installation, so a foreign owner's record
	// migrates onto ITS grammar, never the caller's. A PARTIAL state scan
	// aborts the registration BEFORE the registry mutation (r2 review
	// blocker): guessing a foreign owner's project would re-book onto a
	// project whose grammar lacks the owner anchor, leaving it unobservable.
	ownerMaps, err := r.ownerProjectMaps(placement)
	if err != nil {
		return err
	}
	registration := observability.ProviderSignalRegistration{
		ID:               registrationID,
		Descriptor:       capability.KeycloakIntegration,
		Class:            class,
		Scope:            placement.Scope,
		SharingBoundary:  placement.SharingBoundary,
		OwnerApplication: r.app.Name,
		Enabled:          map[observability.SignalKind]bool{observability.SignalMetrics: metricsEnabled},
		Signals:          signals,
		// 0428-190: the transient, non-persisted ownership context of the
		// resolved caller (application.RuntimeProjectNameForStore(resolved.Store,
		// resolved.Manifest) plus the store namespace and manifest environment
		// of the same runtime configuration, plumbed through the constructor).
		// The registry validator reconstructs the canonical project with the
		// same builder and requires exact equality with the anchor; the stored
		// Signal.Target keeps its installation-project grammar unchanged and is
		// not the ownership proof.
		OwnershipAnchor:      r.ownershipAnchor,
		OwnershipNamespace:   r.ownershipNamespace,
		OwnershipEnvironment: r.ownershipEnvironment,
	}
	registration.Legacy = &observability.LegacyReconciliation{
		Source: observability.LegacySource{
			ID:        observability.LegacyKeycloakMetricsID,
			Providers: []capability.ProviderKind{capability.ProviderKeycloak},
		},
		Project:           r.files.Project,
		CallerApplication: r.app.Name,
		OwnerProjects:     ownerMaps,
		// 0428-078 upgrade migration: the ID-scoping runtime (0428-168) wrote
		// its source of record under the interim "keycloak:<project>" identity
		// until the Target-injective "@<target>" suffix landed. Without this
		// convergence the upgrade would leave that interim record beside the
		// new target-scoped one — both visible, and no removal ever reaches
		// the interim record (the (ID, provider) replacement keys on the new
		// ID only). The pass converges ONLY the registering owner's interim
		// record onto this registration inside the same locked mutation: the
		// project half of the interim ID runs through the lossy projectToken,
		// so a foreign owner CAN share the interim ID; a foreign interim
		// record stays byte-verbatim for its own Target to converge when it
		// next registers.
		PreTarget: &observability.PreTargetReconciliation{
			ID:               keycloakPreTargetRegistrationID(r.files.Project),
			Provider:         capability.ProviderKeycloak,
			OwnerApplication: r.app.Name,
		},
	}
	return observability.RegisterProviderSignals(registration)
}

// keycloakSignalTargetRoot resolves the state-root DIRECTORY identity the
// metrics attribution is keyed on: the realization's dataDir, which is the
// caller's resolved Target state root at every production call site
// (cmd/baha/app_identity.go passes resolved.TargetStateRoot), falling back
// to the process data root resolution only when the realization carries no
// explicit dir (the deployment-local default). The witness re-derives the
// SAME token from deployment.TargetStateRoot(targetName) (internal/metrics
// identity_dashboard_witness.go keycloakRecordTargetRoot), so a realization
// that cannot resolve ANY root fails closed here — never by writing an
// unattributable record.
func keycloakSignalTargetRoot(dataDir string) (string, error) {
	root := strings.TrimSpace(dataDir)
	if root == "" {
		dir, err := bhruntime.DataDir("")
		if err != nil {
			return "", errors.New("keycloak metrics registration requires a resolvable target state root")
		}
		root = dir
	}
	cleaned := filepath.Clean(root)
	// The canonical runtime Target grammar cannot carry slashes in its
	// service component (observability.ParseRuntimeTarget cuts at the
	// first slash), so the attribution identifies the Target by its state-
	// root DIRECTORY NAME — the exact validated Target name
	// deployment.TargetStateRoot keyed the directory on. Anything that is
	// not a target-state-root-shaped path fails closed; the witness
	// re-derives the same root from deployment.TargetStateRoot(targetName).
	if filepath.Base(cleaned) == cleaned || filepath.Dir(cleaned) == cleaned {
		return "", errors.New("keycloak metrics registration requires a resolvable target state root")
	}
	if err := deployment.ValidateTargetName(filepath.Base(cleaned)); err != nil {
		return "", err
	}
	return cleaned, nil
}

// keycloakSignalRegistrationTarget validates the raw Target name a Keycloak
// registration identity is keyed on. The realization's namespace IS the
// resolved Target name at every production call site (cmd/baha app_identity.go
// passes resolved.Target.Name; app_destroy_lifecycle.go the same), the
// injective identity deployment.TargetStateRoot keys the state-root directory
// on — unlike the normalized project token it never collapses "a.b" and "a-b"
// (review 20cb0051 P1). An empty or invalid name fails closed: a registration
// that cannot name its Target must never book a colliding identity.
func keycloakSignalRegistrationTarget(namespace string) (string, error) {
	name := strings.TrimSpace(namespace)
	if err := deployment.ValidateTargetName(name); err != nil {
		return "", fmt.Errorf("keycloak metrics registration requires a resolvable target name: %w", err)
	}
	return name, nil
}

// keycloakRegistrationID builds the Target-injective Keycloak registration
// identity "keycloak:<project>@<target>". The "@<target>" suffix is the
// collision separator the normalized project grammar lacks: the metrics
// witness derives the identical grammar (internal/metrics
// keycloakMetricsRegistrationIDAt), the record's baseharbor_source scrape
// label and the identity dashboard query all carry the same source ID, and
// the legacy migration converges a caller's own record onto exactly this ID.
// The suffix is disjoint from the migrated-legacy "<provider>:<project>:<id>"
// grammar (no further colon) and from the runtime:// Target attribution.
func keycloakRegistrationID(project, target string) string {
	return string(capability.ProviderKeycloak) + ":" + strings.TrimSpace(project) + "@" + target
}

// keycloakPreTargetRegistrationID names the interim Keycloak registration
// identity the ID-scoping runtime (0428-168) wrote before the Target-injective
// "@<target>" suffix landed: "keycloak:<project>", exactly the grammar the
// pre-suffix runtime built. The 0428-078 upgrade migration converges the
// caller's OWN interim record onto keycloakRegistrationID's output in the
// same locked registration mutation, so an upgrade never leaves the interim
// source beside the target-scoped one and no removal can strand it. The
// grammar is disjoint from the migrated-legacy "<provider>:<project>:<id>"
// identity (no third segment) and from the target-scoped identity (no "@").
func keycloakPreTargetRegistrationID(project string) string {
	return string(capability.ProviderKeycloak) + ":" + strings.TrimSpace(project)
}

// keycloakSignalAttributedService composes the service half of the
// producer's canonical runtime Target attribution: the descriptor endpoint
// service "keycloak" (port 9000) joined with the Target's state-root
// DIRECTORY NAME, "keycloak@<target>:9000" (keycloakSignalTargetRoot
// validates that name against the Target grammar). The '@' separator is
// deliberate: a bare colon would add a second ':' segment, which
// observability.trailingProjectEnvironment reads as the provider-ID
// grammar's project segment (environment.go's documented "<provider>:
// <project>[:<service>]" tolerance) — a lossy re-entry into the very
// normalization the attribution must avoid. The state-root name is
// injective in the Target because deployment.TargetStateRoot keys the
// directory on the EXACT validated name — unlike the projectToken
// normalization (dots to hyphens) the ID project and the consumer network
// run their names through (w267 CHANGES 7196719214).
func keycloakSignalAttributedService(targetRoot string) (string, error) {
	name := filepath.Base(targetRoot)
	if err := deployment.ValidateTargetName(name); err != nil {
		return "", err
	}
	return "keycloak@" + name + ":9000", nil
}

// ownerProjectMaps lists the owner->project maps the migration consults. The
// caller's own canonical project comes first; the state scan (providers/
// keycloak/applications/<name>/<environment>) enumerates the Target's other
// installations. The scan runs ONLY when the registry actually carries an
// application-scoped legacy Keycloak entry (0428-078 review finding): a
// clean multi-environment deployment or an unrelated app on the same Target
// never reads persisted owner state. When the scan finds NO application state
// at all - a legacy, pre-scoping deployment wrote none, which is exactly the
// migration case - the owners currently holding the unscoped literal fall
// back to the canonical identity grammar the current runtime computes for
// them. A scan that PARTIALLY fails (an application directory it cannot read,
// or one with no environment entry) returns an error and the caller aborts
// its registration: guessing a foreign owner's project from partial state
// would re-book the record onto a project whose grammar lacks the owner
// anchor, leaving it unobservable again (card 0428-168, r2 review blocker).
// Multi-environment owner directories fail closed ONLY for the affected
// legacy owner(s) (0428-078 review finding).
func (r *localKeycloakRealization) ownerProjectMaps(placement capability.ProviderPlacement) ([]map[string]string, error) {
	maps := []map[string]string{{r.app.Name: legacyMigrationProject(r.namespace, r.app, placement, r.files.Project)}}
	// A shared placement's records are environment-agnostic (the sharing
	// boundary carries the environment), so the project grammar must not be
	// consulted and a state scan can never strand them: the caller's project
	// alone is the correct map.
	if placement.Scope != capability.ScopeApplication {
		return maps, nil
	}
	// The owner-state scan reads every persisted owner directory, and a
	// multi-environment owner directory makes the WHOLE scan fail closed.
	// The scan is only consulted for the pre-scoping legacy migration, so it
	// must not run - and an ambiguous owner must not break the registration
	// - unless the registry actually carries an application-scoped legacy
	// entry (0428-078 review finding): a multi-environment directory of an
	// application that holds NO legacy record is not a migration problem and
	// must not strand clean multi-environment deployments or unrelated apps
	// on the same Target.
	if !registryCarriesLegacyKeycloakEntry() {
		return maps, nil
	}
	recorded, ambiguous, err := ListKeycloakOwnerProjects(r.dataDir, r.namespace)
	if err != nil {
		return nil, err
	}
	if len(recorded) > 0 {
		maps = append(maps, recorded)
	}
	// Multi-environment ambiguity fails closed ONLY for the affected legacy
	// owner(s) (0428-078 review finding): the registration aborts only when
	// an ambiguous owner actually holds an application-scoped legacy source
	// whose project no map resolves - an ambiguous owner with no legacy
	// record is a clean multi-environment deployment, never a migration
	// problem. The unresolved-owner check below aborts for the unresolved
	// ones anyway; the ambiguous names only sharpen the error.
	if len(ambiguous) > 0 {
		ambiguousOwners, err := r.legacyOwnersAmong(ambiguous)
		if err != nil {
			return nil, err
		}
		if len(ambiguousOwners) > 0 {
			return nil, fmt.Errorf("keycloak legacy migration: ambiguous multi-environment owner state for legacy source owner(s) %s", strings.Join(ambiguousOwners, ", "))
		}
	}
	// Not conditional on the recorded map being empty (r3 P1 blocker):
	// legacyLiteralOwners resolves ONLY holders whose own record anchors
	// their environment; an anchorless holder stays unresolved so the
	// fail-closed check below aborts instead of guessing (card 0428-078).
	derived, err := legacyLiteralOwners(r.namespace)
	if err != nil {
		return nil, err
	}
	if len(derived) > 0 {
		maps = append(maps, derived)
	}
	// Fail-closed (r3 recipe): a legacy record whose owner NEITHER the state
	// scan nor the registry grammar resolves must abort the registration
	// BEFORE the mutation, instead of letting ProjectFor substitute the
	// caller's project — that identity's grammar lacks the owner anchor and
	// the re-booked record would be unobservable again.
	unresolved, err := r.unresolvedLegacyOwners(maps)
	if err != nil {
		return nil, err
	}
	if len(unresolved) > 0 {
		return nil, fmt.Errorf("keycloak legacy migration: no project resolves for legacy source owner(s) %s", strings.Join(unresolved, ", "))
	}
	return maps, nil
}

func (r *localKeycloakRealization) Existing(ctx context.Context) (KeycloakInstance, error) {
	files, err := ExistingKeycloakFilesAt(r.app, r.dataDir, r.namespace)
	if err != nil {
		return KeycloakInstance{}, err
	}
	r.files = files
	publicBase, err := localKeycloakPublicBaseURL(r.app, r.namespace, r.runtime, files)
	if err != nil {
		return KeycloakInstance{}, err
	}
	return r.instance(ctx, files, publicBase)
}

func (r *localKeycloakRealization) Diagnostics(ctx context.Context) string {
	if diagnostics, ok := r.runtime.(identityProjectDiagnostics); ok && r.files.Project != "" {
		return strings.TrimSpace(diagnostics.DiagnosticsProject(ctx, r.files.Project, r.files.Compose, r.files.Env))
	}
	return ""
}

func (r *localKeycloakRealization) Destroy(ctx context.Context) error {
	files := r.files
	if files.Dir == "" {
		var err error
		files, err = ExistingKeycloakFilesAt(r.app, r.dataDir, r.namespace)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	placement, err := application.ResolveProviderPlacement(r.app, capability.ProviderKeycloak)
	if err != nil {
		return err
	}
	if placement.Scope != capability.ScopeApplication {
		return nil
	}
	if err := r.lifecycle.Destroy(ctx, files); err != nil {
		return err
	}
	return os.RemoveAll(files.Dir)
}

func (r *localKeycloakRealization) instance(ctx context.Context, files KeycloakFiles, publicBase string) (KeycloakInstance, error) {
	publicClient, err := keycloakPublicHTTPClient(files)
	if err != nil {
		return KeycloakInstance{}, err
	}
	adminClient, err := serviceaccess.NewHTTPClient(files.AdminAccess.Material, false)
	if err != nil {
		return KeycloakInstance{}, err
	}
	values, err := readProtectedEnv(files.Env)
	if err != nil {
		return KeycloakInstance{}, err
	}
	adminUsername, adminPassword, err := activeKeycloakAdminCredential(files.Dir, values)
	if err != nil {
		return KeycloakInstance{}, err
	}

	workloadBase := files.PublicURL
	trustBundle, err := os.ReadFile(files.PublicAccess.Material.CA)
	if err != nil {
		return KeycloakInstance{}, err
	}
	if isDevelopmentIdentityEnvironment(r.app.Environment) {
		gatewayFiles, err := devgateway.FilesFor(localKeycloakTargetName(r.namespace))
		if err != nil {
			return KeycloakInstance{}, err
		}
		workloadBase = publicBase
		trustBundle, err = os.ReadFile(gatewayFiles.CA)
		if err != nil {
			return KeycloakInstance{}, err
		}
	}

	return KeycloakInstance{
		StateDir:         files.Dir,
		EndpointBaseURL:  files.PublicURL,
		PublicBaseURL:    publicBase,
		WorkloadBaseURL:  workloadBase,
		TrustBundle:      trustBundle,
		PublicHTTPClient: publicClient,
		AdminHTTPClient:  adminClient,
		AdminUsername:    adminUsername,
		AdminPassword:    adminPassword,
	}, nil
}

func localKeycloakTargetName(namespace string) string {
	if value := strings.TrimSpace(namespace); value != "" {
		return value
	}
	return "local"
}

// A first shared consumer must establish the installation server origin before
// applying its realm-local frontend URL. Retained explicit origins stay owned by
// installation reconciliation; native loopback origins migrate through that path.
func prepareApplicationKeycloakCanonicalURL(runtime KeycloakRuntime, namespace string, files KeycloakFiles, publicBase string) error {
	if files.SharedSQL != nil {
		if err := setCoreKeycloakCanonicalURL(runtime, namespace, files); err != nil {
			return err
		}
	}
	return setApplicationKeycloakCanonicalURL(files, publicBase)
}

// Shared application realms use their own frontendUrl attribute. Their
// reconciliation must preserve the installation and master realm authority.
func setApplicationKeycloakCanonicalURL(files KeycloakFiles, publicBase string) error {
	if files.SharedSQL != nil {
		values, err := readProtectedEnv(files.Env)
		if err != nil {
			return err
		}
		publicBase = values["BASEHARBOR_KEYCLOAK_CANONICAL_URL"]
		if strings.TrimSpace(publicBase) == "" {
			publicBase = files.PublicURL
		}
	}
	return SetKeycloakCanonicalURL(files, publicBase)
}

func localKeycloakPublicBaseURL(app application.Manifest, namespace string, runtime KeycloakRuntime, files KeycloakFiles) (string, error) {
	if !isDevelopmentIdentityEnvironment(app.Environment) {
		return files.PublicURL, nil
	}
	placement, err := application.ResolveProviderPlacement(app, capability.ProviderKeycloak)
	if err != nil {
		return "", err
	}
	target := localKeycloakTargetName(namespace)
	var host string
	switch placement.Scope {
	case capability.ScopeShared:
		host, err = devaccess.SharedHost(target, "identity")
	case capability.ScopeApplication:
		host, err = devaccess.ApplicationHost(target, app.Name, "identity")
	case capability.ScopeExternal:
		return "", errors.New("external OIDC has no managed Keycloak public URL")
	}
	if err != nil {
		return "", err
	}
	return devgateway.URLForRuntime(target, host, runtime), nil
}

func ensureLocalKeycloakDevelopmentRoute(ctx context.Context, app application.Manifest, namespace string, runtime KeycloakRuntime, issuer serviceaccess.Issuer, files KeycloakFiles) error {
	placement, err := application.ResolveProviderPlacement(app, capability.ProviderKeycloak)
	if err != nil {
		return err
	}
	target := localKeycloakTargetName(namespace)
	var owner, key, host string
	switch placement.Scope {
	case capability.ScopeShared:
		owner = "shared/keycloak"
		key = owner + "/login"
		host, err = devaccess.SharedHost(target, "identity")
	case capability.ScopeApplication:
		owner = "app/" + app.Name + "/" + app.Environment
		key = owner + "/identity"
		host, err = devaccess.ApplicationHost(target, app.Name, "identity")
	case capability.ScopeExternal:
		return errors.New("external OIDC has no managed Keycloak development route")
	}
	if err != nil {
		return err
	}
	route := devgateway.Route{
		Key:        key,
		Host:       host,
		Upstream:   "https://" + devaccess.ProviderAlias(files.Project, "identity") + ":8443",
		Network:    files.ConsumerNetwork,
		TrustFile:  files.PublicAccess.Material.CA,
		ServerName: files.PublicAccess.Material.ServerName,
	}
	return devgateway.UpsertOwnerRoutes(ctx, runtime, issuer, target, owner, []devgateway.Route{route})
}

func keycloakClientSecretPath(instance KeycloakInstance, realm string) string {
	return filepath.Join(instance.StateDir, "scopes", realm, "client-secret")
}
