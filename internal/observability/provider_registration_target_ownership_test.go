package observability

import (
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
)

// Card 0428-190 regressions: runtime target ownership must be proven in the
// registration context. Every runtime:// target of a registration requires
// the transient, non-persisted ownership context — the canonical anchor
// OwnershipAnchor plus the OwnershipNamespace/OwnershipEnvironment metadata of
// the same runtime configuration. The validator reconstructs the canonical
// runtime resource project with the SAME builder the resolved caller edge used
// (CanonicalRuntimeProjectName: owner, namespace and environment through the
// lossy projectToken rule, lowercase and dots to hyphens) and requires EXACT
// equality with the anchor; a missing/empty anchor, missing metadata, a
// malformed context or a foreign owner is rejected fail closed before any
// registry mutation. There is no owner split by prefix/suffix. Bare host:port
// targets stay permitted as the explicit external-endpoint contract of the
// Telemetry, Logs and Tempo registrations and are not runtime ownership
// proof, so they need no anchor or metadata. The stored Signal.Target
// (including shared installation projects such as "bh-<target>-core-shared/...")
// keeps its grammar unchanged and is never compared against the owner.

func targetOwnershipRegistration(owner, namespace, environment, anchor, target string) ProviderSignalRegistration {
	return ProviderSignalRegistration{
		ID:               "keycloak:bh-target-alpha-identity-dev@alpha-target",
		Descriptor:       capability.KeycloakIntegration,
		Class:            SourceApplicationProvider,
		Scope:            capability.ScopeApplication,
		OwnerApplication: owner,
		Enabled:          map[SignalKind]bool{SignalMetrics: true},
		Signals: map[string]ProviderSignalRuntime{
			"keycloak-metrics": {
				Network: "baseharbor-alpha-dev",
				Target:  target,
			},
		},
		OwnershipAnchor:      anchor,
		OwnershipNamespace:   namespace,
		OwnershipEnvironment: environment,
	}
}

const targetOwnershipRuntimeTarget = "runtime://bh-target-alpha-identity-dev/keycloak@alpha-target:9000"

// TestRegisterProviderSignalsAcceptsOwnedRuntimeTargetWithExactAnchor proves
// the positive path: a runtime:// target registers when the transient anchor
// equals the canonical project reconstructed from the owner, namespace and
// environment. The stored target keeps its shared installation-project grammar
// — a shared target alone is NOT a rejection reason when the exact transient
// owner anchor is present.
func TestRegisterProviderSignalsAcceptsOwnedRuntimeTargetWithExactAnchor(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

	err := RegisterProviderSignals(targetOwnershipRegistration("alpha", "", "dev", "baseharbor-alpha-dev", targetOwnershipRuntimeTarget))
	if err != nil {
		t.Fatalf("owned runtime target with exact anchor must register: %v", err)
	}
	sources, err := ListAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if source.Provider == capability.ProviderKeycloak && source.ID == "keycloak:bh-target-alpha-identity-dev@alpha-target" {
			if source.Target != targetOwnershipRuntimeTarget {
				t.Fatalf("stored target must stay verbatim, got %q", source.Target)
			}
			if source.OwnerApplication != "alpha" {
				t.Fatalf("stored owner = %q, want alpha", source.OwnerApplication)
			}
			return
		}
	}
	t.Fatal("the owned runtime target registration did not reach the registry")
}

// TestRegisterProviderSignalsRejectsMissingOrEmptyOwnershipContext proves the
// fail-closed half of the missing-owner/missing-anchor contract: a runtime://
// target without the transient anchor (or with a blank one), without the
// registration owner application or without the environment metadata is
// rejected — all before any registry mutation.
func TestRegisterProviderSignalsRejectsMissingOrEmptyOwnershipContext(t *testing.T) {
	for _, tc := range []struct {
		name        string
		owner       string
		namespace   string
		environment string
		anchor      string
	}{
		{name: "missing anchor", owner: "alpha", environment: "dev", anchor: ""},
		{name: "blank anchor", owner: "alpha", environment: "dev", anchor: "   "},
		{name: "missing owner application", owner: "", environment: "dev", anchor: "baseharbor-alpha-dev"},
		{name: "missing environment", owner: "alpha", anchor: "baseharbor-alpha-dev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
			err := RegisterProviderSignals(targetOwnershipRegistration(tc.owner, tc.namespace, tc.environment, tc.anchor, targetOwnershipRuntimeTarget))
			if err == nil {
				t.Fatal("runtime target without a provable ownership context must be rejected")
			}
			if !strings.Contains(err.Error(), "0428-190") {
				t.Fatalf("rejection must name the card contract, got: %v", err)
			}
			sources, err := ListAll()
			if err != nil {
				t.Fatal(err)
			}
			if len(sources) != 0 {
				t.Fatalf("rejected registration must not mutate the registry: %#v", sources)
			}
		})
	}
}

// TestRegisterProviderSignalsRejectsMalformedRuntimeTarget proves the syntax
// half of the contract: a runtime:// target that does not parse in the
// canonical grammar is rejected even when the anchor context is exact.
func TestRegisterProviderSignalsRejectsMalformedRuntimeTarget(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

	for _, target := range []string{
		"runtime://",
		"runtime://no-service-segment",
		"runtime:///keycloak@alpha-target:9000",
		"runtime://bh-target-alpha-identity-dev/keycloak@alpha:9000/extra",
	} {
		err := RegisterProviderSignals(targetOwnershipRegistration("alpha", "", "dev", "baseharbor-alpha-dev", target))
		if err == nil {
			t.Fatalf("malformed runtime target %q must be rejected", target)
		}
		if !strings.Contains(err.Error(), "malformed") {
			t.Fatalf("rejection must name the malformed target, got: %v", err)
		}
	}
	sources, err := ListAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 0 {
		t.Fatalf("rejected registrations must not mutate the registry: %#v", sources)
	}
}

// TestRegisterProviderSignalsRejectsForeignOwnershipAnchor proves the exact
// equality contract: an anchor that does not match the canonical project
// reconstructed from the registering owner, namespace and environment is
// rejected (the registering scope cannot prove ownership of the runtime
// target), and the foreign anchor never registers the signal.
func TestRegisterProviderSignalsRejectsForeignOwnershipAnchor(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

	for _, tc := range []struct {
		name      string
		owner     string
		namespace string
		anchor    string
	}{
		{name: "foreign owner", owner: "alpha", anchor: "baseharbor-bravo-dev"},
		{name: "non-canonical shape", owner: "alpha", anchor: "alpha"},
		{name: "identity-project grammar", owner: "alpha", anchor: "bh-target-alpha-identity-dev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
			err := RegisterProviderSignals(targetOwnershipRegistration(tc.owner, tc.namespace, "dev", tc.anchor, targetOwnershipRuntimeTarget))
			if err == nil {
				t.Fatalf("foreign ownership anchor %q must be rejected", tc.anchor)
			}
			if !strings.Contains(err.Error(), "foreign owner") {
				t.Fatalf("rejection must name the foreign owner, got: %v", err)
			}
			sources, err := ListAll()
			if err != nil {
				t.Fatal(err)
			}
			if len(sources) != 0 {
				t.Fatalf("rejected registration must not mutate the registry: %#v", sources)
			}
		})
	}
}

// TestRegisterProviderSignalsNamespaceAwareExactOwnerVerification pins the
// Professor X decision for the namespaced grammar: "baseharbor-ci-ci-alpha-dev"
// with namespace "ci" and environment "dev" is proven ONLY by owner
// "ci-alpha"; the bare owner "alpha" reconstructs a different project and must
// fail closed.
func TestRegisterProviderSignalsNamespaceAwareExactOwnerVerification(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

	if err := RegisterProviderSignals(targetOwnershipRegistration("ci-alpha", "ci", "dev", "baseharbor-ci-ci-alpha-dev", targetOwnershipRuntimeTarget)); err != nil {
		t.Fatalf("namespaced owner ci-alpha must register: %v", err)
	}
	err := RegisterProviderSignals(targetOwnershipRegistration("alpha", "ci", "dev", "baseharbor-ci-ci-alpha-dev", targetOwnershipRuntimeTarget))
	if err == nil {
		t.Fatal("the bare owner alpha must NOT prove the namespaced anchor baseharbor-ci-ci-alpha-dev")
	}
	if !strings.Contains(err.Error(), "foreign owner") {
		t.Fatalf("rejection must name the foreign owner, got: %v", err)
	}
}

// TestRegisterProviderSignalsNormalizesDottedOwnerAnchor pins the dotted-app
// normalization: the canonical builder runs owner, namespace and environment
// through the lossy projectToken rule (lowercase, dots to hyphens), so the
// owner "my.identity" is proven by its normalized resource project
// "baseharbor-my-identity-dev"; a raw dotted anchor that the builder never
// produces fails closed as a foreign anchor.
func TestRegisterProviderSignalsNormalizesDottedOwnerAnchor(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

	if err := RegisterProviderSignals(targetOwnershipRegistration("my.identity", "", "dev", "baseharbor-my-identity-dev", targetOwnershipRuntimeTarget)); err != nil {
		t.Fatalf("normalized dotted owner anchor must prove the registering owner: %v", err)
	}
	err := RegisterProviderSignals(targetOwnershipRegistration("my.identity", "", "dev", "baseharbor-my.identity-dev", targetOwnershipRuntimeTarget))
	if err == nil {
		t.Fatal("a raw dotted anchor that the canonical builder never produces must be rejected")
	}
	if !strings.Contains(err.Error(), "foreign owner") {
		t.Fatalf("rejection must name the foreign owner, got: %v", err)
	}
}

// TestRegisterProviderSignalsBareHostPortStaysExternalEndpoint proves the
// preserved bare host:port contract of the Telemetry, Logs and Tempo
// registrations: a bare host:port endpoint is an EXTERNAL endpoint only — it
// registers without any runtime ownership anchor or metadata and is not
// runtime ownership proof.
func TestRegisterProviderSignalsBareHostPortStaysExternalEndpoint(t *testing.T) {
	cases := []struct {
		name         string
		registration ProviderSignalRegistration
		target       string
	}{
		{
			name: "tempo",
			registration: ProviderSignalRegistration{
				ID:         "tempo:shared",
				Descriptor: capability.TempoIntegration,
				Class:      SourcePlatformProvider,
				Scope:      capability.ScopeShared,
				Enabled:    map[SignalKind]bool{SignalMetrics: true},
				Signals:    map[string]ProviderSignalRuntime{"tempo-metrics": {Network: "baseharbor-traces", Target: "tempo:3200"}},
			},
			target: "tempo:3200",
		},
		{
			name: "loki",
			registration: ProviderSignalRegistration{
				ID:         "loki:shared",
				Descriptor: capability.LokiIntegration,
				Class:      SourcePlatformProvider,
				Scope:      capability.ScopeShared,
				Enabled:    map[SignalKind]bool{SignalMetrics: true},
				Signals:    map[string]ProviderSignalRuntime{"loki-metrics": {Network: "baseharbor-logs", Target: "loki:3100"}},
			},
			target: "loki:3100",
		},
		{
			name: "otel-collector",
			registration: ProviderSignalRegistration{
				ID:         "opentelemetry-collector:bh-local-shared",
				Descriptor: capability.OTelCollectorIntegration,
				Class:      SourcePlatformProvider,
				Scope:      capability.ScopeShared,
				Enabled:    map[SignalKind]bool{SignalMetrics: true},
				Signals:    map[string]ProviderSignalRuntime{"collector-metrics": {Network: "baseharbor-telemetry", Target: "otel-collector-metrics:8888"}},
			},
			target: "otel-collector-metrics:8888",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
			if tc.registration.OwnershipAnchor != "" || tc.registration.OwnershipNamespace != "" || tc.registration.OwnershipEnvironment != "" {
				t.Fatal("test premise: the bare-endpoint fixture must carry no ownership context")
			}
			if err := RegisterProviderSignals(tc.registration); err != nil {
				t.Fatalf("bare host:port external endpoint must stay permitted: %v", err)
			}
			sources, err := ListAll()
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, source := range sources {
				if source.Target == tc.target {
					found = true
				}
			}
			if !found {
				t.Fatalf("bare host:port endpoint %q did not register: %#v", tc.target, sources)
			}
		})
	}
}
