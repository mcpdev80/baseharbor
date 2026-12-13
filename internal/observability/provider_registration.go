package observability

import (
	"errors"
	"fmt"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/capability"
)

// ProviderSignalRegistration binds a provider integration descriptor to one
// concrete runtime instance. Multiple signal kinds intentionally share ID so
// Remove(ID) tears down all BaseHarbor-owned observability registrations for
// that provider instance.
type ProviderSignalRegistration struct {
	ID               string
	Descriptor       capability.IntegrationDescriptor
	Class            SourceClass
	Scope            capability.ProviderScope
	SharingBoundary  string
	OwnerApplication string
	Enabled          map[SignalKind]bool
	Signals          map[string]ProviderSignalRuntime
	// OwnershipNamespace and OwnershipEnvironment are the TRANSIENT,
	// non-persisted registration-context metadata of card 0428-190: the store
	// namespace and the manifest environment of the resolved application the
	// registration realizes, from the SAME runtime configuration as the owner.
	// They are never written into the registry. validateRegistrationTargetOwnership
	// reconstructs the canonical runtime resource project with the SAME builder
	// the resolved caller edge used (application.RuntimeProjectNameForStore:
	// "baseharbor-" + normalized namespace + "-" + owner + "-" + environment,
	// owner and environment through the projectToken normalization) and
	// requires EXACT equality with OwnershipAnchor. A missing/empty anchor,
	// missing metadata, a reconstruction mismatch or a foreign owner is
	// rejected fail closed; there is no owner split by prefix/suffix. Bare
	// host:port targets stay permitted as the explicit external-endpoint
	// contract of the Telemetry, Logs and Tempo registrations and are not
	// runtime ownership proof, so they need no anchor or metadata. The stored
	// Signal.Target (including shared installation projects) keeps its grammar
	// unchanged; app ownership is never inferred from it.
	OwnershipNamespace   string
	OwnershipEnvironment string
	// OwnershipAnchor is the canonical runtime resource project
	// (application.RuntimeProjectNameForStore) of the resolved application the
	// registration realizes, computed once at the resolved caller edge and
	// never written into the registry.
	OwnershipAnchor string
	// Legacy, when set, makes the registration migrate the pre-scoping source
	// of record INSIDE its own single mutation (card 0428-168): the legacy
	// entry is re-booked onto a derived, project-scoped identity BEFORE the
	// (ID, provider) replacement runs, so the registration can never silently
	// drop a source that predates the ID scoping.
	Legacy *LegacyReconciliation
}

func RegisterProviderSignals(registration ProviderSignalRegistration) error {
	if strings.TrimSpace(registration.ID) == "" {
		return errors.New("provider observability registration requires id")
	}
	if err := registration.Descriptor.Validate(); err != nil {
		return fmt.Errorf("provider observability descriptor: %w", err)
	}
	if err := validateRegistrationTargetOwnership(registration); err != nil {
		return err
	}
	declared := make(map[string]capability.ProviderObservabilitySignal, len(registration.Descriptor.Observability.Signals))
	for _, signal := range registration.Descriptor.Observability.Signals {
		declared[signal.Name] = signal
	}
	for name := range registration.Signals {
		signal, ok := declared[name]
		if !ok {
			return fmt.Errorf("provider %q runtime signal %q is not declared", registration.Descriptor.Provider.Kind, name)
		}
		if !signal.Collectable() {
			return fmt.Errorf("provider %q runtime signal %q is not collectable (status %q)", registration.Descriptor.Provider.Kind, name, signal.Status)
		}
	}

	desired := make([]SignalSource, 0, len(registration.Descriptor.Observability.Signals))
	for _, signal := range registration.Descriptor.Observability.Signals {
		if !signal.Collectable() {
			continue
		}
		kind, err := signalKind(signal.Kind)
		if err != nil {
			return err
		}
		if registration.Enabled != nil && !registration.Enabled[kind] {
			continue
		}
		runtimeSignal, ok := registration.Signals[signal.Name]
		if !ok {
			return fmt.Errorf("provider %q supported signal %q has no runtime realization", registration.Descriptor.Provider.Kind, signal.Name)
		}
		source := SignalSource{
			ID:                 registration.ID,
			Kind:               kind,
			Provider:           registration.Descriptor.Provider.Kind,
			Class:              registration.Class,
			Scope:              registration.Scope,
			SharingBoundary:    registration.SharingBoundary,
			OwnerApplication:   registration.OwnerApplication,
			Network:            runtimeSignal.Network,
			Target:             runtimeSignal.Target,
			Protocol:           signal.Protocol,
			Path:               signal.Path,
			Mode:               signal.Mode,
			SemanticConvention: signal.SemanticConvention,
			Verification:       signal.Verification,
			Security:           runtimeSignal.Security,
		}
		if err := source.Validate(); err != nil {
			return fmt.Errorf("register provider %q signal %q: %w", registration.Descriptor.Provider.Kind, signal.Name, err)
		}
		desired = append(desired, source)
	}

	path, err := registryPath()
	if err != nil {
		return err
	}
	var registrationErr error
	err = mutate(path, func(sources []SignalSource) ([]SignalSource, error) {
		if legacy := registration.Legacy; legacy != nil {
			sources = RebookLegacySignals(*legacy, sources, registration.ID)
			// 0428-078: converge the caller's OWN interim "<provider>:<project>"
			// record of the superseding provider onto the registration identity
			// in the SAME mutation. The pre-scoping pass above runs first and
			// never books onto "<provider>:<project>" (its derived grammar
			// carries a third segment), so the two passes cannot chase each
			// other's output. The exact (ID, provider) match PLUS the owner
			// binding (PreTargetReconciliation.OwnerApplication) leaves a
			// foreign installation's interim record verbatim even when the
			// lossy project grammar makes the interim ID collide; the owner
			// guard below still rejects converging onto an ID a DIFFERENT
			// owner holds.
			if legacy.PreTarget != nil {
				sources = RebookPreTargetSignals(*legacy.PreTarget, sources, registration.ID)
			}
		}
		// Normalization-boundary guard (card 0428-166, review 20cb0051 P1):
		// the Keycloak signal ID carries the installation project, whose
		// grammar runs the name through projectToken (lowercase, "." -> "-"),
		// plus the raw validated Target name ("keycloak:<project>@<target>",
		// identityprovider keycloakRegistrationID). Two DISTINCT names
		// normalizing to the same project on one Target still build the SAME
		// registrationID, and the (ID, provider) replacement below would
		// otherwise let the second registration silently overwrite the first
		// owner's source. Fail closed: a registrationID already held by a
		// DIFFERENT owner is rejected (no owner vanishes); the same owner is
		// idempotent. Distinct Targets no longer collide at all — their
		// Target-scoped IDs differ.
		for _, existing := range sources {
			if existing.ID == registration.ID && existing.Provider == registration.Descriptor.Provider.Kind &&
				existing.OwnerApplication != "" && existing.OwnerApplication != registration.OwnerApplication {
				// Keep any successful legacy rebooking from this same locked
				// mutation, while refusing to replace the scoped owner's source.
				// Returning an error from the callback would make mutateChanged
				// discard every callback edit, including that migration.
				registrationErr = fmt.Errorf("observability registration id %q already owned by %q, not %q: registration rejected (0428-166 normalization collision guard)", registration.ID, existing.OwnerApplication, registration.OwnerApplication)
				return sources, nil
			}
		}
		out := sources[:0]
		for _, existing := range sources {
			if existing.ID == registration.ID && existing.Provider == registration.Descriptor.Provider.Kind {
				continue
			}
			out = append(out, existing)
		}
		out = append(out, desired...)
		return out, nil
	})
	if err != nil {
		return err
	}
	return registrationErr
}

// validateRegistrationTargetOwnership proves runtime target ownership inside
// the registration context (card 0428-190, owner decision via internal fact
// 270): every runtime:// target of the registration must parse in the
// canonical grammar (ParseRuntimeTarget), and the registration must carry the
// transient ownership anchor OwnershipAnchor — the canonical runtime resource
// project application.RuntimeProjectNameForStore computed at the resolved
// caller edge. The validator parses that anchor and requires its owner to
// equal OwnerApplication EXACTLY; a missing/empty anchor, a malformed anchor
// or an anchor owned by a foreign application is rejected fail closed,
// before any registry mutation. The stored Signal.Target is NOT the ownership
// proof and its project is never compared against the owner: production
// runtime targets legitimately carry shared installation projects
// ("bh-<target>-core-shared/...") and identity grammars that do not embed the
// bare application name, so a shared target alone is not a rejection reason
// when the exact transient owner anchor is present. Bare host:port targets
// stay permitted: they are the explicit external-endpoint contract of the
// existing Telemetry, Logs and Tempo registrations and are NOT runtime
// ownership proof, so they require neither an anchor nor a target parse.
func validateRegistrationTargetOwnership(registration ProviderSignalRegistration) error {
	owner := strings.TrimSpace(registration.OwnerApplication)
	namespace := strings.TrimSpace(registration.OwnershipNamespace)
	environment := strings.TrimSpace(registration.OwnershipEnvironment)
	anchor := strings.TrimSpace(registration.OwnershipAnchor)
	for name, signal := range registration.Signals {
		target := strings.TrimSpace(signal.Target)
		if !strings.HasPrefix(target, "runtime://") {
			continue
		}
		if _, _, ok := ParseRuntimeTarget(target); !ok {
			return fmt.Errorf("register provider %q signal %q: runtime target %q is malformed: registration rejected (0428-190)", registration.Descriptor.Provider.Kind, name, target)
		}
		if owner == "" {
			return fmt.Errorf("register provider %q signal %q: runtime target %q requires a registration owner application: registration rejected (0428-190)", registration.Descriptor.Provider.Kind, name, target)
		}
		if anchor == "" {
			return fmt.Errorf("register provider %q signal %q: runtime target %q requires the transient runtime ownership anchor: registration rejected (0428-190)", registration.Descriptor.Provider.Kind, name, target)
		}
		if environment == "" {
			return fmt.Errorf("register provider %q signal %q: runtime target %q requires the transient registration environment: registration rejected (0428-190)", registration.Descriptor.Provider.Kind, name, target)
		}
		// Namespace-aware exact verification (Professor X decision, card
		// 0428-190): reconstruct the canonical runtime resource project with
		// the SAME builder the resolved caller edge used for the anchor
		// (CanonicalRuntimeProjectName) and require EXACT equality. There is
		// no owner split by prefix/suffix: "baseharbor-ci-ci-alpha-dev" with
		// namespace "ci" and environment "dev" is proven only by owner
		// "ci-alpha"; the bare owner "alpha" reconstructs a different project
		// and fails closed. The builder runs owner, namespace and environment
		// through the same lossy projectToken rule (lowercase, dots to
		// hyphens), so the owner "my.identity" is proven by its normalized
		// project "baseharbor-my-identity-dev".
		expected := CanonicalRuntimeProjectName(namespace, owner, environment)
		if expected == "" {
			return fmt.Errorf("register provider %q signal %q: runtime ownership context (namespace %q, owner %q, environment %q) is malformed: registration rejected (0428-190)", registration.Descriptor.Provider.Kind, name, namespace, owner, environment)
		}
		if anchor != expected {
			return fmt.Errorf("register provider %q signal %q: runtime ownership anchor %q does not match the canonical resource project %q reconstructed from owner %q, namespace %q, environment %q: foreign owner rejected (0428-190)", registration.Descriptor.Provider.Kind, name, anchor, expected, owner, namespace, environment)
		}
	}
	return nil
}

// CanonicalRuntimeProjectName reconstructs the canonical runtime resource
// project of a registration context with the SAME builder and token rule the
// resolved caller edge uses for the ownership anchor (mirroring
// application.RuntimeProjectNameForStore, exported here so the registration
// caller edge and the registry validator share ONE builder and the
// observability package stays free of an application import): owner,
// namespace and environment run through the lossy projectToken rule
// (lowercase, dots to hyphens, trimmed hyphens); an empty namespace selects
// the implicit local target form "baseharbor-<owner>-<environment>". An owner
// or environment that normalizes to nothing yields "" so the caller fails
// closed instead of accepting a malformed context.
func CanonicalRuntimeProjectName(namespace, ownerApplication, environment string) string {
	owner := projectTokenOwnerToken(ownerApplication)
	env := projectTokenOwnerToken(environment)
	if owner == "" || env == "" {
		return ""
	}
	namespaceToken := projectTokenOwnerToken(namespace)
	if namespaceToken == "" {
		return "baseharbor-" + owner + "-" + env
	}
	return "baseharbor-" + namespaceToken + "-" + owner + "-" + env
}

// projectTokenOwnerToken normalizes a registering owner application the same
// lossy way the canonical project grammars normalize names (internal/runtime
// project_names.go projectToken: lowercase, dots to hyphens, trimmed hyphens)
// so the exact equality check against a parsed anchor owner token compares
// like with like: the owner "my.identity" is anchored as "my-identity", and
// an owner that normalizes to nothing fails closed.
func projectTokenOwnerToken(ownerApplication string) string {
	token := strings.ToLower(strings.TrimSpace(ownerApplication))
	token = strings.ReplaceAll(token, ".", "-")
	return strings.Trim(token, "-")
}
