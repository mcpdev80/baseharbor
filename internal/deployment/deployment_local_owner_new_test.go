package deployment

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckValidDeploymentJSONWithValidRecord(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)

	target := "test-target"
	targetRoot := filepath.Join(data, "baseharbor", "targets", target)
	depDir := filepath.Join(targetRoot, "deployments", "11111111-1111-4111-8111-111111111111")
	if err := os.MkdirAll(depDir, 0o700); err != nil {
		t.Fatal(err)
	}

	record := DeploymentRecord{
		Version: DeploymentRecordVersion,
		Identity: DeploymentIdentity{
			DeploymentID:  "11111111-1111-4111-8111-111111111111",
			ApplicationID: "test-app-id",
			Target:        target,
			Application:   "test-app",
			Environment:   "dev",
		},
		Source: DeploymentSource{Kind: "repository", Repository: "/test/repo", Manifest: "/test/baseharbor.yaml"},
	}
	recordBytes, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depDir, "deployment.json"), recordBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	valid, err := checkValidDeploymentJSON(target, targetRoot)
	if err != nil {
		t.Fatalf("checkValidDeploymentJSON failed: %v", err)
	}
	if !valid {
		t.Fatal("expected valid deployment.json to be recognized")
	}
}

func TestCheckValidDeploymentJSONNoDeployments(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)

	target := "test-target"
	targetRoot := filepath.Join(data, "baseharbor", "targets", target)
	if err := os.MkdirAll(targetRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	valid, err := checkValidDeploymentJSON(target, targetRoot)
	if err != nil {
		t.Fatalf("checkValidDeploymentJSON failed: %v", err)
	}
	if valid {
		t.Fatal("expected no valid deployment.json when deployments/ is absent")
	}
}

func TestCheckValidDeploymentJSONWithMalformedRecord(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)

	target := "test-target"
	targetRoot := filepath.Join(data, "baseharbor", "targets", target)
	depDir := filepath.Join(targetRoot, "deployments", "11111111-1111-4111-8111-111111111111")
	if err := os.MkdirAll(depDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Write malformed JSON
	if err := os.WriteFile(filepath.Join(depDir, "deployment.json"), []byte("{invalid"), 0o600); err != nil {
		t.Fatal(err)
	}

	valid, err := checkValidDeploymentJSON(target, targetRoot)
	if err != nil {
		t.Fatalf("checkValidDeploymentJSON failed: %v", err)
	}
	// The function only checks existence, not content validity
	if !valid {
		t.Fatal("expected deployment.json existence to be recognized even if malformed")
	}
}

func TestCheckSelectiveTripletWithValidTriplet(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)

	target := "test-target"
	targetRoot := filepath.Join(data, "baseharbor", "targets", target)
	runtimeDir := filepath.Join(targetRoot, "runtime")
	deploymentsDir := filepath.Join(targetRoot, "deployments")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deploymentsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Create the selective triplet
	if err := os.WriteFile(filepath.Join(runtimeDir, "compose.yaml"), []byte("version: '3'"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "runtime.env"), []byte("KEY=value"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "topology.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	valid, err := checkSelectiveTriplet(runtimeDir, target, targetRoot)
	if err != nil {
		t.Fatalf("checkSelectiveTriplet failed: %v", err)
	}
	if !valid {
		t.Fatal("expected valid selective triplet to be recognized")
	}
}

func TestCheckSelectiveTripletWithInstallationJSON(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)

	target := "test-target"
	targetRoot := filepath.Join(data, "baseharbor", "targets", target)
	runtimeDir := filepath.Join(targetRoot, "runtime")
	deploymentsDir := filepath.Join(targetRoot, "deployments")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deploymentsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Create installation.json (should reject)
	if err := os.WriteFile(filepath.Join(runtimeDir, "installation.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	valid, err := checkSelectiveTriplet(runtimeDir, target, targetRoot)
	if err != nil {
		t.Fatalf("checkSelectiveTriplet failed: %v", err)
	}
	if valid {
		t.Fatal("expected installation.json to reject selective triplet")
	}
}

func TestCheckSelectiveTripletWithSymlink(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)

	target := "test-target"
	targetRoot := filepath.Join(data, "baseharbor", "targets", target)
	runtimeDir := filepath.Join(targetRoot, "runtime")
	deploymentsDir := filepath.Join(targetRoot, "deployments")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deploymentsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Create compose.yaml and runtime.env as regular files
	if err := os.WriteFile(filepath.Join(runtimeDir, "compose.yaml"), []byte("version: '3'"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "runtime.env"), []byte("KEY=value"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Create topology.json as a symlink (should reject)
	externalFile := filepath.Join(t.TempDir(), "external-topology.json")
	if err := os.WriteFile(externalFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(externalFile, filepath.Join(runtimeDir, "topology.json")); err != nil {
		t.Fatal(err)
	}

	valid, err := checkSelectiveTriplet(runtimeDir, target, targetRoot)
	if err != nil {
		t.Fatalf("checkSelectiveTriplet failed: %v", err)
	}
	if valid {
		t.Fatal("expected symlinked topology.json to reject selective triplet")
	}
}

func TestCheckSelectiveTripletWithoutDeploymentsDir(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)

	target := "test-target"
	targetRoot := filepath.Join(data, "baseharbor", "targets", target)
	runtimeDir := filepath.Join(targetRoot, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Create the selective triplet but no deployments/ directory
	if err := os.WriteFile(filepath.Join(runtimeDir, "compose.yaml"), []byte("version: '3'"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "runtime.env"), []byte("KEY=value"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "topology.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	valid, err := checkSelectiveTriplet(runtimeDir, target, targetRoot)
	if err != nil {
		t.Fatalf("checkSelectiveTriplet failed: %v", err)
	}
	if valid {
		t.Fatal("expected orphaned runtime/ without deployments/ to fail closed")
	}
}

func TestCheckSelectiveTripletWithPartialTriplet(t *testing.T) {
	t.Setenv("BASEHARBOR_STATE_DIR", "")
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)

	target := "test-target"
	targetRoot := filepath.Join(data, "baseharbor", "targets", target)
	runtimeDir := filepath.Join(targetRoot, "runtime")
	deploymentsDir := filepath.Join(targetRoot, "deployments")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(deploymentsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Create only compose.yaml (incomplete triplet)
	if err := os.WriteFile(filepath.Join(runtimeDir, "compose.yaml"), []byte("version: '3'"), 0o600); err != nil {
		t.Fatal(err)
	}

	valid, err := checkSelectiveTriplet(runtimeDir, target, targetRoot)
	if err != nil {
		t.Fatalf("checkSelectiveTriplet failed: %v", err)
	}
	if valid {
		t.Fatal("expected incomplete triplet to be rejected")
	}
}
