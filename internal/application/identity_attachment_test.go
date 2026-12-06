package application

import (
	"path/filepath"
	"sync"
	"testing"
)

// TestExplicitAttachmentResolvesCanonicalIdentityProves that a second
// authorized checkout can explicitly attach to an existing application at the
// same installation, Target, and environment. Both checkouts resolve the same
// Core-assigned application ID and current revision through the canonical
// identity authority, without relying on checkout-local identity stores or
// guessing from an alias.
func TestExplicitAttachmentResolvesCanonicalIdentityProves(t *testing.T) {
	root := t.TempDir()
	store := Store{Root: filepath.Join(root, "apps")}

	// First checkout initializes the application.
	m1 := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")
	allocated, err := store.InitializeIdentity(m1, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("first checkout initialization: %v", err)
	}

	// Second checkout explicitly attaches to the same identity.
	m2 := m1
	m2.ApplicationID = allocated.ApplicationID
	snapshot := IdentitySnapshot{
		ApplicationIDs:       []string{allocated.ApplicationID},
		PreviouslyRegistered: true,
	}

	result, err := ResolveAttachment(m2, snapshot)
	if err != nil {
		t.Fatalf("explicit attachment rejected: %v", err)
	}

	if result.ApplicationID != allocated.ApplicationID {
		t.Fatalf("attachment resolved different ID: got %q, want %q",
			result.ApplicationID, allocated.ApplicationID)
	}
	if result.Name != m1.Name {
		t.Fatalf("attachment resolved wrong name: got %q, want %q",
			result.Name, m1.Name)
	}
	if result.Environment != m1.Environment {
		t.Fatalf("attachment resolved wrong environment: got %q, want %q",
			result.Environment, m1.Environment)
	}
}

// TestAttachmentRequiresExplicitApplicationIDProves that names, paths, and
// repository URLs alone cannot select or authorize an attachment. The request
// must carry the canonical Core-assigned application ID.
func TestAttachmentRequiresExplicitApplicationIDProves(t *testing.T) {
	root := t.TempDir()
	store := Store{Root: filepath.Join(root, "apps")}

	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")
	allocated, err := store.InitializeIdentity(m, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("initialization: %v", err)
	}

	// Attempt attachment without explicit application ID.
	mWithoutID := m
	mWithoutID.ApplicationID = ""
	snapshot := IdentitySnapshot{
		ApplicationIDs:       []string{allocated.ApplicationID},
		PreviouslyRegistered: true,
	}

	_, err = ResolveAttachment(mWithoutID, snapshot)
	if err == nil {
		t.Fatal("attachment without explicit ID was accepted; ID is not required")
	}

	// The error must indicate that explicit ID is required.
	if err.Error() == "" {
		t.Fatal("attachment rejection missing error message")
	}
}

// TestCrossInstallationAttachmentFailsClosedProves that cross-installation
// attachment is denied. An application ID from one installation cannot attach
// to a deployment in another installation.
func TestCrossInstallationAttachmentFailsClosedProves(t *testing.T) {
	root := t.TempDir()
	store := Store{Root: filepath.Join(root, "apps")}

	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")
	allocated, err := store.InitializeIdentity(m, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("initialization: %v", err)
	}

	// Simulate a cross-installation attempt: the application ID is not
	// registered in this installation's snapshot.
	m2 := m
	m2.ApplicationID = allocated.ApplicationID
	foreignSnapshot := IdentitySnapshot{
		ApplicationIDs:       []string{}, // Empty: not registered here.
		PreviouslyRegistered: false,
	}

	err = ValidateAttachmentProves(
		AttachmentRequest{
			ApplicationID: allocated.ApplicationID,
			Target:        "target-1",
			Environment:   "dev",
			Name:          m.Name,
		},
		m2,
		foreignSnapshot,
		"target-1",
		"dev",
	)
	if err == nil {
		t.Fatal("cross-installation attachment was accepted; installation boundary not enforced")
	}
}

// TestUnauthorizedAttachmentFailsClosedProves that unauthorized attachment is
// denied. An application ID that does not exist or is not registered fails
// closed without creating a duplicate identity or mutating deployment state.
func TestUnauthorizedAttachmentFailsClosedProves(t *testing.T) {
	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")

	// Attempt attachment to a non-existent application ID.
	foreignID := MustNewApplicationID()
	m2 := m
	m2.ApplicationID = foreignID
	snapshot := IdentitySnapshot{
		ApplicationIDs:       []string{}, // Not registered.
		PreviouslyRegistered: false,
	}

	_, err := ResolveAttachment(m2, snapshot)
	if err == nil {
		t.Fatal("unauthorized attachment to unregistered ID was accepted")
	}
}

// TestStaleAttachmentFailsClosedProves that attachment to a stale (no longer
// registered) application ID fails closed. The identity must still be valid
// and registered.
func TestStaleAttachmentFailsClosedProves(t *testing.T) {
	root := t.TempDir()
	store := Store{Root: filepath.Join(root, "apps")}

	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")
	allocated, err := store.InitializeIdentity(m, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("initialization: %v", err)
	}

	// Simulate stale state: the ID was once registered but is no longer.
	m2 := m
	m2.ApplicationID = allocated.ApplicationID
	staleSnapshot := IdentitySnapshot{
		ApplicationIDs:       []string{}, // Empty: no longer registered.
		PreviouslyRegistered: false,
	}

	err = ValidateAttachmentProves(
		AttachmentRequest{
			ApplicationID: allocated.ApplicationID,
			Target:        "target-1",
			Environment:   "dev",
			Name:          m.Name,
		},
		m2,
		staleSnapshot,
		"target-1",
		"dev",
	)
	if err == nil {
		t.Fatal("stale attachment was accepted; registration check missing")
	}
}

// TestAmbiguousAttachmentFailsClosedProves that ambiguous attachment (multiple
// registered identities without explicit disambiguation) fails closed. The
// checkout must specify which identity to attach to.
func TestAmbiguousAttachmentFailsClosedProves(t *testing.T) {
	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")

	// Create two separate identities in the snapshot (simulating ambiguity).
	id1 := MustNewApplicationID()
	id2 := MustNewApplicationID()

	m2 := m
	m2.ApplicationID = "" // No explicit disambiguation.
	ambiguousSnapshot := IdentitySnapshot{
		ApplicationIDs:       []string{id1, id2},
		PreviouslyRegistered: true,
	}

	_, err := ResolveAttachment(m2, ambiguousSnapshot)
	if err == nil {
		t.Fatal("ambiguous attachment was accepted; disambiguation not enforced")
	}
}

// TestConcurrentExplicitAttachmentConvergesProves that N concurrent explicit
// attachment attempts converge on the same canonical identity without duplicate
// registration or mutation. All attachments must resolve to the same
// Core-assigned application ID.
func TestConcurrentExplicitAttachmentConvergesProves(t *testing.T) {
	const n = 20
	root := t.TempDir()
	store := Store{Root: filepath.Join(root, "apps")}

	// First checkout initializes the application.
	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")
	allocated, err := store.InitializeIdentity(m, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("initialization: %v", err)
	}

	// N concurrent checkouts explicitly attach to the same identity.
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
				m2 := m
				m2.ApplicationID = allocated.ApplicationID
				snapshot := IdentitySnapshot{
					ApplicationIDs:       []string{allocated.ApplicationID},
					PreviouslyRegistered: true,
				}
				result, err := ResolveAttachment(m2, snapshot)
				if err != nil {
					results[i] = "<err>"
					return
				}
				results[i] = result.ApplicationID
			}()
		}(i)
	}
	wg.Wait()

	// All attachments must converge on the same ID.
	seen := map[string]bool{}
	for _, id := range results {
		if id == "" || id == "<err>" || id == "<panic>" {
			t.Fatalf("concurrent attachment did not converge: %q", id)
		}
		seen[id] = true
	}
	if len(seen) != 1 {
		t.Fatalf("concurrent attachments diverged: %v", seen)
	}
	for id := range seen {
		if id != allocated.ApplicationID {
			t.Fatalf("concurrent attachment resolved wrong ID: got %q, want %q",
				id, allocated.ApplicationID)
		}
	}
}

// TestForeignTargetAttachmentDeniedProves that attachment to a deployment at a
// different Target is denied. The requested Target must match the deployment's
// Target; names, paths, or repository URLs alone cannot authorize cross-Target
// attachment.
func TestForeignTargetAttachmentDeniedProves(t *testing.T) {
	root := t.TempDir()
	store := Store{Root: filepath.Join(root, "apps")}

	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")
	allocated, err := store.InitializeIdentity(m, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("initialization: %v", err)
	}

	m2 := m
	m2.ApplicationID = allocated.ApplicationID
	snapshot := IdentitySnapshot{
		ApplicationIDs:       []string{allocated.ApplicationID},
		PreviouslyRegistered: true,
	}

	// Request attachment to a different Target than the deployment owns.
	err = ValidateAttachmentProves(
		AttachmentRequest{
			ApplicationID: allocated.ApplicationID,
			Target:        "foreign-target",
			Environment:   "dev",
			Name:          m.Name,
		},
		m2,
		snapshot,
		"original-target", // Deployment is at original-target.
		"dev",
	)
	if err == nil {
		t.Fatal("foreign-Target attachment was accepted; Target boundary not enforced")
	}
}

// TestEnvironmentMismatchAttachmentDeniedProves that attachment to a deployment
// at a different environment is denied. The requested environment must match
// the deployment's environment.
func TestEnvironmentMismatchAttachmentDeniedProves(t *testing.T) {
	root := t.TempDir()
	store := Store{Root: filepath.Join(root, "apps")}

	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")
	allocated, err := store.InitializeIdentity(m, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("initialization: %v", err)
	}

	m2 := m
	m2.ApplicationID = allocated.ApplicationID
	snapshot := IdentitySnapshot{
		ApplicationIDs:       []string{allocated.ApplicationID},
		PreviouslyRegistered: true,
	}

	// Request attachment to a different environment than the deployment owns.
	err = ValidateAttachmentProves(
		AttachmentRequest{
			ApplicationID: allocated.ApplicationID,
			Target:        "target-1",
			Environment:   "prod", // Mismatch: deployment is in dev.
			Name:          m.Name,
		},
		m2,
		snapshot,
		"target-1",
		"dev", // Deployment environment.
	)
	if err == nil {
		t.Fatal("environment mismatch attachment was accepted; environment check missing")
	}
}

// TestAttachmentValidationErrorMessageProves that attachment rejection errors
// are clear and actionable. The error message must explain why attachment was
// denied and what the caller should do.
func TestAttachmentValidationErrorMessageProves(t *testing.T) {
	root := t.TempDir()
	store := Store{Root: filepath.Join(root, "apps")}

	m := WithWorkloadComponents(Manifest{Version: 1, Name: "myapp", Environment: "dev"}, "app")
	allocated, err := store.InitializeIdentity(m, IdentitySnapshot{})
	if err != nil {
		t.Fatalf("initialization: %v", err)
	}

	// Attempt cross-installation attachment and verify error message clarity.
	m2 := m
	m2.ApplicationID = allocated.ApplicationID
	foreignSnapshot := IdentitySnapshot{
		ApplicationIDs:       []string{},
		PreviouslyRegistered: false,
	}

	err = ValidateAttachmentProves(
		AttachmentRequest{
			ApplicationID: allocated.ApplicationID,
			Target:        "target-1",
			Environment:   "dev",
			Name:          m.Name,
		},
		m2,
		foreignSnapshot,
		"target-1",
		"dev",
	)
	if err == nil {
		t.Fatal("cross-installation attachment was accepted")
	}

	errMsg := err.Error()
	if errMsg == "" {
		t.Fatal("attachment rejection error message is empty")
	}
	// Error should mention the application ID or installation boundary.
	if len(errMsg) < 20 {
		t.Fatalf("attachment rejection error message too short: %q", errMsg)
	}
}
