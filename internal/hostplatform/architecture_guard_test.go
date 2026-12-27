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
//
// Per card 0429-002 (issue #819), this guard MUST also cover cmd/baha for:
// - Direct /proc reads in presentation code (tui_host_resources.go, etc.)
// - Duplicate browser-open switches (human_open.go vs operatorauth/login.go)
// - GOOS branching that should use hostplatform interfaces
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

	// Allowlist for cmd/baha files that currently contain platform-specific code
	// These are grandfathered in; new files must use hostplatform interfaces
	cmdBahaAllowlist := map[string]bool{
		// Existing GOOS checks and /proc access in cmd/baha (grandfathered per #819)
		"cmd/baha/application_registry_source_test.go":  true, // test file with GOOS check
		"cmd/baha/control_plane_operations.go":          true, // reports OS status
		"cmd/baha/development_runtime_image.go":         true, // Linux-only dev runtime
		"cmd/baha/dev_hosts.go":                         true, // Linux-only dev hosts
		"cmd/baha/onboarding_managed_service.go":        true, // Linux-only onboarding
		"cmd/baha/oras_setup.go":                        true, // platform-specific ORAS
		"cmd/baha/rootless_bootstrap.go":                true, // Linux rootless setup
		"cmd/baha/update.go":                            true, // Linux-only self-update
		"cmd/baha/guided_password_file_linux.go":        true, // Linux-specific (build tag)
		"cmd/baha/guided_password_source_linux_test.go": true, // test for Linux file
		"cmd/baha/tui_host_resources.go":                true, // /proc reads (presentation)
		"cmd/baha/app_observability_probe_test.go":      true, // test with /proc fixture
		"cmd/baha/operator_tenant_bootstrap_test.go":    true, // test with xdg-open marker
		"cmd/baha/app_memory_preflight.go":              true, // mentions /proc in error message (not actual access)
	}

	// Find all Go files in internal/ (excluding hostplatform itself)
	err := filepath.Walk(filepath.Join(root, "internal"), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Skip hostplatform package (it's allowed to have platform-specific code).
		// Normalize separators so the native Windows lane matches too.
		if strings.Contains(filepath.ToSlash(path), "internal/hostplatform/") {
			return nil
		}

		// Only check .go files, not tests in hostplatform
		if !strings.HasSuffix(path, ".go") {
			return nil
		}

		// Make path relative to root for allowlist check. The allowlist uses
		// slash-separated paths, so normalize on native Windows runners too.
		relPath, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relPath = filepath.ToSlash(relPath)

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

		// Check for browser opening in non-test files using AST, mirroring the
		// cmd/baha check below: only actual exec.Command / exec.CommandContext
		// calls whose launcher argument is a browser command (xdg-open,
		// "open -a ...", "start") are flagged. Raw substring matching produced
		// false positives on comments (e.g. "first-start checks" in
		// internal/providers/runtime/podman/quadlet_exec.go), so the guard now
		// inspects real call expressions instead of any string occurrence.
		if !strings.HasSuffix(path, "_test.go") {
			ast.Inspect(node, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "exec" &&
							(sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext") {
							// CommandContext takes the context first, so the
							// launcher is the second argument there.
							argIdx := 0
							if sel.Sel.Name == "CommandContext" {
								argIdx = 1
							}
							if len(call.Args) > argIdx {
								if lit, ok := call.Args[argIdx].(*ast.BasicLit); ok && lit.Kind == token.STRING {
									cmd := strings.Trim(lit.Value, `"`)
									if cmd == "xdg-open" || strings.HasPrefix(cmd, "open -a") || cmd == "start" {
										t.Errorf("new browser opening found in %s: use hostplatform.BrowserOpen interface instead", relPath)
									}
								}
							}
						}
					}
				}
				return true
			})
		}

		return nil
	})

	if err != nil {
		t.Fatalf("failed to walk internal directory: %v", err)
	}

	// Now check cmd/baha directory
	err = filepath.Walk(filepath.Join(root, "cmd", "baha"), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Only check .go files
		if !strings.HasSuffix(path, ".go") {
			return nil
		}

		// Make path relative to root for allowlist check (slash-separated).
		relPath, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relPath = filepath.ToSlash(relPath)

		// Check if file is in cmd/baha allowlist
		if cmdBahaAllowlist[relPath] {
			return nil
		}

		// Parse the file and check for platform-specific patterns
		fset := token.NewFileSet()
		node, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			// If we can't parse it, skip it (might be generated or invalid)
			return nil
		}

		// Check for runtime.GOOS usage in non-test files (test files are allowed)
		if !strings.HasSuffix(path, "_test.go") {
			ast.Inspect(node, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if ident, ok := sel.X.(*ast.Ident); ok {
						if (ident.Name == "runtime" || ident.Name == "goruntime") && sel.Sel.Name == "GOOS" {
							t.Errorf("new GOOS check found in %s: use hostplatform interfaces instead", relPath)
						}
					}
				}
				return true
			})
		}

		// Check for /proc/ access in non-test files using AST to avoid false positives in comments
		if !strings.HasSuffix(path, "_test.go") {
			// Use AST to find actual string literals containing /proc/
			ast.Inspect(node, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					val := lit.Value
					if strings.Contains(val, "/proc/") {
						t.Errorf("new /proc access found in %s: use hostplatform interfaces instead", relPath)
					}
				}
				return true
			})

			// Check for browser opening commands in non-test files
			// Only check for exec.Command calls with browser names, not any string occurrence
			ast.Inspect(node, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == "exec" && sel.Sel.Name == "Command" {
							// Check first argument for browser commands
							if len(call.Args) > 0 {
								if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
									cmd := strings.Trim(lit.Value, `"`)
									if cmd == "xdg-open" || strings.HasPrefix(cmd, "open -a") || cmd == "start" {
										t.Errorf("new browser opening found in %s: use hostplatform.BrowserOpen interface instead", relPath)
									}
								}
							}
						}
					}
				}
				return true
			})
		}

		return nil
	})

	if err != nil {
		t.Fatalf("failed to walk cmd/baha directory: %v", err)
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
