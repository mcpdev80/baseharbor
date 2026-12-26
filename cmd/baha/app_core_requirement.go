package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/identityprovider"
	"github.com/mcpdev80/baseharbor/internal/machine"
	platformopenbao "github.com/mcpdev80/baseharbor/internal/openbao"
	"github.com/mcpdev80/baseharbor/internal/providers/runtime/podman"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// Resolve only through the existing Target registry and native provider plan.
// Registration is projected in memory; only the normal apply owner persists it.
func resolveApplicationLifecycleFootprint(resolved resolvedApplication) (application.Footprint, error) {
	return resolveApplicationLifecycleFootprintWithFacts(resolved, nil)
}

func resolveApplicationLifecycleFootprintWithFacts(resolved resolvedApplication, observations map[string]application.ProviderFact) (application.Footprint, error) {
	snapshot, preferences, err := applicationLifecycleSnapshot(resolved, observations)
	if err != nil {
		return application.Footprint{}, err
	}
	footprint, err := application.ResolveFootprint(resolved.Manifest, snapshot, preferences)
	return footprint, classifyApplicationResolutionError(err)
}

func applicationLifecycleSnapshot(resolved resolvedApplication, observations map[string]application.ProviderFact) (application.ResolutionSnapshot, []application.ProviderPreference, error) {
	return applicationLifecycleSnapshotContext(context.Background(), resolved, observations)
}

func applicationLifecycleSnapshotContext(ctx context.Context, resolved resolvedApplication, observations map[string]application.ProviderFact) (application.ResolutionSnapshot, []application.ProviderPreference, error) {
	// A poisoned registry (two records claiming one application_id) breaks the
	// projection reads below with a bare sentinel wrap; classify it once here
	// into the structured inventory error so EVERY planning surface — this
	// snapshot, the union plan and the footprint — fails closed with the same
	// repair text (0427-175).
	registry, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		return application.ResolutionSnapshot{}, nil, classifyInventoryConflict(err)
	}
	planned, err := application.PreviewReferenceProviderRegistryAt(resolved.TargetStateRoot, resolved.Manifest)
	if err != nil {
		return application.ResolutionSnapshot{}, nil, classifyInventoryConflict(err)
	}
	// Adapter availability is execution admission, not a veto on read-only
	// consequence planning. Preserve the actual selected offers and bindings.
	existing := map[string]bool{}
	for _, instance := range registry.Instances {
		existing[instance.ID] = true
	}
	contract, err := application.PortableContractFromManifest(resolved.Manifest)
	if err != nil {
		return application.ResolutionSnapshot{}, nil, err
	}
	requested := map[capability.Requirement]bool{}
	for _, requirement := range contract.Capabilities {
		requested[requirement] = true
	}
	if contract.Secrets.Managed {
		requested[capability.Requirement{Kind: capability.Secrets, Name: "default"}] = true
	}
	var preferences []application.ProviderPreference
	actualBindings := make([]capability.ProviderBinding, 0, len(planned.Bindings))
	knownBindings := make(map[capability.ProviderBinding]bool, len(planned.Bindings))
	for _, binding := range planned.Bindings {
		if binding.ApplicationID != resolved.Manifest.ApplicationID || binding.Environment != resolved.Manifest.Environment {
			actualBindings = append(actualBindings, binding)
			knownBindings[binding] = true
			continue
		}
		requirement := capability.Requirement{Kind: binding.Resource.Kind, Name: binding.Resource.Name}
		if requested[requirement] {
			preferences = append(preferences, application.ProviderPreference{Requirement: requirement, InstanceID: binding.ProviderInstanceID, ProviderKind: binding.Resource.Provider})
		}
		// Keep a binding only if the selected provider is already applied. A
		// newly selected replacement remains a preference until the normal
		// acknowledged apply publishes it; the old binding is handled by the
		// replacement planners below.
		for _, old := range registry.Bindings {
			if old == binding {
				actualBindings = append(actualBindings, binding)
				knownBindings[binding] = true
				break
			}
		}
	}
	// A removed capability may still have an applied binding in Target state.
	// Preserve that binding as retained ownership without reviving it as desired
	// intent. For still-requested capabilities, the projected provider above is
	// the desired selection and the change planners compare it with actual state.
	for _, binding := range registry.Bindings {
		if binding.ApplicationID != resolved.Manifest.ApplicationID || binding.Environment != resolved.Manifest.Environment {
			continue
		}
		requirement := capability.Requirement{Kind: binding.Resource.Kind, Name: binding.Resource.Name}
		if requested[requirement] || knownBindings[binding] {
			continue
		}
		actualBindings = append(actualBindings, binding)
		knownBindings[binding] = true
	}
	planned.Bindings = actualBindings
	snapshot := application.ResolutionSnapshot{DependencyRoots: []string{}, Target: resolved.Target.Name, Registry: planned, Facts: map[string]application.ProviderFact{}}
	snapshot.DependencyRoots, err = application.RuntimeDependencyRoots(resolved.Manifest, planned)
	if err != nil {
		return application.ResolutionSnapshot{}, nil, err
	}
	for _, instance := range planned.Instances {
		// Standalone native realizations use service-access PKI without a
		// management installation. Embedded provider dependencies remain in
		// their canonical renderer; no unrelated provider bundle is inferred.
		fact := application.ProviderFact{Target: resolved.Target.Name, Core: application.CoreNotRequired, State: application.ProviderNewRequired, Dependencies: []string{}}
		if instance.Provider.Kind == capability.ProviderOpenBao {
			fact.Core = application.CoreRequired
			fact.Dependencies = []string{application.RuntimeStorageDependencyID(resolved.Target.Name)}
		}
		if instance.Scope == capability.ScopeShared && instance.Ownership == capability.OwnershipBaseHarbor && (instance.Provider.Kind == capability.ProviderPostgreSQL || instance.Provider.Kind == capability.ProviderValkey) {
			module := application.SharedBackendRuntimeDependency(resolved.Target.Name, instance.Provider.Kind)
			fact.Dependencies = []string{module.ID}
		}
		if existing[instance.ID] {
			// Registry presence is not a live or stopped-state observation.
			fact.State = application.ProviderUnverifiable
		}
		if instance.Ownership == capability.OwnershipExternal {
			fact.State, fact.Core = application.ProviderUnverifiable, application.CoreNotRequired
			fact.Dependencies = []string{}
		}
		if observation, ok := observations[instance.ID]; ok && existing[instance.ID] {
			fact = observation
		}
		if instance.Provider.Kind == capability.ProviderKeycloak && instance.Ownership == capability.OwnershipBaseHarbor {
			var dependencyErr error
			fact, dependencyErr = appendIdentitySQLDependency(resolved, instance, fact, observations, &snapshot)
			if dependencyErr != nil {
				return application.ResolutionSnapshot{}, nil, dependencyErr
			}
		}
		snapshot.Facts[instance.ID] = fact
	}
	appendSharedBackendDependencyObservations(resolved, observations, &snapshot)
	if err := appendApplicationBrokerDependencies(resolved, observations, &snapshot); err != nil {
		return application.ResolutionSnapshot{}, nil, err
	}
	if _, err := appendManagementProviderDependencies(ctx, resolved, observations, &snapshot); err != nil {
		return application.ResolutionSnapshot{}, nil, err
	}
	// Observe backing modules in the same resolver without creating competing
	// selectable offers or another persistent ownership record. Identity may
	// reference this exact module even when the desired app has no broker.
	storage := application.RuntimeStorageDependency(resolved.Target.Name)
	needed := false
	retainedBroker := false
	for _, fact := range snapshot.Facts {
		for _, id := range fact.Dependencies {
			needed = needed || id == storage.ID
			retainedBroker = retainedBroker || id == storage.ID && fact.State != application.ProviderNewRequired
		}
	}
	if needed {
		snapshot.Ancillary = append(snapshot.Ancillary, storage)
		fact := application.ProviderFact{Target: resolved.Target.Name, State: application.ProviderNewRequired, Core: application.CoreRequired, Dependencies: []string{}, Ancillary: true, OwnerReference: "runtime/" + bhruntime.SharedProjectName(resolved.Target.Name)}
		if retainedBroker {
			fact.State = application.ProviderUnverifiable
		}
		if observation, ok := observations[storage.ID]; ok {
			fact = observation
		}
		snapshot.Facts[storage.ID] = fact
	}
	return snapshot, preferences, nil
}

// Translate domain outcomes once at the common CLI/JSON/MCP/HTTP consumer.
// Existing machine error envelopes and exit-code mappings remain authoritative.
func classifyApplicationResolutionError(err error) error {
	if err == nil {
		return nil
	}
	var existing *machine.Error
	if errors.As(err, &existing) {
		return err
	}
	var resolution *application.ResolutionError
	if !errors.As(err, &resolution) {
		return err
	}
	code := machine.ErrorInternal
	resource := resolution.InstanceID
	next := "Reconcile the existing Target provider binding and dependency inventory before retrying; no provider was mutated."
	causeCode := "provider_resolution_" + strings.ReplaceAll(resolution.Code, "-", "_")
	if resolution.Consumer != "" && resolution.Code == "missing-dependency" {
		// The union resolver attributes a failed edge to the authoritative
		// consumer that references it. A stale reference left by another
		// application's record is therefore reported as the concrete conflict
		// it is, naming that consumer and its recovery owner.
		causeCode = "provider_stale_consumer_dependency"
		resource = resolution.Consumer
		next = fmt.Sprintf("Consumer %q references provider realization %q, which no longer exists on the Target. Restore that realization or release the named consumer through its own lifecycle owner, then rerun the last command; no provider was mutated.",
			resolution.Consumer, resolution.InstanceID)
	} else if resolution.Consumer != "" {
		// ResolveProviderPlan annotates all resolver failures with their owner,
		// not only missing dependency edges. Keep conflict/incompatibility
		// causes precise instead of misreporting them as stale consumers.
		next = fmt.Sprintf("Resolve provider selection for consumer %q and retry; no provider was mutated.", resolution.Consumer)
	}
	switch resolution.Code {
	case "missing", "missing-dependency":
		code = machine.ErrorNotFound
		if resolution.Consumer == "" {
			if resolution.InstanceID == "" {
				// An unmaterialized requirement names no instance; the
				// requirement itself is the resource the operator can act on.
				resource = string(resolution.Requirement.Kind) + "/" + resolution.Requirement.Name
			}
			next = fmt.Sprintf("Materialize or reconcile the provider realization %q, then rerun the last command; no provider was mutated.", resource)
		}
	case "incompatible", "dependency-cycle":
		code = machine.ErrorValidationFailed
	case "ambiguous", "binding-conflict":
		code = machine.ErrorConflict
	case "foreign", "foreign-target":
		code = machine.ErrorOwnershipAmbiguous
	}
	diagnostic := applicationResolutionDiagnostic{
		Code: resolution.Code, Consumer: resolution.Consumer, InstanceID: resolution.InstanceID,
		Requirement: string(resolution.Requirement.Kind) + "/" + resolution.Requirement.Name,
	}
	return &machine.Error{Code: code, CauseCode: causeCode, Message: err.Error(), Resource: resource, Next: next, Details: diagnostic, Cause: err}
}

// applicationResolutionDiagnostic contains only stable resolver identifiers.
// It lets proposal failures retain the actual failing edge without exposing
// filesystem paths, registry payloads, or runtime credentials.
type applicationResolutionDiagnostic struct {
	Code        string `json:"resolution_code"`
	Consumer    string `json:"consumer,omitempty"`
	InstanceID  string `json:"instance_id,omitempty"`
	Requirement string `json:"requirement,omitempty"`
}

func requireResolvedApplicationCore(ctx context.Context, resolved resolvedApplication, in io.Reader, out io.Writer) error {
	if err := preflightRepositoryWorkload(resolved); err != nil {
		return err
	}
	footprint, err := resolveApplicationLifecycleFootprint(resolved)
	if err != nil {
		return err
	}
	if len(footprint.Requirements) == 0 && !application.HasExplicitWorkload(resolved.Manifest) {
		return &machine.Error{Code: machine.ErrorInvalidWorkload, CauseCode: "workload_missing", Message: "Application has no supported workload or requested runtime services.", Next: "Add a supported Compose workload and initialize the application before starting it."}
	}
	if footprint.Core == application.CoreUnknown {
		return &machine.Error{Code: machine.ErrorCapabilityMissing, CauseCode: "provider_dependencies_unverifiable", Message: "Selected consumer dependencies have no verified realization inventory.", Next: "Resolve the existing consumption and Target dependency bindings before applying."}
	}
	if _, err := resolveApplicationProviderPlan(resolved, nil); err != nil {
		return err
	}
	return nil
}

// Materialization belongs to the acknowledged mutation phase, never to the
// read-only prerequisite decision used by init and plan.
func materializeResolvedApplicationBroker(ctx context.Context, resolved resolvedApplication, in io.Reader, out io.Writer) error {
	if !application.RequiresRuntimeBroker(resolved.Manifest) {
		return nil
	}
	// The broker's actual authorization/PKI dependency is OpenBao and its
	// selected SQL storage. Identity is not a dependency of this realization.
	selected := withTargetOverride(ctx, resolved.Target.Name)
	options := runtimeUpOptions{Yes: true, HA: application.ComponentHA(resolved.Manifest, "secrets"), ControlPlaneOnly: true}
	origin, root, unlock, err := prepareAppControlPlaneOrigin(selected, resolved)
	defer unlock()
	if err != nil {
		return err
	}
	if origin != nil {
		selected = context.WithValue(selected, appControlPlaneCreationKey{}, origin)
	}
	if err := materializeControlPlaneProviders(selected, in, out, options); err != nil {
		return err
	}
	if err := ensureRepositoryOpenBaoReady(selected, in, out, io.Discard, options); err != nil || origin == nil || !origin.nativeAbsent {
		return err
	}
	provider, files, err := openBaoRuntime(selected)
	if err != nil {
		return err
	}
	if err := platformopenbao.CheckManager(selected, provider, files); err != nil {
		return fmt.Errorf("verify application control-plane manager: %w", err)
	}
	project := targetRuntimeProjectName(resolved.Target)
	inventory, err := bhruntime.ExistingControlPlaneRuntimeInventory(root, project)
	if err != nil {
		return err
	}
	if files != inventory.Files {
		return errors.New("application control-plane projection differs from its runtime owner")
	}
	if _, err := provider.InspectProjectResources(selected, project, inventory.Resources); err != nil {
		return fmt.Errorf("verify application control-plane resource ownership: %w", err)
	}
	return recordAppControlPlaneOrigin(root, project, *origin)
}

// Hold the runtime owner lock across deferred readiness and potential creation.
// The apply caller already holds its deployment lock and validated candidate.
func prepareAppControlPlaneOrigin(ctx context.Context, resolved resolvedApplication) (*appControlPlaneOrigin, string, func(), error) {
	noUnlock := func() {}
	recheck, deferred := ctx.Value(deferredRepositoryOpenBaoReadinessKey{}).(deferredRepositoryOpenBaoReadiness)
	record := resolved.DeploymentRecord
	_, coreBound := ctx.Value(coreAuthorityContextKey{}).(deployment.ResolvedTarget)
	originEligible := !coreBound && appControlPlaneOriginEligible(resolved) && record != nil && record.Consent != nil &&
		record.Identity == resolved.DeploymentIdentity && record.Identity.Validate() == nil &&
		record.Source.Kind == "repository" && record.Source.Digest != "" &&
		record.Applied.RuntimeProvider == resolved.Target.RuntimeProvider && record.Observed.State == "applying"
	if !deferred && !(originEligible && isFreshCorelessSecretsAbsence(ctx)) {
		return nil, "", noUnlock, nil
	}
	root, err := targetRuntimeStateRoot(resolved.Target)
	if err != nil {
		return nil, "", noUnlock, err
	}
	unlock, err := coreinstallation.AcquireLifecycleLock(root)
	if err != nil {
		return nil, "", noUnlock, err
	}
	// The early repository observation only deferred readiness. Recheck the
	// same predicate under the runtime owner lock before starting providers.
	if deferred {
		if err := recheck(ctx, resolved); err != nil {
			return nil, "", unlock, err
		}
	}
	if !originEligible {
		return nil, "", unlock, nil
	}
	origin, err := appControlPlaneOriginBeforeCreation(ctx, resolved, root)
	return origin, root, unlock, err
}

func appControlPlaneOriginBeforeCreation(ctx context.Context, resolved resolvedApplication, root string) (*appControlPlaneOrigin, error) {
	target, err := effectiveTarget(ctx)
	if err != nil || appControlPlaneTargetBinding(target) != appControlPlaneTargetBinding(resolved.Target) ||
		filepath.Dir(root) != resolved.TargetStateRoot || !isFreshCorelessSecretsAbsence(ctx) {
		return nil, err
	}
	state, err := coreinstallation.Load(root)
	if err != nil || !state.Ready || state.Spec.Target != target.Name || state.Spec.Runtime != target.RuntimeProvider {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "installation.json", ".installation.lock", "docker-engine.json":
		default:
			return nil, nil
		}
	}
	absent, err := identityprovider.CoreIdentityRuntimeAbsent(resolved.TargetStateRoot, target.Name)
	if err != nil || !absent {
		return nil, err
	}
	return &appControlPlaneOrigin{
		InstallationID: state.ID, TargetBinding: appControlPlaneTargetBinding(target),
		DeploymentID: resolved.DeploymentIdentity.DeploymentID, ConsentDigest: resolved.DeploymentRecord.Consent.Digest,
	}, nil
}

type appControlPlaneCreationKey struct{}

func ensureFreshAppControlPlaneFiles(ctx context.Context, provider bhruntime.RuntimeProvider, root string, planned bhruntime.Files, ports bhruntime.Ports, identityProject string) (bhruntime.Files, error) {
	if err := verifyFreshAppControlPlaneProjection(ctx, provider, root, planned, ports, identityProject); err != nil {
		return bhruntime.Files{}, err
	}
	return bhruntime.EnsureFilesForProjectAndResources(root, planned.Project, planned.ResourceProject, ports, planned.HA)
}

// Render under the Target's private state root so failed native inspection
// never creates a canonical runtime owner. The caller holds the owner lock.
func verifyFreshAppControlPlaneProjection(ctx context.Context, provider bhruntime.RuntimeProvider, root string, planned bhruntime.Files, ports bhruntime.Ports, identityProject string) (err error) {
	stage, err := os.MkdirTemp(filepath.Dir(root), ".control-plane-preview-")
	if err != nil {
		return fmt.Errorf("create private application control-plane preview: %w", err)
	}
	defer func() {
		if cleanupErr := os.RemoveAll(stage); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove private application control-plane preview: %w", cleanupErr))
		}
	}()

	files, err := bhruntime.EnsureFilesForProjectAndResources(stage, planned.Project, planned.ResourceProject, ports, planned.HA)
	if err != nil {
		return err
	}
	inventory, err := bhruntime.ExistingControlPlaneRuntimeInventory(stage, planned.Project)
	if err != nil {
		return err
	}
	if inventory.Files != files {
		return errors.New("application control-plane preview differs from the planned runtime owner")
	}
	if provider.Kind() == bhruntime.ProviderPodman {
		// Check the renderer's real Quadlet names as well as Compose aliases.
		// A foreign container at the Quadlet name need not advertise our labels.
		services := append(append([]string{}, inventory.SQLServices...), inventory.SecretsServices...)
		project, err := podman.RenderComposeProjectQuadlets(files.Compose, files.Env, files.Project, services...)
		if err != nil {
			return err
		}
		for _, service := range services {
			inventory.Resources = append(inventory.Resources, bhruntime.ProjectResource{Kind: "container", Name: project.Containers[service]})
		}
	}
	absent, err := appControlPlaneProjectionAbsent(ctx, provider, inventory, identityProject)
	if err != nil {
		return err
	}
	if !absent {
		return errors.New("application control-plane creation found existing native resources")
	}
	return nil
}

func appControlPlaneProjectionAbsent(ctx context.Context, provider bhruntime.RuntimeProvider, inventory bhruntime.ControlPlaneRuntimeInventory, identityProject string) (bool, error) {
	for _, project := range []string{inventory.Files.Project, identityProject} {
		existing, err := provider.ListOwnedProjectResources(ctx, project)
		if err != nil || len(existing) != 0 {
			return false, err
		}
	}
	existing, err := provider.InspectProjectResources(ctx, inventory.Files.Project, inventory.Resources)
	return err == nil && len(existing) == 0, err
}

// All read surfaces share the same desired plan and Target resolver snapshot.
type applicationLifecyclePlan struct {
	application.Plan
	Footprint         application.Footprint        `json:"footprint"`
	RetainedResources []capability.ProviderBinding `json:"retained_resources,omitempty"`
	ProviderPlan      application.ProviderPlan     `json:"provider_plan"`
}

func buildResolvedApplicationPlan(ctx context.Context, resolved resolvedApplication) (applicationLifecyclePlan, error) {
	return buildResolvedApplicationPlanWithFacts(ctx, resolved, observeApplicationProviderFacts(ctx, resolved))
}

// buildResolvedApplicationPlanWithFacts lets callers that already took a
// provider observation use the same fresh facts for their snapshot and plan.
func buildResolvedApplicationPlanWithFacts(ctx context.Context, resolved resolvedApplication, observations map[string]application.ProviderFact) (applicationLifecyclePlan, error) {
	plan, err := application.BuildPlan(resolved.Manifest)
	if err != nil {
		return applicationLifecyclePlan{}, err
	}
	snapshot, preferences, err := applicationLifecycleSnapshotContext(ctx, resolved, observations)
	if err != nil {
		return applicationLifecyclePlan{}, err
	}
	footprint, err := application.ResolveFootprint(resolved.Manifest, snapshot, preferences)
	if err != nil {
		return applicationLifecyclePlan{}, classifyApplicationResolutionError(err)
	}
	retained, err := removedApplicationProviderBindings(resolved)
	if err != nil {
		return applicationLifecyclePlan{}, err
	}
	union, err := resolveApplicationProviderPlanFromSnapshot(resolved, snapshot, preferences)
	if err != nil {
		return applicationLifecyclePlan{}, err
	}
	requests := applicationProviderChangeRequests(union)
	requests, err = nativeBackendChangeRequestsForPlan(resolved, requests)
	if err != nil {
		return applicationLifecyclePlan{}, err
	}
	requests, err = standaloneProviderVersionChangeRequestsForPlan(ctx, resolved, requests)
	if err != nil {
		return applicationLifecyclePlan{}, err
	}
	requests, err = backendBindingChangeRequests(resolved, union, requests)
	if err != nil {
		return applicationLifecyclePlan{}, err
	}
	requests, err = externalReceiverChangeRequests(resolved, requests)
	if err != nil {
		return applicationLifecyclePlan{}, err
	}
	requests, err = externalIdentityChangeRequests(resolved, requests)
	if err != nil {
		return applicationLifecyclePlan{}, err
	}
	if len(requests) > 0 {
		impact, err := resolveApplicationProviderImpact(ctx, resolved, snapshot, union, requests)
		if err != nil {
			return applicationLifecyclePlan{}, err
		}
		union.Impact = &impact
	}
	return applicationLifecyclePlan{Plan: plan, Footprint: footprint, RetainedResources: retained, ProviderPlan: union}, nil
}

func removedApplicationProviderBindings(resolved resolvedApplication) ([]capability.ProviderBinding, error) {
	registry, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		return nil, err
	}
	contract, err := application.PortableContractFromManifest(resolved.Manifest)
	if err != nil {
		return nil, err
	}
	requested := map[capability.Requirement]bool{}
	for _, requirement := range contract.Capabilities {
		requested[requirement] = true
	}
	if contract.Secrets.Managed {
		requested[capability.Requirement{Kind: capability.Secrets, Name: "default"}] = true
	}
	var removed []capability.ProviderBinding
	for _, binding := range registry.Bindings {
		if binding.ApplicationID == resolved.Manifest.ApplicationID && (binding.Environment == "" || binding.Environment == resolved.Manifest.Environment) && !requested[capability.Requirement{Kind: binding.Resource.Kind, Name: binding.Resource.Name}] {
			removed = append(removed, binding)
		}
	}
	return removed, nil
}

func checkRetainedApplicationProviderOwnership(ctx context.Context, resolved resolvedApplication) error {
	return reconcileRetainedApplicationProviderOwnership(ctx, resolved, false)
}

// retainedOwnershipFailure carries one unverified retained provider instance
// from the ownership seam to the diagnostic path (0428-293 REVISE).
type retainedOwnershipFailure struct {
	Instance capability.ProviderInstance
	Fact     application.ProviderFact
	Observed bool
}

// retainedOwnershipFailures is the typed aggregate carrier of every unverified
// retained provider instance. It rides as the Cause of the typed machine.Error
// so the diagnostic path can explain each provider while the refusal itself
// stays byte-compatible (0428-293 REVISE).
type retainedOwnershipFailures struct {
	Failures []retainedOwnershipFailure
}

func (e *retainedOwnershipFailures) Error() string {
	return fmt.Sprintf("%d retained provider instances could not be verified", len(e.Failures))
}

// reconcileRetainedApplicationProviderOwnership performs the same ownership
// proof for preflight and for the authorized destroy mutation. Preflight only
// validates; the authorized path may reclaim proven never-realized owners.
// Every unverified retained provider is collected so the diagnostic path can
// explain each one (0428-293 REVISE).
func reconcileRetainedApplicationProviderOwnership(ctx context.Context, resolved resolvedApplication, reclaim bool) error {
	registry, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		return err
	}
	facts := observeApplicationProviderFacts(ctx, resolved)
	var reclaimIDs []string
	var unverified []retainedOwnershipFailure
	for _, instance := range registry.Instances {
		if instance.Scope != capability.ScopeApplication || instance.OwnerApplicationID != resolved.Manifest.ApplicationID || (instance.OwnerEnvironment != "" && instance.OwnerEnvironment != resolved.Manifest.Environment) {
			continue
		}
		if len(registry.BindingsForProviderInstance(instance.ID)) == 0 {
			if resolvedRuntimeProjectionAbsent(resolved) {
				absent, err := retainedProviderOwnershipVerifiedAbsent(ctx, resolved, instance)
				if err != nil {
					unverified = append(unverified, retainedOwnershipFailure{Instance: instance})
					continue
				}
				if absent {
					// A successful absence proof is read-only during plan and
					// preflight. The authorized destroy path repeats the proof
					// under the target lifecycle lock before reclaiming it.
					if reclaim {
						reclaimIDs = append(reclaimIDs, instance.ID)
					}
					continue
				}
			}
			fact, verified := facts[instance.ID]
			if !verified || (fact.State != application.ProviderRunning && fact.State != application.ProviderStoppedOwned) || fact.Containers.Value == nil {
				unverified = append(unverified, retainedOwnershipFailure{Instance: instance, Fact: fact, Observed: verified})
				continue
			}
		}
	}
	if len(unverified) > 0 {
		return retainedOwnershipAggregateError(unverified)
	}
	for _, instanceID := range reclaimIDs {
		if err := reclaimUnboundRetainedProviderOwner(resolved, instanceID); err != nil {
			return err
		}
	}
	return nil
}

// retainedOwnershipAggregateError builds the typed fail-closed refusal that
// carries every unverified provider instance in its Cause chain (0428-293
// REVISE). The Resource field keeps the first instance for byte-compatible
// single-provider behavior; the aggregate carries the full set.
func retainedOwnershipAggregateError(failures []retainedOwnershipFailure) error {
	agg := &retainedOwnershipFailures{Failures: failures}
	return &machine.Error{
		Code:      machine.ErrorOwnershipAmbiguous,
		CauseCode: "retained_provider_ownership_unverified",
		Resource:  failures[0].Instance.ID,
		Message:   "Retained provider ownership could not be verified through its canonical deployment and native renderer.",
		Next:      "Inspect the existing owner and retry; runtime and data ownership remain available.",
		Cause:     agg,
	}
}

// resolvedRuntimeProjectionAbsent reports that the application runtime
// projection was never materialized (the distinct ErrRuntimeNotApplied state,
// not a damaged projection). It is the deployment-side half of the
// never-realized proof in checkRetainedApplicationProviderOwnership.
func resolvedRuntimeProjectionAbsent(resolved resolvedApplication) bool {
	_, err := application.ExistingRuntimeFiles(resolved.Store, resolved.Manifest)
	return errors.Is(err, application.ErrRuntimeNotApplied)
}

var retainedProviderRuntimeForApplication = func(ctx context.Context, resolved resolvedApplication) (bhruntime.RuntimeProvider, error) {
	return detectRuntimeForApplication(ctx, resolved, bhruntime.CapabilityResourceOwnership)
}

// retainedProviderOwnershipCheck is the seam the destroy preflight runs for the
// "retained provider ownership" check (0428-293). The shared ownership proof
// (0428-286) stays the single authority; the destroy execution wraps it so the
// redacted per-provider causes are recorded on its own failure-cause collector.
var retainedProviderOwnershipCheck = func(ctx context.Context, resolved resolvedApplication) error {
	return reconcileRetainedApplicationProviderOwnership(ctx, resolved, false)
}

// retainedProviderOwnershipVerifiedAbsent proves absence through a successful
// runtime inventory scoped to the canonical application project or selected
// provider resources.
func retainedProviderOwnershipVerifiedAbsent(ctx context.Context, resolved resolvedApplication, instance capability.ProviderInstance) (bool, error) {
	provider, err := retainedProviderRuntimeForApplication(ctx, resolved)
	if err != nil {
		return false, err
	}
	registry, err := (capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}).Load()
	if err != nil {
		return false, err
	}
	var project string
	var resources []bhruntime.ProjectResource
	switch {
	case instance.Provider.Kind == capability.ProviderRuntimeBroker || instance.Provider.Kind == capability.ProviderCaddy:
		files := application.RuntimeFilesFor(resolved.Store, resolved.Manifest)
		project = files.Project
		resources, err = provider.ListOwnedProjectResources(ctx, project)
		if err != nil {
			return false, err
		}
		return len(resources) == 0, nil
	case applicationNativeBackendInstance(instance, resolved.Manifest):
		files := application.RuntimeFilesFor(resolved.Store, resolved.Manifest)
		project = files.Project
		resources, err = application.NativeBackendInstanceResources(resolved.Manifest, files, instance)
	default:
		inventory, inventoryErr := existingStandaloneProviderInventory(resolved, provider, instance, registry)
		if inventoryErr != nil {
			return false, inventoryErr
		}
		project, resources = inventory.project, inventory.resources
	}
	if err != nil {
		return false, err
	}
	if len(resources) == 0 {
		return false, nil
	}
	found, err := provider.InspectProjectResources(ctx, project, resources)
	if err != nil {
		return false, err
	}
	return len(found) == 0, nil
}

// reclaimUnboundRetainedProviderOwner removes one verified never-realized,
// unbound, BaseHarbor-owned application provider instance under the registry
// lock. The live entry is re-verified inside the mutation: any drift (a
// binding appeared, ownership or scope changed) refuses instead of deleting.
func reclaimUnboundRetainedProviderOwner(resolved resolvedApplication, instanceID string) error {
	store := capability.RegistryStore{Path: filepath.Join(resolved.TargetStateRoot, "provider-registry.json")}
	return store.Update(func(current *capability.Registry) error {
		found := false
		for _, live := range current.Instances {
			if live.ID != instanceID {
				continue
			}
			found = true
			if live.Scope != capability.ScopeApplication || live.Ownership != capability.OwnershipBaseHarbor ||
				live.OwnerApplicationID != resolved.Manifest.ApplicationID || (live.OwnerEnvironment != "" && live.OwnerEnvironment != resolved.Manifest.Environment) ||
				len(current.BindingsForProviderInstance(live.ID)) != 0 {
				return &machine.Error{Code: machine.ErrorOwnershipAmbiguous, CauseCode: "retained_provider_ownership_unverified", Resource: live.ID, Message: "Retained provider ownership changed during verification.", Next: "Inspect the existing owner and retry; runtime and data ownership remain available."}
			}
			break
		}
		if !found {
			return nil
		}
		kept := make([]capability.ProviderInstance, 0, len(current.Instances))
		for _, live := range current.Instances {
			if live.ID == instanceID {
				continue
			}
			kept = append(kept, live)
		}
		current.Instances = kept
		return nil
	})
}

// Observe existing native owners even after their capability leaves desired
// intent. The common resolver remains the sole dependency/removal authority.
func observeApplicationProviderFacts(ctx context.Context, resolved resolvedApplication) map[string]application.ProviderFact {
	facts := observeIdentityProviderFacts(ctx, resolved)
	observeBrokerProviderFacts(ctx, resolved, facts)
	observeSharedBackendProviderFacts(ctx, resolved, facts)
	observeApplicationBrokerFacts(ctx, resolved, facts)
	owners, err := applicationRuntimeOwners(resolved)
	if err == nil {
		for _, owner := range owners {
			observeStandaloneProviderFacts(ctx, owner, facts)
			observeNativeBackendProviderFacts(ctx, owner, facts)
			observeApplicationExposureFacts(ctx, owner, facts)
		}
	}
	return facts
}
