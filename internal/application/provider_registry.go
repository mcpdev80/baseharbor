package application

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/provider/builtin"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// deploymentInventory lists the deployment identities present on one Target.
// It is the seam the binding garbage collection depends on: a successful call
// returning zero records proves no deployment exists on the Target (a binding
// whose instance still exists is therefore dangling and must be collected),
// while a lookup failure (an unavailable Target) must be distinguished from that
// success-empty case so a live binding is never dropped on a mere lookup error.
type deploymentInventory interface {
	// targetDeploymentIDs returns the deployment records present on the target,
	// and a nil error when the inventory was read. A zero-length slice with a
	// nil error means the Target is reachable but empty.
	targetDeploymentIDs(target string) ([]deployment.DeploymentRecord, error)
}

// recordDeploymentInventory is the production inventory backed by the
// authoritative deployment registry.
type recordDeploymentInventory struct{}

func (recordDeploymentInventory) targetDeploymentIDs(target string) ([]deployment.DeploymentRecord, error) {
	return deployment.ListDeployments(target)
}

// inventory resolves the deployment inventory, overridable in tests.
var inventory deploymentInventory = recordDeploymentInventory{}

const providerRegistryFile = "provider-registry.json"
const runtimeMetricsRegistryResource = "@runtime-sources"

func referenceProviderRegistryStore() (capability.RegistryStore, error) {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return capability.RegistryStore{}, err
	}
	return referenceProviderRegistryStoreAt(dataDir)
}

func referenceProviderRegistryStoreAt(dataDir string) (capability.RegistryStore, error) {
	dataDir = filepath.Clean(dataDir)
	if dataDir == "." || dataDir == "" {
		return capability.RegistryStore{}, fmt.Errorf("provider registry data root is required")
	}
	return capability.RegistryStore{Path: filepath.Join(dataDir, providerRegistryFile)}, nil
}

// CheckReferenceProviderRegistry validates the protected provider registry and
// simulates the desired application reconciliation without writing it. Lifecycle
// callers use this during preflight so invalid provider metadata fails before
// any runtime or workload mutation.
func CheckReferenceProviderRegistry(m Manifest) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return CheckReferenceProviderRegistryAt(dataDir, m)
}

func CheckReferenceProviderRegistryAt(dataDir string, m Manifest) error {
	_, err := PreviewReferenceProviderRegistryAt(dataDir, m)
	return err
}

// PreviewReferenceProviderRegistryAt uses the existing provider registration
// plan without writing Target state. Removed capability instances retain their
// ownership; releasing a binding does not reclaim a provider.
func PreviewReferenceProviderRegistryAt(dataDir string, m Manifest) (capability.Registry, error) {
	store, err := referenceProviderRegistryStoreAt(dataDir)
	if err != nil {
		return capability.Registry{}, err
	}
	registry, err := store.Load()
	if err != nil {
		return capability.Registry{}, err
	}
	releaseManagedBindingsPreservingInstances(&registry, dataDir, m)
	if err := registerReferenceProvidersAt(dataDir, &registry, m); err != nil {
		return capability.Registry{}, err
	}
	return registry, registry.Validate()
}

func releaseManagedBindingsPreservingInstances(registry *capability.Registry, dataDir string, m Manifest) {
	instances := append([]capability.ProviderInstance(nil), registry.Instances...)
	// Applications own their references to external offers, not the foreign
	// infrastructure. Project the complete desired deployment binding set;
	// normal reconciliation publishes it only after acknowledged verification.
	registry.ReleaseApplicationDeployment(m.ApplicationID, m.Environment)
	// Garbage collect bindings that survive the app-scoped release as orphans:
	// a binding whose provider instance no longer exists, or whose deployment
	// identity has no record on the Target, is residue from an interrupted
	// destroy that never reconciled again. Drop it so provider-registry.json
	// cannot accumulate state that only a hand edit can clean.
	collectDanglingBindingsAt(registry, dataDir)
	registry.Instances = instances
}

// collectDanglingBindings removes provider bindings that no longer describe a
// live deployment. A binding is dangling when its ProviderInstanceID references
// no existing instance (interrupted destroy leaving a phantom reference) or when
// its deployment identity has no matching record on the Target (ListDeployments
// returns nothing for it). Bindings whose instance still exists but is referenced
// by a live deployment are retained unchanged. This is binding-only GC: it never
// touches provider instances and never reclaims a provider.
func collectDanglingBindings(registry *capability.Registry) {
	// This compatibility seam has no Target identity. Do not guess default:
	// callers without a canonical Target root get only instance-integrity GC.
	collectDanglingBindingsAt(registry, "")
}

func collectDanglingBindingsAt(registry *capability.Registry, dataDir string) {
	if registry == nil {
		return
	}
	referencedInstances := make(map[string]struct{}, len(registry.Instances))
	for i := range registry.Instances {
		referencedInstances[registry.Instances[i].ID] = struct{}{}
	}
	// Distinguish a successful empty inventory from a lookup failure. An empty
	// successful inventory proves the Target carries no deployment for this
	// binding, so a binding that still names a live instance is dangling and
	// must be collected. A lookup failure leaves the inventory nil, so only the
	// instance-referenced rule applies and no binding whose instance still
	// exists is dropped on the strength of an unreachable Target.
	targetDeployments, err := targetDeploymentIDs(dataDir)
	if err != nil {
		targetDeployments = nil
	}
	bindings := make([]capability.ProviderBinding, 0, len(registry.Bindings))
	for i := range registry.Bindings {
		binding := registry.Bindings[i]
		if isDanglingBinding(binding, referencedInstances, targetDeployments) {
			continue
		}
		bindings = append(bindings, binding)
	}
	registry.Bindings = bindings
}

// isDanglingBinding reports whether a single binding describes a deployment that
// no longer exists: either its provider instance is gone, or its deployment
// identity has no record on the Target. A binding whose instance still exists is
// retained so live applications never lose their registry.
func isDanglingBinding(binding capability.ProviderBinding, referencedInstances map[string]struct{}, targetDeployments map[deploymentBindingIdentity]struct{}) bool {
	if _, instanceExists := referencedInstances[binding.ProviderInstanceID]; !instanceExists {
		return true
	}
	if targetDeployments == nil {
		// No Target reachable: this binding still points at a live instance.
		return false
	}
	key := deploymentBindingIdentity{applicationID: binding.ApplicationID, environment: strings.TrimSpace(binding.Environment)}
	_, exists := targetDeployments[key]
	return !exists
}

type deploymentBindingIdentity struct {
	applicationID string
	environment   string
}

// targetDeploymentIDs returns the deployment identities for dataDir only when
// it is the canonical state root of a Target. Other roots (including the
// installation-wide provider registry and temporary caller-owned stores) have
// no trustworthy Target identity and fail closed.
func targetDeploymentIDs(dataDir string) (map[deploymentBindingIdentity]struct{}, error) {
	target := filepath.Base(filepath.Clean(dataDir))
	expected, err := deployment.TargetStateRoot(target)
	if err != nil {
		return nil, err
	}
	actualAbs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	expectedAbs, err := filepath.Abs(expected)
	if err != nil || actualAbs != expectedAbs {
		return nil, fmt.Errorf("provider registry root does not identify a canonical Target")
	}
	for dir := actualAbs; ; dir = filepath.Dir(dir) {
		info, statErr := os.Lstat(dir)
		if statErr != nil && !os.IsNotExist(statErr) || statErr == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			return nil, fmt.Errorf("provider registry Target path is not a trusted directory")
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	records, err := inventory.targetDeploymentIDs(target)
	if err != nil {
		return nil, err
	}
	result := make(map[deploymentBindingIdentity]struct{}, len(records))
	for _, record := range records {
		identity := record.Identity
		result[deploymentBindingIdentity{applicationID: identity.ApplicationID, environment: identity.Environment}] = struct{}{}
		// Legacy bindings without an environment can refer to any deployment
		// of their application on this Target.
		result[deploymentBindingIdentity{applicationID: identity.ApplicationID}] = struct{}{}
	}
	return result, nil
}

func ReconcileReferenceProviderRegistry(m Manifest, additional ...capability.Resource) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return ReconcileReferenceProviderRegistryAt(dataDir, m, additional...)
}

func ReconcileReferenceProviderRegistryAt(dataDir string, m Manifest, additional ...capability.Resource) error {
	store, err := referenceProviderRegistryStoreAt(dataDir)
	if err != nil {
		return err
	}
	return store.Update(func(registry *capability.Registry) error {
		releaseManagedBindingsPreservingInstances(registry, dataDir, m)
		if err := registerReferenceProvidersAt(dataDir, registry, m); err != nil {
			return err
		}
		return registerAdditionalProviderResources(registry, m, additional)
	})
}

func CheckAdditionalProviderResources(m Manifest, additional []capability.Resource) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return CheckAdditionalProviderResourcesAt(dataDir, m, additional)
}

func CheckAdditionalProviderResourcesAt(dataDir string, m Manifest, additional []capability.Resource) error {
	store, err := referenceProviderRegistryStoreAt(dataDir)
	if err != nil {
		return err
	}
	registry, err := store.Load()
	if err != nil {
		return err
	}
	releaseManagedBindingsPreservingInstances(&registry, dataDir, m)
	if err := registerReferenceProvidersAt(dataDir, &registry, m); err != nil {
		return err
	}
	if err := registerAdditionalProviderResources(&registry, m, additional); err != nil {
		return err
	}
	return registry.Validate()
}

func registerAdditionalProviderResources(registry *capability.Registry, m Manifest, resources []capability.Resource) error {
	for _, resource := range resources {
		if resource.Application != m.Name {
			return fmt.Errorf("additional provider resource belongs to application %q, expected %q", resource.Application, m.Name)
		}
		if err := bindProviderResource(registry, m, resource); err != nil {
			return err
		}
	}
	return nil
}

func bindProviderResource(registry *capability.Registry, m Manifest, resource capability.Resource) error {
	placement, err := ResolveProviderPlacement(m, resource.Provider)
	if err != nil {
		return err
	}
	if placement.Scope == capability.ScopeExternal {
		instance, err := registry.ResolvePlacement(resource.Provider, placement, m.ApplicationID)
		if err != nil {
			return fmt.Errorf("resolve registered external provider %q for %s: %w; register it first with 'baha platform provider add'", placement.ExternalReference, resource.Provider, err)
		}
		return registry.BindDeployment(resource, m.ApplicationID, m.Environment, instance.ID)
	}
	instance, err := referenceProviderInstance(m, resource)
	if err != nil {
		return err
	}
	if err := registry.Register(instance); err != nil {
		return err
	}
	return registry.BindDeployment(resource, m.ApplicationID, m.Environment, instance.ID)
}

func CheckControlPlaneDestroySafe() error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return CheckControlPlaneDestroySafeAt(dataDir)
}

func CheckControlPlaneDestroySafeAt(dataDir string) error {
	store, err := referenceProviderRegistryStoreAt(dataDir)
	if err != nil {
		return err
	}
	registry, err := store.Load()
	if err != nil {
		return err
	}
	if len(registry.Bindings) != 0 {
		return fmt.Errorf("provider registry still contains %d application binding(s); destroy managed applications before the control plane", len(registry.Bindings))
	}
	for _, instance := range registry.Instances {
		if instance.Scope == capability.ScopeApplication {
			return fmt.Errorf("provider registry still contains application-scoped provider %q; destroy managed applications before the control plane", instance.ID)
		}
	}
	return nil
}

func RegisteredProviderPlacement(m Manifest, provider capability.ProviderKind) (capability.ProviderPlacement, bool, error) {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return capability.ProviderPlacement{}, false, err
	}
	return RegisteredProviderPlacementAt(dataDir, m, provider)
}

func RegisteredProviderPlacementAt(dataDir string, m Manifest, provider capability.ProviderKind) (capability.ProviderPlacement, bool, error) {
	store, err := referenceProviderRegistryStoreAt(dataDir)
	if err != nil {
		return capability.ProviderPlacement{}, false, err
	}
	registry, err := store.Load()
	if err != nil {
		return capability.ProviderPlacement{}, false, err
	}

	var matched *capability.ProviderInstance
	for _, binding := range registry.Bindings {
		if binding.ApplicationID != m.ApplicationID || binding.Resource.Provider != provider {
			continue
		}
		bindingEnvironment := strings.TrimSpace(binding.Environment)
		if bindingEnvironment != "" && bindingEnvironment != strings.TrimSpace(m.Environment) {
			continue
		}
		var instance *capability.ProviderInstance
		for i := range registry.Instances {
			if registry.Instances[i].ID == binding.ProviderInstanceID {
				instance = &registry.Instances[i]
				break
			}
		}
		if instance == nil {
			return capability.ProviderPlacement{}, false, fmt.Errorf("provider registry binding references missing provider instance %q", binding.ProviderInstanceID)
		}
		if matched != nil && matched.ID != instance.ID {
			return capability.ProviderPlacement{}, false, fmt.Errorf("application %q has ambiguous provider placement for %q", m.Name, provider)
		}
		copy := *instance
		matched = &copy
	}
	if matched == nil {
		return capability.ProviderPlacement{}, false, nil
	}

	placement := capability.ProviderPlacement{
		Scope:             matched.Scope,
		SharingBoundary:   matched.SharingBoundary,
		Ownership:         matched.Ownership,
		ExternalReference: matched.Reference,
	}
	if err := placement.Validate(); err != nil {
		return capability.ProviderPlacement{}, false, fmt.Errorf("registered provider placement for %s: %w", provider, err)
	}
	return placement, true, nil
}

func ReleaseApplicationProviderRegistry(m Manifest) error {
	dataDir, err := bhruntime.DataDir("")
	if err != nil {
		return err
	}
	return ReleaseApplicationProviderRegistryAt(dataDir, m)
}

// Release runtime consumer references while preserving every existing owner.
// External resources are never deletion targets of reference release.
func ReleaseApplicationProviderReferencesAt(dataDir string, m Manifest) error {
	store, err := referenceProviderRegistryStoreAt(dataDir)
	if err != nil {
		return err
	}
	return store.Update(func(registry *capability.Registry) error {
		instances := append([]capability.ProviderInstance(nil), registry.Instances...)
		registry.ReleaseApplicationDeployment(m.ApplicationID, m.Environment)
		registry.Instances = instances
		return nil
	})
}

func ReleaseApplicationProviderRegistryAt(dataDir string, m Manifest) error {
	store, err := referenceProviderRegistryStoreAt(dataDir)
	if err != nil {
		return err
	}
	return store.Update(func(registry *capability.Registry) error {
		var retained []capability.ProviderInstance
		for _, instance := range registry.Instances {
			if instance.Scope == capability.ScopeShared {
				retained = append(retained, instance)
			}
		}
		registry.ReleaseApplicationDeployment(m.ApplicationID, m.Environment)
		for _, instance := range retained {
			if err := registry.Register(instance); err != nil {
				return err
			}
		}
		return nil
	})
}

func registerReferenceProviders(registry *capability.Registry, m Manifest) error {
	return registerReferenceProvidersAt("", registry, m)
}

func registerReferenceProvidersAt(dataDir string, registry *capability.Registry, m Manifest) error {
	if dataDir != "" {
		prefs, err := DesiredProviderPreferencesAt(dataDir, m)
		if err != nil {
			return err
		}
		if err := ValidateProviderPreferencesAt(dataDir, m, prefs); err != nil {
			return err
		}
		m = WithProviderPreferences(m, prefs)
	}
	contract, err := PortableContractFromManifest(m)
	if err != nil {
		return err
	}
	resources, err := ResolveCapabilityResources(contract)
	if err != nil {
		return err
	}
	// Runtime permission delivery uses the existing OpenBao realization even
	// when the application does not request managed secrets. Register that
	// dependency without manufacturing a portable capability or binding.
	if RequiresRuntimeBroker(m) && !m.Services.Secrets {
		resource := capability.Resource{Application: m.Name, Kind: capability.Secrets, Name: "default", Provider: capability.ProviderOpenBao}
		instance, err := referenceProviderInstance(m, resource)
		if err != nil {
			return err
		}
		if instance.Ownership != capability.OwnershipBaseHarbor {
			return fmt.Errorf("runtime broker requires its supported managed OpenBao realization")
		}
		if err := registry.Register(instance); err != nil {
			return err
		}
	}

	var metricsPolicy MetricsDeploymentPolicy
	metricsPolicyResolved := false
	resolveMetricsPolicy := func() (MetricsDeploymentPolicy, error) {
		if metricsPolicyResolved {
			return metricsPolicy, nil
		}
		metricsPolicy, err = MetricsPolicy(m)
		if err != nil {
			return MetricsDeploymentPolicy{}, err
		}
		metricsPolicyResolved = true
		return metricsPolicy, nil
	}

	for _, resource := range resources {
		if resource.Kind == capability.Metrics {
			policy, err := resolveMetricsPolicy()
			if err != nil {
				return err
			}
			if !policy.Enabled || !policy.Collect[MetricsSourceApplication] {
				continue
			}
		}

		if handled, err := preferredProviderResourceAt(dataDir, registry, m, resource); handled || err != nil {
			if err != nil {
				return err
			}
			continue
		}
		placement, err := ResolveProviderPlacement(m, resource.Provider)
		if err != nil {
			return err
		}
		if dataDir != "" && placement.Scope == capability.ScopeExternal {
			if err := projectExternalProviderOfferAt(dataDir, registry, resource.Provider, placement, m.ApplicationID); err != nil {
				return err
			}
		}
		if err := bindProviderResource(registry, m, resource); err != nil {
			return err
		}
	}

	if HasRuntimeMetricsPermissions(m) {
		policy, err := resolveMetricsPolicy()
		if err != nil {
			return err
		}
		if policy.Enabled && policy.Collect[MetricsSourceApplication] {
			resource := capability.Resource{
				Application: m.Name,
				Kind:        capability.Metrics,
				Name:        runtimeMetricsRegistryResource,
				Provider:    capability.ProviderPrometheus,
			}
			if err := bindProviderResource(registry, m, resource); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReferenceProviderInstanceForRegistration resolves the canonical shared
// provider instance for a provider without an application manifest. It backs
// persisting the control-plane OpenBao realization after 'baha up', where no
// application manifest is available but the shared baseharbor-owned realization
// must still be recorded in the provider registry.
func ReferenceProviderInstanceForRegistration(resource capability.Resource) (capability.ProviderInstance, error) {
	// Control-plane provider instances describe the managed platform itself;
	// application placement overrides must not change that identity.
	placement, err := DefaultProviderPlacement(resource.Provider)
	if err != nil {
		return capability.ProviderInstance{}, err
	}
	bundled, err := builtin.Lookup(resource.Provider)
	if err != nil {
		return capability.ProviderInstance{}, err
	}
	if err := capability.ValidateProviderPlacement(bundled.Integration, placement); err != nil {
		return capability.ProviderInstance{}, err
	}
	instance := capability.ProviderInstance{
		ProviderID:       bundled.ID,
		ProviderVersion:  bundled.Version,
		ProviderProtocol: bundled.Integration.Protocol,
		Provider:         bundled.Integration.Provider,
		Scope:            placement.Scope,
		SharingBoundary:  placement.SharingBoundary,
		Ownership:        placement.Ownership,
		Reference:        placement.ExternalReference,
	}
	if instance.Provider.Kind == "" {
		return capability.ProviderInstance{}, fmt.Errorf("no reference provider registry mapping for %q", resource.Provider)
	}
	if instance.Scope == capability.ScopeShared {
		instance.ID = sharedProviderInstanceID(instance.Provider.Kind, placement.SharingBoundary)
	} else {
		return capability.ProviderInstance{}, fmt.Errorf("unsupported provider scope %q", placement.Scope)
	}
	return instance, nil
}

// ReferenceProviderInstance exposes the canonical native realization of one
// capability resource for read-only choice surfaces. It publishes nothing.
func ReferenceProviderInstance(m Manifest, resource capability.Resource) (capability.ProviderInstance, error) {
	return referenceProviderInstance(m, resource)
}

func referenceProviderInstance(m Manifest, resource capability.Resource) (capability.ProviderInstance, error) {
	placement, err := ResolveProviderPlacement(m, resource.Provider)
	if err != nil {
		return capability.ProviderInstance{}, err
	}

	bundled, err := builtin.Lookup(resource.Provider)
	if err != nil {
		return capability.ProviderInstance{}, err
	}
	instance := capability.ProviderInstance{
		ProviderID:       bundled.ID,
		ProviderVersion:  bundled.Version,
		ProviderProtocol: bundled.Integration.Protocol,
		Provider:         bundled.Integration.Provider,
		Scope:            placement.Scope,
		SharingBoundary:  placement.SharingBoundary,
		Ownership:        placement.Ownership,
		Reference:        placement.ExternalReference,
	}
	if instance.Provider.Kind == "" {
		return capability.ProviderInstance{}, fmt.Errorf("no reference provider registry mapping for %q", resource.Provider)
	}

	switch placement.Scope {
	case capability.ScopeShared:
		instance.ID = sharedProviderInstanceID(resource.Provider, placement.SharingBoundary)
	case capability.ScopeApplication:
		instance.ID = applicationProviderInstanceID(resource.Provider, m, resource.Name)
		instance.OwnerApplicationID = m.ApplicationID
		instance.OwnerApplication = m.Name
		instance.OwnerEnvironment = m.Environment
	case capability.ScopeExternal:
		instance.ID = externalProviderInstanceID(resource.Provider, placement.ExternalReference)
	default:
		return capability.ProviderInstance{}, fmt.Errorf("unsupported provider scope %q", placement.Scope)
	}
	return instance, nil
}

func sharedProviderInstanceID(provider capability.ProviderKind, boundary string) string {
	if boundary == "" {
		switch provider {
		case capability.ProviderOpenBao:
			return "openbao/control-plane"
		default:
			return string(provider) + "/shared"
		}
	}
	return fmt.Sprintf("%s/shared/%s", provider, ProviderPlacementNameToken(boundary))
}

func applicationProviderInstanceID(provider capability.ProviderKind, m Manifest, resourceName string) string {
	switch provider {
	case capability.ProviderPostgreSQL, capability.ProviderValkey:
		return fmt.Sprintf("%s/application/%s/%s/%s", provider, m.ApplicationID, ProviderPlacementNameToken(m.Environment), ProviderPlacementNameToken(resourceName))
	default:
		return fmt.Sprintf("%s/application/%s/%s", provider, m.ApplicationID, ProviderPlacementNameToken(m.Environment))
	}
}

func externalProviderInstanceID(provider capability.ProviderKind, reference string) string {
	if provider == capability.ProviderExternalOTLP && reference == "default" {
		return "external-otlp/default"
	}
	return fmt.Sprintf("%s/external/%s", provider, ProviderPlacementNameToken(reference))
}
