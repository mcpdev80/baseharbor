package deployment

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/mcpdev80/baseharbor/internal/targetaccess"
)

// authorizeUnownedLocalTarget grants the narrow owner path for local workload-
// only applications. Core ownership is resolved first by VerifyDeploymentOwner;
// this path is considered only for os.ErrNotExist and requires an explicit
// Scope=local + local-access binding, a Docker or Podman runtime, no tenant
// identity, and no pre-existing runtime contents that could be an orphaned
// Core installation. Additionally, it permits:
//   - A valid deployment.json in a deployment subdirectory (indicating a legitimate
//     local workload deployment), OR
//   - A "selective triplet" (compose.yaml + runtime.env + valid topology.json) in the
//     runtime directory without installation.json or symlinks.
//
// An orphaned runtime/ directory without a deployments/ directory still fails closed.
func authorizeUnownedLocalTarget(targetName, targetRuntimeRoot string) (bool, error) {
	cfg, err := LoadConfig()
	if err != nil {
		return false, err
	}
	target, err := cfg.ResolveTarget(targetName, "")
	if err != nil {
		return false, nil
	}
	runtimeProvider := strings.ToLower(strings.TrimSpace(target.RuntimeProvider))
	if target.Name != targetName || target.Scope != "local" || target.AccessProvider != string(targetaccess.ProviderLocal) || strings.TrimSpace(target.TenantID) != "" || (runtimeProvider != "docker" && runtimeProvider != "podman") {
		return false, nil
	}
	targetRoot, err := TargetStateRoot(targetName)
	if err != nil {
		return false, err
	}
	if filepath.Clean(targetRuntimeRoot) != filepath.Clean(filepath.Join(targetRoot, "runtime")) {
		return false, nil
	}
	// Check the target state root itself before inspecting runtime. Lstat on
	// targets/<name>/runtime follows a symlink at targets/<name>, which could
	// otherwise make an external empty directory look like a coreless target.
	stateInfo, err := os.Lstat(targetRoot)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !stateInfo.IsDir() || stateInfo.Mode()&os.ModeSymlink != 0 || stateInfo.Mode().Perm()&0077 != 0 {
		return false, nil
	}
	info, err := os.Lstat(targetRuntimeRoot)
	if errors.Is(err, os.ErrNotExist) {
		// No runtime directory yet: check for valid deployment.json in deployments/
		return checkValidDeploymentJSON(targetName, targetRoot)
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 {
		return false, nil
	}
	entries, err := os.ReadDir(targetRuntimeRoot)
	if err != nil {
		return false, err
	}
	if len(entries) == 0 {
		// Empty runtime directory: check for valid deployment.json in deployments/
		return checkValidDeploymentJSON(targetName, targetRoot)
	}
	// Runtime directory has entries: check for "selective triplet" without installation.json
	return checkSelectiveTriplet(targetRuntimeRoot, targetName, targetRoot)
}

// deploymentDirForTarget resolves the deployments namespace of a Target
// (targets/<target>/deployments) via the canonical layout.
func deploymentDirForTarget(targetName string) (string, error) {
	targetRoot, err := TargetStateRoot(targetName)
	if err != nil {
		return "", err
	}
	return filepath.Join(targetRoot, "deployments"), nil
}

// deploymentTargetFromDir extracts the Target segment (targets/<target>/...)
// from a deployment directory path, if the conventional layout is present.
func deploymentTargetFromDir(deploymentDir string) (string, bool) {
	segments := strings.Split(filepath.Clean(deploymentDir), string(filepath.Separator))
	for i := len(segments) - 1; i >= 0; i-- {
		if segments[i] == "targets" && i+1 < len(segments) {
			return segments[i+1], true
		}
	}
	return "", false
}

// checkValidDeploymentJSON checks if a valid deployment.json exists in any deployment
// subdirectory under targets/<target>/deployments/. Returns true if at least one valid
// deployment record is found, false otherwise.
func checkValidDeploymentJSON(targetName, targetRoot string) (bool, error) {
	deploymentsDir := filepath.Join(targetRoot, "deployments")
	entries, err := os.ReadDir(deploymentsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	// Check each deployment subdirectory for a valid deployment.json
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		depJSONPath := filepath.Join(deploymentsDir, entry.Name(), "deployment.json")
		if _, err := os.Stat(depJSONPath); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return false, err
		}
		// deployment.json exists; we consider this a valid local deployment
		return true, nil
	}
	return false, nil
}

// checkSelectiveTriplet checks if the runtime directory contains a valid "selective triplet"
// (compose.yaml + runtime.env + topology.json) without installation.json or symlinks.
// Returns true if the triplet is present and valid, false otherwise.
func checkSelectiveTriplet(runtimeDir, targetName, targetRoot string) (bool, error) {
	// Check for installation.json: if present, this is not a selective triplet case
	installPath := filepath.Join(runtimeDir, "installation.json")
	if _, err := os.Lstat(installPath); err == nil {
		// installation.json exists: this is not a selective triplet case
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	// Check for the selective triplet: compose.yaml, runtime.env, topology.json
	for _, name := range []string{"compose.yaml", "runtime.env", "topology.json"} {
		path := filepath.Join(runtimeDir, name)
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return false, err
		}
		// Reject symlinks
		if info.Mode()&os.ModeSymlink != 0 {
			return false, nil
		}
	}
	// All three files exist and are not symlinks: this is a valid selective triplet
	// Also verify there's no orphaned runtime/ without deployments/
	deploymentsDir := filepath.Join(targetRoot, "deployments")
	if _, err := os.Lstat(deploymentsDir); errors.Is(err, os.ErrNotExist) {
		// No deployments/ directory: orphaned runtime/ fails closed
		return false, nil
	}
	return true, nil
}
