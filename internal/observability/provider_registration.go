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
	// RuntimeOwner is transient evidence from the verified realization of an
	// application or shared provider. It is never stored in the signal registry.
	RuntimeOwner ProviderSignalRuntimeOwner
	// Legacy, when set, makes the registration migrate the pre-scoping source
	// of record INSIDE its own single mutation (card 0428-168): the legacy
	// entry is re-booked onto a derived, project-scoped identity BEFORE the
	// (ID, provider) replacement runs, so the registration can never silently
	// drop a source that predates the ID scoping.
	Legacy *LegacyReconciliation
}

// ProviderSignalRuntimeOwner binds an application to the runtime project
// selected by the verified provider realization.
type ProviderSignalRuntimeOwner struct {
	Application string
	Project     string
}

func RegisterProviderSignals(registration ProviderSignalRegistration) error {
	if strings.TrimSpace(registration.ID) == "" {
		return errors.New("provider observability registration requires id")
	}
	if err := registration.Descriptor.Validate(); err != nil {
		return fmt.Errorf("provider observability descriptor: %w", err)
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
		if err := registration.RuntimeOwner.validateTarget(source.Target, source.OwnerApplication); err != nil {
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

func (owner ProviderSignalRuntimeOwner) validateTarget(target, application string) error {
	target = strings.TrimSpace(target)
	if !strings.HasPrefix(target, "runtime://") {
		return nil
	}
	project, _, ok := ParseRuntimeTarget(target)
	if !ok {
		return errors.New("runtime target is malformed")
	}
	if strings.TrimSpace(owner.Application) == "" || strings.TrimSpace(owner.Project) == "" {
		return errors.New("runtime target requires ownership evidence")
	}
	if application != owner.Application || project != owner.Project {
		return errors.New("runtime target does not match the verified application and project")
	}
	return nil
}
