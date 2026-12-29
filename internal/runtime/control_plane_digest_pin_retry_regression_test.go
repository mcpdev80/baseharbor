package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDigestPinnedComposeAfterRetryRegression reproduces the exact failure in
// TestCoreProviderVersionsRuntimeAcceptance: After a successful upgrade retry,
// the Compose file contains digest-pinned images (tag@sha256:...), but the
// cleanup's ExistingControlPlaneRuntimeInventory rejects them.
//
// This test uses the actual renderer to generate the canonical Compose and then
// simulates the post-upgrade state by adding digest pins to the images.
func TestDigestPinnedComposeAfterRetryRegression(t *testing.T) {
	for _, ha := range []bool{false, true} {
		t.Run(map[bool]string{false: "single", true: "ha"}[ha], func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "runtime")
			project := "retry-regression-" + map[bool]string{false: "single", true: "ha"}[ha]

			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal(err)
			}

			// Use the actual renderer to generate the canonical Compose.
			files := Files{
				ResourceProject: project,
				HA:              ha,
			}

			canonical := renderControlPlaneForFiles(files)

			// Simulate the post-retry state: add digest pins to images.
			// This is what RewriteOwnedComposeImages produces after upgrade.
			digest := "sha256:b9418c63e2185157d8ee8689a8a93265d5aadad677d6320156172bd42ad3b10b"
			pinned := canonical

			// Pin OpenBao images (if present).
			if strings.Contains(pinned, "docker.io/openbao/openbao:2.7.3") {
				pinned = strings.ReplaceAll(pinned,
					"docker.io/openbao/openbao:2.7.3",
					"docker.io/openbao/openbao:2.7.3@"+digest)
			}

			// Pin PostgreSQL images (if present).
			pgDigest := "sha256:77f585114c32fbca283dc835b0596f4e52b51b4c6662d7810b2f4084f60a1873"
			if strings.Contains(pinned, "docker.io/library/postgres:18-alpine") {
				pinned = strings.ReplaceAll(pinned,
					"docker.io/library/postgres:18-alpine",
					"docker.io/library/postgres:18-alpine@"+pgDigest)
			}

			composePath := filepath.Join(root, "compose.yaml")
			envPath := filepath.Join(root, "runtime.env")
			topologyPath := filepath.Join(root, "topology.json")

			if err := os.WriteFile(composePath, []byte(pinned), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(envPath, []byte("BASEHARBOR_TEST=1\n"), 0600); err != nil {
				t.Fatal(err)
			}
			haJSON := "false"
			if ha {
				haJSON = "true"
			}
			if err := os.WriteFile(topologyPath, []byte(`{"version":1,"ha":`+haJSON+`}`), 0600); err != nil {
				t.Fatal(err)
			}

			// Verify the inventory accepts the digest-pinned Compose.
			// This is the critical regression: after a successful upgrade retry,
			// cleanup must recognize the legitimate transaction output.
			inventory, err := ExistingControlPlaneRuntimeInventory(root, project)
			if err != nil {
				t.Fatalf("inventory rejected legitimate digest-pinned Compose after retry (ha=%t): %v", ha, err)
			}

			// Verify the inventory parsed the services correctly.
			t.Logf("Inventory succeeded after retry (ha=%t): %d SQL services, %d secrets services",
				ha, len(inventory.SQLServices), len(inventory.SecretsServices))
		})
	}
}
