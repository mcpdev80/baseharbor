package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDigestPinnedComposeAfterSuccessfulRetry reproduces the exact failure in
// TestCoreProviderVersionsRuntimeAcceptance: After a successful upgrade retry,
// the Compose file contains digest-pinned images (tag@sha256:...), but the
// cleanup's ExistingControlPlaneRuntimeInventory rejects them.
//
// The canonical renderer produces tag-only images. After a verified upgrade
// transaction, RewriteOwnedComposeImages writes tag@digest images. The
// controlPlaneComposeMatchesCanonical must accept both forms when all other
// content matches exactly.
func TestDigestPinnedComposeAfterSuccessfulRetry(t *testing.T) {
	root := filepath.Join(t.TempDir(), "runtime")
	project := "upgrade-retry-fixture"

	// Create the runtime directory structure that ExistingControlPlaneRuntimeInventory expects.
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}

	// Create the canonical Compose (tag-only, what the renderer produces).
	// This is the baseline before the upgrade transaction.
	canonicalCompose := `name: ` + project + `
services:
  openbao-member-1:
    image: docker.io/openbao/openbao:2.7.3
    restart: unless-stopped
    read_only: true
    cap_drop: ["ALL"]
    security_opt: ["no-new-privileges:true"]
    command: ["server", "-config=/run/baseharbor/openbao/openbao.hcl"]
    environment:
      BAO_ADDR: https://127.0.0.1:8200
    networks:
      - default
      - secrets
  postgres-member-1:
    image: docker.io/library/postgres:18-alpine
    restart: unless-stopped
    networks:
      - default
networks:
  default:
    name: ` + project + `-default
  secrets:
    name: ` + project + `-secrets
`

	// Create the actual Compose after the upgrade retry (digest-pinned).
	// This is what RewriteOwnedComposeImages produces after a successful upgrade.
	digest := "sha256:b9418c63e2185157d8ee8689a8a93265d5aadad677d6320156172bd42ad3b10b"
	pinnedCompose := strings.Replace(canonicalCompose,
		"docker.io/openbao/openbao:2.7.3",
		"docker.io/openbao/openbao:2.7.3@"+digest,
		1)

	composePath := filepath.Join(root, "compose.yaml")
	envPath := filepath.Join(root, "runtime.env")
	topologyPath := filepath.Join(root, "topology.json")

	// Write the digest-pinned Compose (post-retry state).
	if err := os.WriteFile(composePath, []byte(pinnedCompose), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envPath, []byte("BASEHARBOR_TEST=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Write topology.json to indicate single (non-HA) mode.
	if err := os.WriteFile(topologyPath, []byte(`{"version":1,"ha":false}`), 0600); err != nil {
		t.Fatal(err)
	}

	// Verify the inventory accepts the digest-pinned Compose.
	// This is the critical boundary: after a successful upgrade retry,
	// cleanup must recognize the legitimate transaction output.
	inventory, err := ExistingControlPlaneRuntimeInventory(root, project)
	if err != nil {
		t.Fatalf("inventory rejected legitimate digest-pinned Compose after retry: %v", err)
	}

	// Verify the inventory parsed the services correctly.
	if len(inventory.SecretsServices) == 0 {
		t.Error("inventory did not detect OpenBao services")
	}
	if len(inventory.SQLServices) == 0 {
		t.Error("inventory did not detect PostgreSQL services")
	}

	t.Logf("Inventory succeeded after retry: %d SQL services, %d secrets services",
		len(inventory.SQLServices), len(inventory.SecretsServices))
}

// TestDigestPinnedComposeRejectsForeignImageWithDigest verifies that inventory
// still rejects digest-pinned Compose with images not in the canonical set.
func TestDigestPinnedComposeRejectsForeignImageWithDigest(t *testing.T) {
	root := filepath.Join(t.TempDir(), "runtime")
	project := "foreign-digest-fixture"

	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}

	// Create a Compose with a foreign image that has a digest pin.
	// This should be rejected even though it has a digest.
	foreignCompose := `name: ` + project + `
services:
  openbao-member-1:
    image: docker.io/evil/openbao:2.7.3@sha256:b9418c63e2185157d8ee8689a8a93265d5aadad677d6320156172bd42ad3b10b
    restart: unless-stopped
    networks:
      - default
networks:
  default:
    name: ` + project + `-default
`

	composePath := filepath.Join(root, "compose.yaml")
	envPath := filepath.Join(root, "runtime.env")
	topologyPath := filepath.Join(root, "topology.json")

	if err := os.WriteFile(composePath, []byte(foreignCompose), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envPath, []byte("BASEHARBOR_TEST=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(topologyPath, []byte(`{"version":1,"ha":false}`), 0600); err != nil {
		t.Fatal(err)
	}

	// Verify the inventory rejects the foreign digest-pinned image.
	_, err := ExistingControlPlaneRuntimeInventory(root, project)
	if err == nil {
		t.Error("inventory accepted foreign image with digest pin (expected rejection)")
	} else {
		t.Logf("Correctly rejected foreign image: %v", err)
	}
}

// TestDigestPinnedComposeWithArbitraryDigest documents the current behavior:
// the inventory checks that the base image (tag) is in the known set, but does
// NOT verify the digest against a catalog. This test documents that boundary.
func TestDigestPinnedComposeWithArbitraryDigest(t *testing.T) {
	root := filepath.Join(t.TempDir(), "runtime")
	project := "arbitrary-digest-fixture"

	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}

	// Create a Compose with a known image but an arbitrary digest.
	// The current implementation accepts this because it only checks the base image.
	arbitraryDigest := "sha256:" + strings.Repeat("a", 64)
	compose := `name: ` + project + `
services:
  openbao-member-1:
    image: docker.io/openbao/openbao:2.7.3@` + arbitraryDigest + `
    restart: unless-stopped
    networks:
      - default
networks:
  default:
    name: ` + project + `-default
`

	composePath := filepath.Join(root, "compose.yaml")
	envPath := filepath.Join(root, "runtime.env")
	topologyPath := filepath.Join(root, "topology.json")

	if err := os.WriteFile(composePath, []byte(compose), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envPath, []byte("BASEHARBOR_TEST=1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(topologyPath, []byte(`{"version":1,"ha":false}`), 0600); err != nil {
		t.Fatal(err)
	}

	// The current implementation accepts this because it only checks the base image.
	// A stricter implementation would verify the digest against a catalog.
	_, err := ExistingControlPlaneRuntimeInventory(root, project)
	if err != nil {
		t.Logf("Inventory rejected arbitrary digest (stricter than current): %v", err)
	} else {
		t.Logf("Inventory accepted arbitrary digest (current behavior: base image check only)")
	}
}
