package hostplatform_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestArchitectureGuardPlatformSpecificCode verifies that new platform-specific
// code (GOOS checks, /proc access, browser opening) is centralized in the
// hostplatform package and not scattered throughout the codebase.
//
// This is an allowlist-ratchet: existing occurrences are grandfathered in,
// but new occurrences outside the allowlist will fail the test.
func TestArchitectureGuardPlatformSpecificCode(t *testing.T) {
	// Get repository root (two levels up from this test file)
	_, currentFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test location")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(currentFile), "..", ".."))

	// Allowlist of files that currently contain platform-specific code
	// These are grandfathered in; new files must use hostplatform interfaces
	allowlist := map[string]bool{
		// Existing GOOS checks and /proc access (grandfathered)
		"internal/accesswizard/controller.go":                           true,
		"internal/apierror/pagination.go":                               true,
		"internal/application/environment.go":                           true,
		"internal/application/manifest_parse.go":                        true,
		"internal/application/manifest_validation.go":                   true,
		"internal/application/perses_datasource_seam.go":                true,
		"internal/application/perses_runtime.go":                        true,
		"internal/application/plan.go":                                  true,
		"internal/application/provider_pki_rotation_runtime.go":         true,
		"internal/application/remote_managed_runtime.go":                true,
		"internal/application/repository_manifest.go":                   true,
		"internal/application/runtime_postgres.go":                      true,
		"internal/application/shared_backends_convergence_runtime.go":   true,
		"internal/application/shared_backends.go":                       true,
		"internal/cli/terminal.go":                                      true,
		"internal/controlplaneruntime/connector_transport.go":           true,
		"internal/controlplaneruntime/server_run.go":                    true,
		"internal/coreupdate/dcs_recovery_contract.go":                  true,
		"internal/coreupdate/ha_postgres_pin.go":                        true,
		"internal/coreupdate/ha_spilo_compose.go":                       true,
		"internal/coreupdate/plan.go":                                   true,
		"internal/credential/native/credfill_noninteractive_test.go":    true,
		"internal/credential/native/host.go":                            true,
		"internal/database/workstation_enrollment.go":                   true,
		"internal/deployment/environment_association.go":                true,
		"internal/deployment/registry_conflict.go":                      true,
		"internal/deployment/target.go":                                 true,
		"internal/development/pinned_git_archive.go":                    true,
		"internal/development/source_snapshot.go":                       true,
		"internal/devgateway/gateway.go":                                true,
		"internal/environment/environment.go":                           true,
		"internal/exposure/caddy.go":                                    true,
		"internal/health/doctor.go":                                     true,
		"internal/hostresource/memory.go":                               true,
		"internal/hosttrust/browser_nss.go":                             true,
		"internal/hosttrust/hosttrust.go":                               true,
		"internal/hosttrust/hosttrust_system_e2e_test.go":               true,
		"internal/identityprovider/keycloak_database_reload.go":         true,
		"internal/identityprovider/keycloak_driver.go":                  true,
		"internal/identityprovider/operator.go":                         true,
		"internal/logs/realization.go":                                  true,
		"internal/logs/recovery.go":                                     true,
		"internal/machine/contract.go":                                  true,
		"internal/machinehttp/handler.go":                               true,
		"internal/machinehttp/source_transfer.go":                       true,
		"internal/machinehttp/store.go":                                 true,
		"internal/metrics/realization.go":                               true,
		"internal/objectstorage/seaweedfs.go":                           true,
		"internal/openbao/bootstrap.go":                                 true,
		"internal/operatorauth/login.go":                                true,
		"internal/providers/runtime/podman/quadlet_project.go":          true,
		"internal/providers/runtime/podman/quadlet_render.go":           true,
		"internal/providers/runtime/podman/quadlet_runtime.go":          true,
		"internal/providertopology/completed_prerequisites.go":          true,
		"internal/providerui/application.go":                            true,
		"internal/providerupgrade/openbao/adapter.go":                   true,
		"internal/repositoryinspect/capability_detection_js_context.go": true,
		"internal/repositoryinspect/capability_detection_runtime.go":    true,
		"internal/repositoryinspect/compose_detection.go":               true,
		"internal/runtime/compose_command.go":                           true,
		"internal/runtime/control_plane_inventory.go":                   true,
		"internal/runtime/docker_engine.go":                             true,
		"internal/runtime/openbao_sslmode_guard_test.go":                true,
		"internal/runtime/remoteprojection/quadlet_init.go":             true,
		"internal/runtimeexplorer/contract.go":                          true,
		"internal/runtimeexplorer/terminal.go":                          true,
		"internal/runtimeobservability/observer.go":                     true,
		"internal/serviceaccess/perses_config_render.go":                true,
		"internal/serviceaccess/perses_gateway.go":                      true,
		"internal/stableid/lock.go":                                     true,
		"internal/stableid/lock_probe.go":                               true,
		"internal/stableid/lock_probe_platform_test.go":                 true,
		"internal/stableid/lock_unix.go":                                true,
		"internal/targetsession/project_quadlet_init.go":                true,
		"internal/targetsession/project_quadlet_order.go":               true,
		"internal/telemetry/realization.go":                             true,
		"internal/testsupport/containersecurity/security_test.go":       true,
	}

	// Find all Go files in internal/ (excluding hostplatform itself)
	err := filepath.Walk(filepath.Join(root, "internal"), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Skip hostplatform package (it's allowed to have platform-specific code)
		if strings.Contains(path, "internal/hostplatform/") {
			return nil
		}

		// Only check .go files, not tests in hostplatform
		if !strings.HasSuffix(path, ".go") {
			return nil
		}

		// Make path relative to root for allowlist check
		relPath, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}

		// Check if file is in allowlist
		if allowlist[relPath] {
			return nil
		}

		// Parse the file and check for platform-specific patterns
		fset := token.NewFileSet()
		node, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			// If we can't parse it, skip it (might be generated or invalid)
			return nil
		}

		// Check for runtime.GOOS usage
		ast.Inspect(node, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok {
					if ident.Name == "runtime" && sel.Sel.Name == "GOOS" {
						t.Errorf("new GOOS check found in %s: use hostplatform interfaces instead", relPath)
					}
				}
			}
			return true
		})

		// Check for /proc/ access
		src, err := os.ReadFile(path)
		if err != nil {
			return nil
		}

		content := string(src)
		if strings.Contains(content, `"/proc/`) || strings.Contains(content, "`/proc/") {
			t.Errorf("new /proc access found in %s: use hostplatform interfaces instead", relPath)
		}

		// Check for browser opening (exec.Command with browser names)
		if strings.Contains(content, "xdg-open") ||
			strings.Contains(content, "open -a") ||
			strings.Contains(content, "start ") {
			// Check if this is in a test file (tests are allowed)
			if !strings.HasSuffix(path, "_test.go") {
				t.Errorf("new browser opening found in %s: use hostplatform.BrowserOpen interface instead", relPath)
			}
		}

		return nil
	})

	if err != nil {
		t.Fatalf("failed to walk internal directory: %v", err)
	}
}

// TestArchitectureGuardHostPlatformBoundaries verifies that the hostplatform
// package does not import platform-specific packages directly.
func TestArchitectureGuardHostPlatformBoundaries(t *testing.T) {
	// Get repository root
	_, currentFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test location")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(currentFile), "..", ".."))

	// hostplatform should only define interfaces and fakes
	// It should not import platform-specific packages like:
	// - os/exec (for browser opening)
	// - syscall (for system calls)
	// - runtime (for GOOS checks) - except in fakes for testing

	fset := token.NewFileSet()

	// Parse all files in hostplatform
	err := filepath.Walk(filepath.Join(root, "internal", "hostplatform"), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Only check non-test files
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}

		if !strings.HasSuffix(path, ".go") {
			return nil
		}

		node, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}

		// Check imports
		for _, imp := range node.Imports {
			impPath := strings.Trim(imp.Path.Value, `"`)

			// These imports are forbidden in hostplatform (except in tests)
			forbiddenImports := []string{
				"os/exec",
				"syscall",
			}

			for _, forbidden := range forbiddenImports {
				if impPath == forbidden {
					t.Errorf("hostplatform should not import %s (found in %s)", forbidden, path)
				}
			}
		}

		return nil
	})

	if err != nil {
		t.Fatalf("failed to walk hostplatform directory: %v", err)
	}
}
