package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mcpdev80/baseharbor/internal/coreinstallation"
)

func TestRepositoryUpRejectsAuthoredIdentityBeforeManagementInitialization(t *testing.T) {
	configureTestTargetEmpty(t)
	t.Chdir(t.TempDir())
	if err := os.WriteFile("baseharbor.yaml", []byte("version: 1\napp:\n  name: invalid-input\n  environment: dev\n  id: developer-authored\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("compose.yaml", []byte("services:\n  api:\n    image: example/api\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	err := runWithIOAsTestOperator(machineNoninteractiveContext(context.Background()), []string{"app", "up", "--yes", "--skip-memory-preflight"}, &output, &output)
	if err == nil || !strings.Contains(err.Error(), "app.id") {
		t.Fatalf("authored identity did not fail before management bootstrap: %v", err)
	}
	target, err := effectiveTarget(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	root, err := targetRuntimeStateRoot(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coreinstallation.Load(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid application initialized management owner: %v", err)
	}
	if _, err := os.Stat(filepath.Join(".baseharbor", "apps")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid application allocated a source identity: %v", err)
	}
}

// writeCorelessRuntimeArtifact places one control-plane runtime artifact under
// the selected Target's runtime root for the fresh-absence regression fixtures.
func writeCorelessRuntimeArtifact(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestIsFreshCorelessSecretsAbsenceFailsClosedOnExistingOrIncompleteRuntime
// proves the first-up Secrets gate only recognizes a genuinely absent runtime.
// Any existing, incomplete, damaged or foreign control-plane artifact must fail
// closed into the existing readiness probe instead of being mistaken for a
// fresh Coreless absence (card 0429-060).
func TestIsFreshCorelessSecretsAbsenceFailsClosedOnExistingOrIncompleteRuntime(t *testing.T) {
	tests := []struct {
		name string
		seed func(t *testing.T, root string)
		want bool
	}{
		{
			name: "genuinely absent runtime is fresh",
			seed: func(t *testing.T, root string) {},
			want: true,
		},
		{
			name: "compose-only incomplete metadata fails closed",
			seed: func(t *testing.T, root string) {
				writeCorelessRuntimeArtifact(t, root, "compose.yaml", "services: {}\n")
			},
			want: false,
		},
		{
			name: "env-only incomplete metadata fails closed",
			seed: func(t *testing.T, root string) {
				writeCorelessRuntimeArtifact(t, root, "runtime.env", "BASEHARBOR_CORE_DEFAULT_NETWORK_EXTERNAL=false\n")
			},
			want: false,
		},
		{
			name: "compose and env without topology fails closed",
			seed: func(t *testing.T, root string) {
				writeCorelessRuntimeArtifact(t, root, "compose.yaml", "services: {}\n")
				writeCorelessRuntimeArtifact(t, root, "runtime.env", "BASEHARBOR_CORE_DEFAULT_NETWORK_EXTERNAL=false\n")
			},
			want: false,
		},
		{
			name: "complete existing runtime fails closed",
			seed: func(t *testing.T, root string) {
				writeCorelessRuntimeArtifact(t, root, "compose.yaml", "services: {}\n")
				writeCorelessRuntimeArtifact(t, root, "runtime.env", "BASEHARBOR_CORE_DEFAULT_NETWORK_EXTERNAL=false\n")
				writeCorelessRuntimeArtifact(t, root, "topology.json", "{\"version\":1,\"ha\":false}\n")
			},
			want: false,
		},
		{
			name: "damaged topology fails closed",
			seed: func(t *testing.T, root string) {
				writeCorelessRuntimeArtifact(t, root, "compose.yaml", "services: {}\n")
				writeCorelessRuntimeArtifact(t, root, "runtime.env", "BASEHARBOR_CORE_DEFAULT_NETWORK_EXTERNAL=false\n")
				writeCorelessRuntimeArtifact(t, root, "topology.json", "{corrupt")
			},
			want: false,
		},
		{
			name: "damaged protected network binding fails closed",
			seed: func(t *testing.T, root string) {
				writeCorelessRuntimeArtifact(t, root, "compose.yaml", "services: {}\n")
				writeCorelessRuntimeArtifact(t, root, "runtime.env", "BASEHARBOR_CORE_DEFAULT_NETWORK_EXTERNAL=maybe\n")
				writeCorelessRuntimeArtifact(t, root, "topology.json", "{\"version\":1,\"ha\":false}\n")
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			configureTestTargetEmpty(t)
			target, err := effectiveTarget(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			root, err := targetRuntimeStateRoot(target)
			if err != nil {
				t.Fatal(err)
			}
			tt.seed(t, root)
			if got := isFreshCorelessSecretsAbsence(context.Background()); got != tt.want {
				t.Fatalf("isFreshCorelessSecretsAbsence = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestRepositoryUpFreshSecretsAbsenceReachesConsentLifecycleWithoutMaterializing
// proves the card 0429-060 positive case at the ordinary repository route: a
// genuinely absent, owned selected core runtime with a first Secrets request
// reaches the existing consent-checked materialization lifecycle instead of the
// premature OpenBao readiness probe, and an absent consent produces no
// materialization or runtime side effects.
func TestRepositoryUpFreshSecretsAbsenceReachesConsentLifecycleWithoutMaterializing(t *testing.T) {
	target := configureTestTargetEmpty(t)
	repo := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(old); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	})
	if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte("services:\n  api:\n    image: example/api\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := "version: 1\napp:\n  name: fresh-secrets\n  environment: dev\nworkload:\n  components:\n    - api\nservices:\n  secrets: true\nsecrets:\n  required:\n    - name: API_TOKEN\n      generate:\n        type: hex\n        bytes: 32\n"
	if err := os.WriteFile(filepath.Join(repo, "baseharbor.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	_, err = routeRepositoryRuntimeUp(testOperatorContext(machineNoninteractiveContext(context.Background())), strings.NewReader(""), &out, &out, runtimeUpOptions{Yes: true})
	// The first-up gate must let the fresh absence through to the acknowledged
	// lifecycle, which stops at the provider impact consent challenge; it must
	// not fail the premature OpenBao readiness probe.
	if err == nil || !strings.Contains(err.Error(), "impact-confirmation-required") {
		t.Fatalf("fresh Secrets absence did not reach the consent-checked lifecycle: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "OpenBao is not initialized") || strings.Contains(out.String(), "runtime is not initialized") {
		t.Fatalf("fresh Secrets absence ran the premature readiness probe:\n%s", out.String())
	}
	// No consent was granted, so no provider may be materialized: the control
	// plane stays genuinely absent.
	runtimeRoot, err := targetRuntimeStateRoot(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"compose.yaml", "runtime.env", "topology.json"} {
		if _, statErr := os.Lstat(filepath.Join(runtimeRoot, name)); statErr == nil {
			t.Fatalf("consent-less fresh up materialized %s without authorization", name)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("inspect %s after consent-less fresh up: %v", name, statErr)
		}
	}
}

func TestRepositoryUpCoreOptionsCannotInitializeApplicationSource(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("compose.yaml", []byte("services:\n  api:\n    image: example/api\n"), 0600); err != nil {
		t.Fatal(err)
	}
	handled, err := routeRepositoryRuntimeUp(context.Background(), strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, runtimeUpOptions{Yes: true, HA: true})
	if !handled || err == nil || !strings.Contains(err.Error(), "baha platform local up") {
		t.Fatalf("management option silently changed application scope: %v", err)
	}
	if _, err := os.Stat("baseharbor.yaml"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected management option initialized authored source: %v", err)
	}
}

// writeCorelessRuntimeArtifact places one control-plane runtime artifact under
// the selected Target's runtime root for the fresh-absence regression fixtures.
func writeCorelessRuntimeArtifact(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestIsFreshCorelessSecretsAbsenceFailsClosedOnExistingOrIncompleteRuntime
// proves the first-up Secrets gate only recognizes a genuinely absent runtime
// when a valid owner installation exists. Any missing, invalid, foreign, damaged
// or unverifiable owner installation, or any existing/incomplete control-plane
// artifact must fail closed into the existing readiness probe instead of being
// mistaken for a fresh Coreless absence (card 0429-060).
func TestIsFreshCorelessSecretsAbsenceFailsClosedOnExistingOrIncompleteRuntime(t *testing.T) {
	tests := []struct {
		name string
		seed func(t *testing.T, root string, targetName string)
		want bool
	}{
		{
			name: "valid owner with absent runtime is fresh",
			seed: func(t *testing.T, root string, targetName string) {
				// seedProviderRuntimeOwner creates a valid installation.json
				seedProviderRuntimeOwner(t, context.Background(), targetName, "docker", false)
			},
			want: true,
		},
		{
			name: "no installation.json fails closed",
			seed: func(t *testing.T, root string, targetName string) {
				// No owner installation: not fresh
			},
			want: false,
		},
		{
			name: "compose-only incomplete metadata fails closed",
			seed: func(t *testing.T, root string, targetName string) {
				seedProviderRuntimeOwner(t, context.Background(), targetName, "docker", false)
				writeCorelessRuntimeArtifact(t, root, "compose.yaml", "services: {}\n")
			},
			want: false,
		},
		{
			name: "env-only incomplete metadata fails closed",
			seed: func(t *testing.T, root string, targetName string) {
				seedProviderRuntimeOwner(t, context.Background(), targetName, "docker", false)
				writeCorelessRuntimeArtifact(t, root, "runtime.env", "BASEHARBOR_CORE_DEFAULT_NETWORK_EXTERNAL=false\n")
			},
			want: false,
		},
		{
			name: "compose and env without topology fails closed",
			seed: func(t *testing.T, root string, targetName string) {
				seedProviderRuntimeOwner(t, context.Background(), targetName, "docker", false)
				writeCorelessRuntimeArtifact(t, root, "compose.yaml", "services: {}\n")
				writeCorelessRuntimeArtifact(t, root, "runtime.env", "BASEHARBOR_CORE_DEFAULT_NETWORK_EXTERNAL=false\n")
			},
			want: false,
		},
		{
			name: "complete existing runtime fails closed",
			seed: func(t *testing.T, root string, targetName string) {
				seedProviderRuntimeOwner(t, context.Background(), targetName, "docker", false)
				writeCorelessRuntimeArtifact(t, root, "compose.yaml", "services: {}\n")
				writeCorelessRuntimeArtifact(t, root, "runtime.env", "BASEHARBOR_CORE_DEFAULT_NETWORK_EXTERNAL=false\n")
				writeCorelessRuntimeArtifact(t, root, "topology.json", "{\"version\":1,\"ha\":false}\n")
			},
			want: false,
		},
		{
			name: "damaged topology fails closed",
			seed: func(t *testing.T, root string, targetName string) {
				seedProviderRuntimeOwner(t, context.Background(), targetName, "docker", false)
				writeCorelessRuntimeArtifact(t, root, "compose.yaml", "services: {}\n")
				writeCorelessRuntimeArtifact(t, root, "runtime.env", "BASEHARBOR_CORE_DEFAULT_NETWORK_EXTERNAL=false\n")
				writeCorelessRuntimeArtifact(t, root, "topology.json", "{corrupt")
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := configureTestTargetEmpty(t)
			root, err := targetRuntimeStateRoot(target)
			if err != nil {
				t.Fatal(err)
			}
			tt.seed(t, root, target.Name)
			if got := isFreshCorelessSecretsAbsence(context.Background()); got != tt.want {
				t.Fatalf("isFreshCorelessSecretsAbsence = %v, want %v", got, tt.want)
			}
		})
	}
}
