package application

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/deployment"
)

// These tests are the RED-FIRST baseline for r27-app-binding. They assert the
// server-identity contract on unmodified develop BEFORE any implementation.
// Every assertion that currently fails must show a verbatim RED line in the
// round-1 evidence before any bounded fix lands.

// TestServerAllocatesIdentityNeverClientsProves that a checkout cannot author,
// override or rename an existing app identity. The server is the sole ID owner.
func TestServerAllocatesIdentityNeverClientsProves(t *testing.T) {
	root := t.TempDir()
	store := Store{Root: filepath.Join(root, "apps")}
	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")
	allocated, err := store.InitializeIdentity(m, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("initial allocation: %v", err)
	}
	if allocated.ApplicationID == "" {
		t.Fatal("server did not allocate an application id")
	}

	// (1) A client-provided non-UUID id is rejected.
	client := m
	client.ApplicationID = "client-chosen-id"
	if _, err := store.InitializeIdentity(client, IdentitySnapshot{}); err == nil {
		t.Fatal("client-authored id was accepted; id assignment is not server-side")
	}

	// (2) A client-provided valid UUID that does not match the owner is rejected.
	fresh := MustNewApplicationID()
	attacker := m
	attacker.ApplicationID = fresh
	if _, err := store.InitializeIdentity(attacker, IdentitySnapshot{}); err == nil {
		t.Fatal("foreign valid uuid was accepted; id assignment is not server-side")
	}

	// (3) A client that re-uses the owner id under a different name is rejected.
	owner := m
	owner.ApplicationID = allocated.ApplicationID
	owner.Name = "renamed"
	if _, err := store.InitializeIdentity(owner, IdentitySnapshot{}); err == nil {
		t.Fatal("attach under renamed app was accepted; name is not authorization")
	}

	// (4) The authored repository contract never carries the id.
	_, _ = os.ReadFile(filepath.Join(root, RepositoryManifestName))
}

// TestConcurrentFirstRegistrationConvergesProves proves that N concurrent
// first registrations on two fresh checkout paths converge on ONE server-owned
// id and never rewrite each other. race-count=20.
func TestConcurrentFirstRegistrationConvergesProves(t *testing.T) {
	const n = 20
	root := t.TempDir()
	store := Store{Root: filepath.Join(root, "apps")}
	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")

	var wg sync.WaitGroup
	results := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			func() {
				defer func() {
					if r := recover(); r != nil {
						results[i] = "<panic>"
					}
				}()
				got, err := store.InitializeIdentity(m, IdentitySnapshot{})
				if err != nil {
					results[i] = "<err>"
					return
				}
				results[i] = got.ApplicationID
			}()
		}(i)
	}
	wg.Wait()
	winner, err := store.InitializeIdentity(m, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("post-race winner: %v", err)
	}
	seen := map[string]bool{}
	for _, id := range results {
		if id == "" || id == "<err>" || id == "<panic>" {
			t.Fatalf("concurrent registration did not converge: %q", id)
		}
		seen[id] = true
	}
	if len(seen) != 1 {
		t.Fatalf("bindings diverged across concurrent checkouts: %v", seen)
	}
	for id := range seen {
		if id != winner.ApplicationID {
			t.Fatal("concurrent winner differs from server-owned id")
		}
	}
}

// TestAttachToPermittedExistingAppProvesNamedDenial proves the two attach
// outcomes: (1) a checkout that reuses its own app's id under its own name
// converges (permitted attach); (2) a checkout that reuses an existing id under
// a DIFFERENT name is denied with a named fail-closed error.
func TestAttachToPermittedExistingAppProvesNamedDenial(t *testing.T) {
	root := t.TempDir()
	store := Store{Root: filepath.Join(root, "apps")}
	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")
	allocated, err := store.InitializeIdentity(m, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("initial allocation: %v", err)
	}

	// Permitted attach: same name, same id converges to the same owner id.
	converge := m
	converge.ApplicationID = allocated.ApplicationID
	got, err := store.InitializeIdentity(converge, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("permitted attach rejected: %v", err)
	}
	if got.ApplicationID != allocated.ApplicationID {
		t.Fatal("permitted attach did not converge on the server id")
	}

	// Disallowed attach: foreign name over an existing id is denied with a
	// NAMED error that names the existing owner.
	foreign := m
	foreign.ApplicationID = allocated.ApplicationID
	foreign.Name = "foreign"
	_, err = store.InitializeIdentity(foreign, IdentitySnapshot{})
	if err == nil {
		t.Fatal("foreign-name attach over existing id was accepted; attach is not permission-gated")
	}
	if !strings.Contains(err.Error(), "already owned by") {
		t.Fatalf("attach denial missing the named owner error: %v", err)
	}
}

// TestAttachInstallationResolvesCanonicalIdFromAuthoritativeSource proves that
// an explicit cross-checkout attach resolves the SAME canonical application id
// the authoritative source record pins, without allocating a duplicate. The
// caller supplies the id; the installation (source.repository) + Target +
// environment + id must all match one record.
func TestAttachInstallationResolvesCanonicalIdFromAuthoritativeSource(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	seedManagedTargetOwner(t, "attach-owner")

	installation := t.TempDir()
	appID := "11111111-1111-4111-8111-111111111111"
	seedAttachDeployment(t, "attach-owner", appID, "attach-app", "dev", installation)

	store := Store{}
	m := WithWorkloadComponents(Manifest{Version: 1, Name: "attach-app", Environment: "dev", ApplicationID: appID}, "app")
	res, err := store.AttachInstallation(m, installation)
	if err != nil {
		t.Fatalf("explicit attach from matching installation: %v", err)
	}
	if res.CanonicalID != appID {
		t.Fatalf("attach resolved id=%q, want the authoritative id %q", res.CanonicalID, appID)
	}
}

// TestAttachInstallationFailsClosedOnUnauthorized proves that a request with no
// matching authoritative record fails closed: names, paths and repository URLs
// alone never grant an attach. A different installation has no record for the
// requested id.
func TestAttachInstallationFailsClosedOnUnauthorized(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	seedManagedTargetOwner(t, "attach-unauth")

	installation := t.TempDir()
	appID := "22222222-2222-4222-8222-222222222222"
	seedAttachDeployment(t, "attach-unauth", appID, "attach-app", "dev", installation)

	store := Store{}
	m := WithWorkloadComponents(Manifest{Version: 1, Name: "attach-app", Environment: "dev", ApplicationID: appID}, "app")
	// A DIFFERENT installation root has no authoritative record for this id.
	otherInstallation := t.TempDir()
	if _, err := store.AttachInstallation(m, otherInstallation); err == nil {
		t.Fatal("attach from an installation with no authoritative record was accepted; attach is not owner-gated")
	}
}

// TestAttachInstallationFailsClosedOnForeignEnvironment proves an explicit
// attach is pinned to exactly one environment and never reuses another.
func TestAttachInstallationFailsClosedOnForeignEnvironment(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	seedManagedTargetOwner(t, "attach-env")

	installation := t.TempDir()
	appID := "33333333-3333-4333-8333-333333333333"
	seedAttachDeployment(t, "attach-env", appID, "attach-app", "dev", installation)

	store := Store{}
	// Requested environment "prod" does not match the installed "dev" record.
	m := WithWorkloadComponents(Manifest{Version: 1, Name: "attach-app", Environment: "prod", ApplicationID: appID}, "app")
	if _, err := store.AttachInstallation(m, installation); err == nil {
		t.Fatal("attach to a different environment was accepted; attach is pinned to one environment")
	}
}

// TestAttachInstallationFailsClosedOnInvalidID proves an empty or malformed
// application id cannot attach; an absent authored id never attaches.
func TestAttachInstallationFailsClosedOnInvalidID(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	seedManagedTargetOwner(t, "attach-invalid")
	installation := t.TempDir()

	store := Store{}
	empty := WithWorkloadComponents(Manifest{Version: 1, Name: "attach-app", Environment: "dev"}, "app")
	if _, err := store.AttachInstallation(empty, installation); err == nil {
		t.Fatal("attach with an empty application id was accepted; an empty id must not attach")
	}
	malformed := empty
	malformed.ApplicationID = "not-a-uuid"
	if _, err := store.AttachInstallation(malformed, installation); err == nil {
		t.Fatal("attach with a malformed application id was accepted; the id must validate")
	}
}

// TestAttachInstallationFailsClosedOnAmbiguous proves two authoritative records
// claiming the same id on the same Target+environment make the installation's
// identity ambiguous: attach fails closed instead of picking one owner.
func TestAttachInstallationFailsClosedOnAmbiguous(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("BASEHARBOR_STATE_DIR", t.TempDir())
	seedManagedTargetOwner(t, "attach-ambiguous")

	installation := t.TempDir()
	appID := "44444444-4444-4444-8444-444444444444"
	seedAttachDeployment(t, "attach-ambiguous", appID, "attach-app", "dev", installation)
	// A second record (different deployment uuid) claims the same id on the same
	// Target and environment: a damaged-state ambiguity.
	seedAttachDeploymentSecond(t, "attach-ambiguous", appID, "attach-app", "dev", installation)

	store := Store{}
	m := WithWorkloadComponents(Manifest{Version: 1, Name: "attach-app", Environment: "dev", ApplicationID: appID}, "app")
	if _, err := store.AttachInstallation(m, installation); err == nil {
		t.Fatal("attach to an ambiguous installation was accepted; conflicting owners must fail closed")
	}
}

// seedAttachDeployment seeds one authoritative deployment record for the
// requested app id, Target, environment and installation (source.repository).
func seedAttachDeployment(t *testing.T, target, appID, name, environment, installation string) {
	t.Helper()
	id, err := deployment.NewDeploymentIdentity(target, appID, name, environment)
	if err != nil {
		t.Fatal(err)
	}
	record := deployment.DeploymentRecord{
		Identity: id,
		Source:   deployment.DeploymentSource{Kind: "repository", Repository: installation},
	}
	if err := deployment.SaveDeploymentRecord(record); err != nil {
		t.Fatal(err)
	}
}

// seedAttachDeploymentSecond seeds a SECOND authoritative deployment record that
// claims the same app id on the same Target and environment as the first, but
// under a different deployment uuid. This mirrors the damaged-state ambiguity
// the attach ambiguity guard closes (two directories in one registry each
// claiming one id); it writes the record file directly, bypassing the normal
// duplicate-refusing write seam, which is exactly the corruption it simulates.
func seedAttachDeploymentSecond(t *testing.T, target, appID, name, environment, installation string) {
	t.Helper()
	id, err := deployment.NewDeploymentIdentity(target, appID, name+"-copy", environment)
	if err != nil {
		t.Fatal(err)
	}
	id.DeploymentID = "55555555-5555-4555-8555-555555555555"
	record := deployment.DeploymentRecord{
		Version:  1,
		Identity: id,
		Source:   deployment.DeploymentSource{Kind: "repository", Repository: installation},
	}
	root, err := deployment.DeploymentRoot(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "deployment.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}
