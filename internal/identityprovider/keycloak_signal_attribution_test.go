package identityprovider

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/capability"
	"github.com/mcpdev80/baseharbor/internal/deployment"
	"github.com/mcpdev80/baseharbor/internal/observability"
	bhruntime "github.com/mcpdev80/baseharbor/internal/runtime"
)

// TestKeycloakSignalRegistrationTargetProductionAttribution is the producer-
// side regression w267 CHANGES 7196719214 item 1 demands: the record the
// ACTUAL producer-to-registry path (registerKeycloakSignals ->
// observability.RegisterProviderSignals) writes must itself carry a
// collision-free, validated Target identity in its canonical runtime://
// Target grammar — never the bare endpoint literal "keycloak:9000" that
// attributed the record to no Target. The attribution names the producer's
// own state-root DIRECTORY NAME (the validated Target identity; the
// runtime:// service component cannot carry the path's slashes), and the
// service half stays the descriptor endpoint with its port.
func TestKeycloakSignalRegistrationTargetProductionAttribution(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	stateRoot, err := deployment.TargetStateRoot("docker-dev")
	if err != nil || stateRoot == "" {
		t.Fatalf("resolve docker-dev state root: %v", err)
	}
	app := keycloakSignalTestApp(t, "alpha", true)
	project := bhruntime.TargetInstallationProject("docker-dev")
	r := &localKeycloakRealization{
		app:                  app,
		namespace:            "docker-dev",
		dataDir:              stateRoot,
		files:                KeycloakFiles{Project: project, ConsumerNetwork: keycloakSignalTestNetwork(t, app, "docker-dev")},
		ownershipAnchor:      observability.CanonicalRuntimeProjectName("", app.Name, app.Environment),
		ownershipNamespace:   "",
		ownershipEnvironment: app.Environment,
	}
	if err := r.registerKeycloakSignals(); err != nil {
		t.Fatalf("registerKeycloakSignals: %v", err)
	}
	sources, err := observability.ListAll()
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	var found *observability.SignalSource
	for i := range sources {
		if sources[i].ID == keycloakMetricsSignalID(project, "docker-dev") && sources[i].Provider == capability.ProviderKeycloak {
			found = &sources[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("producer registered no keycloak metrics record under %q", keycloakMetricsSignalID(project, "docker-dev"))
	}
	if found.Target == "keycloak:9000" || !strings.HasPrefix(found.Target, "runtime://") {
		t.Fatalf("production record must carry the canonical runtime:// attribution grammar, got %q", found.Target)
	}
	project2, service, ok := observability.ParseRuntimeTarget(found.Target)
	if !ok {
		t.Fatalf("production record target %q is not parseable in the canonical grammar", found.Target)
	}
	if project2 != project {
		t.Fatalf("attributed project = %q, want the installation project %q", project2, project)
	}
	if !strings.HasPrefix(service, "keycloak@") || !strings.HasSuffix(service, ":9000") {
		t.Fatalf("attributed service %q must name the keycloak endpoint with the state-root attribution", service)
	}
	// The attribution token is the state-root DIRECTORY NAME (the validated
	// Target identity), not the encoded path: the runtime:// service component
	// cannot carry slashes, and the name is the injective component
	// (deployment.TargetStateRoot keys the directory on the exact name) the
	// witness re-derives (internal/metrics keycloakRecordTargetRoot).
	token := strings.TrimSuffix(strings.TrimPrefix(service, "keycloak@"), ":9000")
	if token != filepath.Base(stateRoot) {
		t.Fatalf("attribution token = %q, want the producer's state-root directory name %q", token, filepath.Base(stateRoot))
	}
}

// TestKeycloakSignalRegistrationDottedCollisionProductionShape is the dotted
// collision class (w267 CHANGES 7194027071 / 7196719214, review 20cb0051 P1)
// at the PRODUCER: the two valid Targets "a.b" and "a-b" collapse to ONE
// installation project and ONE consumer network (the grammars map dots to
// hyphens), yet BOTH records must survive a shared registry. The former
// project-only registration ID let the second registration REPLACE the first
// under a shared owner — the first Target lost its signal — and reading each
// record immediately after its own registration could never see the loss.
// The Target-injective registration identity "keycloak:<project>@<target>"
// separates the two Targets, so both production records — written through the
// real producer seam — coexist with distinct registry identities, each
// attributing to its OWN state root.
func TestKeycloakSignalRegistrationDottedCollisionProductionShape(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	dottedRoot, err := deployment.TargetStateRoot("a.b")
	if err != nil {
		t.Fatalf("a.b root: %v", err)
	}
	hyphenRoot, err := deployment.TargetStateRoot("a-b")
	if err != nil {
		t.Fatalf("a-b root: %v", err)
	}
	if filepath.Clean(dottedRoot) == filepath.Clean(hyphenRoot) {
		t.Fatal("the two valid Target roots must be distinct")
	}
	// The collision premise: the normalized project grammars coincide.
	if bhruntime.TargetInstallationProject("a.b") != bhruntime.TargetInstallationProject("a-b") {
		t.Fatal("test premise wrong: the installation projects already separate a.b from a-b")
	}
	app := keycloakSignalTestApp(t, "alpha", true)

	register := func(target, root string) {
		t.Helper()
		r := &localKeycloakRealization{
			app:                  app,
			namespace:            target,
			dataDir:              root,
			files:                KeycloakFiles{Project: bhruntime.TargetInstallationProject(target), ConsumerNetwork: keycloakSignalTestNetwork(t, app, target)},
			ownershipAnchor:      observability.CanonicalRuntimeProjectName("", app.Name, app.Environment),
			ownershipNamespace:   "",
			ownershipEnvironment: app.Environment,
		}
		if err := r.registerKeycloakSignals(); err != nil {
			t.Fatalf("register %s: %v", target, err)
		}
	}

	// Register BOTH colliding Targets into the SAME registry BEFORE reading
	// either record back: the old project-only ID lost the first record to the
	// second registration, which a read-after-each-registration probe hides.
	register("a.b", dottedRoot)
	register("a-b", hyphenRoot)

	sources, err := observability.ListAll()
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	byTarget := map[string]observability.SignalSource{}
	for _, source := range sources {
		if source.Provider != capability.ProviderKeycloak || source.OwnerApplication != app.Name {
			continue
		}
		for _, target := range []string{"a.b", "a-b"} {
			if source.ID == keycloakMetricsSignalID(bhruntime.TargetInstallationProject(target), target) {
				byTarget[target] = source
			}
		}
	}
	dotted, okDotted := byTarget["a.b"]
	hyphen, okHyphen := byTarget["a-b"]
	if !okDotted || !okHyphen {
		t.Fatalf("both colliding Targets must keep their registry record simultaneously: a.b present=%v a-b present=%v (sources=%#v)", okDotted, okHyphen, sources)
	}
	if dotted.ID == hyphen.ID {
		t.Fatalf("the two production records must carry distinct Target-injective registry identities, both %q", dotted.ID)
	}
	if dotted.Target == hyphen.Target {
		t.Fatalf("the two production records must attribute differently, both %q", dotted.Target)
	}
	// Each record attributes to its OWN state-root directory name (the
	// injective Target identity), in the canonical runtime:// grammar.
	for target, source := range map[string]observability.SignalSource{"a.b": dotted, "a-b": hyphen} {
		_, service, ok := observability.ParseRuntimeTarget(source.Target)
		if !ok || !strings.HasPrefix(service, "keycloak@") || !strings.HasSuffix(service, ":9000") {
			t.Fatalf("record for %q lacks the canonical attributed Target grammar: %q", target, source.Target)
		}
		token := strings.TrimSuffix(strings.TrimPrefix(service, "keycloak@"), ":9000")
		if token != target {
			t.Fatalf("record for %q attributes to token %q", target, token)
		}
	}
}
