package identityprovider

import (
	"testing"

	"github.com/mcpdev80/baseharbor/internal/application"
	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// TestKeycloakSignalIDCollisionOnNormalizationBoundary is the regression the
// card exists for. Two DISTINCT application names that both normalize through
// projectToken (the "." -> "-" rule) to the SAME production files.Project on
// ONE Target build the SAME Target-scoped registrationID
// "keycloak:<project>@<target>", so the second RegisterProviderSignals would
// overwrite the first (dedupe by (ID, provider), registry.go).
//
// Fail-closed contract (the form this lane implements): the second
// registration for a registrationID already held by a DIFFERENT owner MUST
// fail, so the shadowing owner never silently vanishes. The Target-injective
// "@<target>" suffix (review 20cb0051 P1) separates DISTINCT Targets, not
// distinct same-Target owners: two names collapsing to one project on one
// Target still collide, and the owner guard stays the fail-closed separator.
// No database query in the hot path.
func TestKeycloakSignalIDCollisionOnNormalizationBoundary(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())

	build := func(name string) application.Manifest {
		app := keycloakSignalTestApp(t, name, true)
		return app
	}
	// Two names that collapse to one production project via projectToken.
	appA := build("my.identity")
	appB := build("my-identity")

	// Same production files.Project for both (the "." / "-" normalization seam).
	projectA := bhruntime.ApplicationProjectName("cluster", "my.identity-prod", "prod")
	projectB := bhruntime.ApplicationProjectName("cluster", "my-identity-prod", "prod")
	if projectA != projectB {
		t.Fatalf("precondition failed: test names must collapse to one production files.Project, got %q vs %q", projectA, projectB)
	}

	// A's first registration succeeds. The 0428-190 ownership anchor is the
	// CANONICAL runtime resource project of each registering application —
	// exactly the builder output the resolved production caller edge passes.
	// For the dotted name "my.identity" the projectToken normalization (dots
	// to hyphens) runs inside that builder, so the anchor is the normalized
	// project and the validator's reconstruction matches it exactly.
	rA := &localKeycloakRealization{app: appA, namespace: "target", files: KeycloakFiles{Project: projectA, ConsumerNetwork: "baseharbor-identity"}, ownershipAnchor: observability.CanonicalRuntimeProjectName("", appA.Name, appA.Environment), ownershipNamespace: "", ownershipEnvironment: appA.Environment}
	if err := rA.registerKeycloakSignals(); err != nil {
		t.Fatalf("register A: %v", err)
	}

	// B's registration for a colliding project must be REJECTED (fail-closed),
	// so A's source is never overwritten.
	rB := &localKeycloakRealization{app: appB, namespace: "target", files: KeycloakFiles{Project: projectB, ConsumerNetwork: "baseharbor-identity"}, ownershipAnchor: observability.CanonicalRuntimeProjectName("", appB.Name, appB.Environment), ownershipNamespace: "", ownershipEnvironment: appB.Environment}
	if err := rB.registerKeycloakSignals(); err == nil {
		t.Fatalf("second registration for a colliding project must fail (fail-closed); got no error")
	}

	// A's source survives and keeps its owner.
	sources, err := observability.ListAll()
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	found := 0
	for _, s := range sources {
		if s.Provider == capability.ProviderKeycloak && s.ID == keycloakMetricsSignalID(projectA, "target") {
			found++
			if s.OwnerApplication != appA.Name {
				t.Fatalf("expected owner %q, got %q", appA.Name, s.OwnerApplication)
			}
		}
	}
	if found != 1 {
		t.Fatalf("expected exactly one surviving Keycloak source for app A, got %d (sources=%#v)", found, sources)
	}

	// Regression guard: non-colliding names stay distinct (the fault class spans
	// only the "." / "-" boundary).
	for _, pair := range []struct{ a, b string }{
		{"alpha", "beta"},
		{"distinct-a", "distinct-b"},
	} {
		pa := bhruntime.ApplicationProjectName("cluster", pair.a, "prod")
		pb := bhruntime.ApplicationProjectName("cluster", pair.b, "prod")
		if pa == pb {
			t.Fatalf("regression guard: %q and %q should NOT collapse", pair.a, pair.b)
		}
	}
}
