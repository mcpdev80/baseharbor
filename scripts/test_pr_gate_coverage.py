"""Tests for declarative PR gate coverage validation and resolution."""
import copy
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location(
    "validate_pr_gate_coverage", ROOT / "validate-pr-gate-coverage.py")
coverage_module = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(coverage_module)
PLANNER_SPEC = importlib.util.spec_from_file_location(
    "pr_gate_plan", ROOT / "pr-gate-plan.py")
planner = importlib.util.module_from_spec(PLANNER_SPEC)
PLANNER_SPEC.loader.exec_module(planner)

DOCKER = "atomic/docker/data-capabilities"
PODMAN = "atomic/podman/data-capabilities"
LIFECYCLE = "atomic/podman/lifecycle"


def catalog():
    return {
        "schema": coverage_module.SCHEMA,
        "release": "v0.4.27",
        "surfaces": [
            "runtime.container-ownership",
            "application.data-capabilities",
            "application.lifecycle",
            "installation.destroy-retry",
            "installation.second-target-conflict",
        ],
        "packages": [
            {"path": "internal/runtime", "surfaces": ["runtime.container-ownership"]}
        ],
        "components": [
            {"id": "runtime.container-identity",
             "path": "internal/runtime/container_identity.go",
             "surfaces": ["runtime.container-ownership"]},
            {"id": "podman.installation-destroy",
             "path": "cmd/baha/installation_destroy_native_test.go",
             "surfaces": ["installation.destroy-retry"]},
            {"id": "podman.second-target-conflict-tests",
             "path": "cmd/baha/second_target_conflict_native_test.go",
             "surfaces": ["installation.second-target-conflict"]},
        ],
        "gates": [
            {"id": DOCKER, "runtime": "docker", "selection_scope": "focused",
             "covers": ["runtime.container-ownership", "application.data-capabilities"]},
            {"id": PODMAN, "runtime": "podman", "selection_scope": "focused",
             "covers": ["runtime.container-ownership", "application.data-capabilities"]},
            {"id": LIFECYCLE, "runtime": "podman", "selection_scope": "focused",
             "covers": ["application.lifecycle"]},
        ],
        "native_checks": [
            {"id": "native/podman/installation-destroy", "runtime": "podman",
             "covers": ["installation.destroy-retry"],
             "source_components": ["podman.installation-destroy"],
             "selection_scope": "focused"},
            {"id": "native/podman/second-target-conflict", "runtime": "podman",
             "covers": ["installation.second-target-conflict"],
             "source_components": ["podman.second-target-conflict-tests"],
             "selection_scope": "focused"},
        ],
    }


def requirements():
    ids = [DOCKER, PODMAN, LIFECYCLE]
    return {
        "releases": ["v0.4.27"],
        "gates": [{"id": gate_id, "required_for": ["v0.4.27"]} for gate_id in ids],
    }


class CoverageCatalogTests(unittest.TestCase):
    def test_registered_loki_production_sources_require_both_engine_gates(self):
        # Card 0430-016 baseline registration: the existing focused integration
        # gates actually exercise Loki on both engines, not the legacy native
        # dispatcher. The exact mapping must never collapse to Docker-only.
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        minima = coverage_module.load_native_source_minima(ROOT / "pr-native-source-minima.json")
        rows = {r["path"]: r for r in current["components"]}
        for name in ("credential_rotation", "lifecycle", "rolling_rotation", "realization", "state"):
            path = f"internal/logs/{name}.go"
            with self.subTest(path=path):
                row = rows[path]
                self.assertIs(row["runtime_specific"], True)
                expected_minima = {"gate.loki-runtime"}
                required = {f"atomic/{engine}/loki-runtime" for engine in ("docker", "podman")}
                if name == "realization":
                    expected_minima.update(f"source.gate.atomic.{engine}.observability" for engine in ("docker", "podman"))
                    required.update(f"atomic/{engine}/observability" for engine in ("docker", "podman"))
                self.assertEqual(expected_minima, set(minima[path]))
                self.assertTrue(expected_minima <= set(row["surfaces"]))
                selected, missing = coverage_module.resolve_covered_gates([path], current)
                self.assertEqual([], missing)
                self.assertTrue(required <= set(selected), selected)

    def test_runtime_neutral_package_fallback_uses_docker_representative(self):
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["internal/runtime/new_feature.go"], catalog())
        self.assertEqual([DOCKER], selected)
        self.assertEqual([], unresolved)

    def test_podman_only_component_selects_exact_podman_gate(self):
        data = catalog()
        data["components"] = [{"id": "podman.only", "path": "internal/podman/only.go",
                               "surfaces": ["application.lifecycle"]}]
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["internal/podman/only.go"], data)
        self.assertEqual([LIFECYCLE], selected)
        self.assertEqual([], unresolved)

    def test_shared_and_podman_only_changes_keep_their_own_smallest_gates(self):
        data = catalog()
        data["components"].append({"id": "podman.only", "path": "internal/podman/only.go",
                                   "surfaces": ["application.lifecycle"]})
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["internal/runtime/container_identity.go", "internal/podman/only.go"], data)
        self.assertEqual([DOCKER, LIFECYCLE], selected)
        self.assertEqual([], unresolved)

    def test_exact_runtime_neutral_component_uses_docker_representative(self):
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["internal/runtime/container_identity.go"], catalog())
        self.assertEqual([DOCKER], selected)
        self.assertEqual([], unresolved)

    def test_podman_container_identity_changes_select_only_podman_data_gate(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["internal/runtime/container_identity.go",
             "internal/runtime/container_identity_test.go",
             "internal/runtime/service_retirement_test.go"], current)
        self.assertEqual(["atomic/podman/data-capabilities"], selected)
        self.assertEqual([], unresolved)

    def test_podman_pinned_service_stop_selects_only_podman_lifecycle(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["internal/runtime/service_stop.go",
             "internal/runtime/service_stop_test.go"], current)
        self.assertEqual(["atomic/podman/lifecycle"], selected)
        self.assertEqual([], unresolved)

    def test_selective_identity_runtime_test_has_both_executable_lifecycle_gates(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["cmd/baha/app_identity_selective_runtime_test.go"], current)
        self.assertEqual(["atomic/docker/lifecycle", "atomic/podman/lifecycle"], selected)
        self.assertEqual([], unresolved)
        component = next(row for row in current["components"]
                         if row["path"] == "cmd/baha/app_identity_selective_runtime_test.go")
        self.assertEqual(["source.gate.atomic.docker.lifecycle",
                          "source.gate.atomic.podman.lifecycle"], component["surfaces"])

    def test_perses_runtime_smoke_selects_only_its_docker_native_check(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        paths = ("internal/application/perses_runtime.go",
                 "internal/application/perses_runtime_test.go",
                 "internal/metrics/perses_dashboard_provision_native_test.go")
        for path in paths:
            with self.subTest(path=path):
                selected = coverage_module.resolve_native_checks([path], current)
                self.assertEqual(["native/docker/perses-runtime-smoke"], selected)
                component = next(row for row in current["components"] if row["path"] == path)
                expected_test = ("TestPersesDashboardImportDockerIsolated" if path.endswith("native_test.go")
                                 else "TestPersesRuntimeSmokeDockerIsolated")
                self.assertEqual([expected_test],
                                 component["required_test_names"])
        self.assertEqual([], coverage_module.resolve_native_checks(
            ["internal/application/manifest.go"], current))

    def test_perses_dashboard_producer_selects_runtime_import_gate(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        for path in ("internal/application/runtime_postgres.go",
                     "internal/metrics/perses_dashboard_provision.go",
                     "internal/metrics/perses_dashboard_provision_test.go",
                     "internal/metrics/perses_dashboard_provision_native_test.go"):
            with self.subTest(path=path):
                self.assertEqual(["native/docker/perses-runtime-smoke"],
                                 coverage_module.resolve_native_checks([path], current))
        component = next(row for row in current["components"]
                         if row["path"] == "internal/metrics/perses_dashboard_provision_native_test.go")
        self.assertEqual(["TestPersesDashboardImportDockerIsolated"],
                         component["required_test_names"])

    def test_application_observability_source_and_test_select_both_gates(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        expected = ["atomic/docker/observability", "atomic/podman/observability"]
        for path in ("internal/application/runtime_observability.go",
                     "internal/application/runtime_observability_trace_source_test.go"):
            with self.subTest(path=path):
                selected, unresolved = coverage_module.resolve_covered_gates([path], current)
                self.assertEqual(expected, selected)
                self.assertEqual([], unresolved)
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["internal/application/provider_union.go"], current)
        self.assertEqual([], selected)
        self.assertEqual(["internal/application/provider_union.go"], unresolved)

    def test_deleted_source_without_catalog_row_resolves_by_deletion(self):
        # card 0428-253 (precedent #1789): dead source whose deletion the
        # planner exempted (statuses map) must not come back as an uncataloged
        # change; without the exemption the fail-loud contract stands.
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "internal/metrics/perses_dashboards_promql_test.go"
        self.assertTrue(all(row.get("path") != path for row in current["components"]))
        selected, unresolved = coverage_module.resolve_covered_gates([path], current)
        self.assertEqual([], selected)
        self.assertEqual([path], unresolved)
        selected, unresolved = coverage_module.resolve_covered_gates(
            [path], current, {path: "deleted"})
        self.assertEqual([], selected)
        self.assertEqual([], unresolved)

    def test_deleted_source_selects_nothing_even_with_remaining_catalog_row(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "internal/metrics/perses_dashboards_test.go"
        selected, unresolved = coverage_module.resolve_covered_gates(
            [path], current, {path: "deleted"})
        self.assertEqual([], selected)
        self.assertEqual([], unresolved)

    def test_status_map_never_exempts_non_deletion_statuses(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "internal/newarea/feature.go"
        for status in ("modified", "added", "renamed", "copied", "type_changed"):
            with self.subTest(status=status):
                selected, unresolved = coverage_module.resolve_covered_gates(
                    [path], current, {path: status})
                self.assertEqual([], selected)
                self.assertEqual([path], unresolved)
        # Without a status map the resolver behaves exactly as before.
        selected, unresolved = coverage_module.resolve_covered_gates([path], current)
        self.assertEqual([], selected)
        self.assertEqual([path], unresolved)

    def test_planner_deletion_exemption_contract(self):
        # card 0428-253: unit coverage of the exemption contract (the
        # end-to-end replay lives in scripts/test_pr_ci_fallback.py against
        # the real #1789 commits). A deleted path the checkout catalog owns -
        # exact row or package root - is exempted; a path it no longer lists
        # is NOT exempted by this function (plan() resolves that case through
        # the trusted base-catalog read). Other statuses never exempt.
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        sibling = "internal/metrics/perses_dashboards_test.go"

        def diff(changes):
            return {'target_base_sha': 'a' * 40, 'head_sha': 'b' * 40,
                    'merge_base_sha': 'c' * 40, 'integration_sha': 'd' * 40,
                    'broad_required': False, 'reasons': [], 'changes': changes}

        self.assertEqual({sibling: "deleted"}, planner.deletion_exemption(
            diff([{'status': 'deleted', 'path': sibling}]), current))
        package_root = next(row["path"].rstrip("/") for row in current["packages"])
        inside = package_root + "/exemption_probe_test.go"
        self.assertEqual({inside: "deleted"}, planner.deletion_exemption(
            diff([{'status': 'deleted', 'path': inside}]), current))
        dead = "internal/metrics/perses_dashboards_promql_test.go"
        self.assertEqual({}, planner.deletion_exemption(
            diff([{'status': 'deleted', 'path': dead}]), current))
        for status in ("modified", "added", "renamed", "type_changed"):
            with self.subTest(status=status):
                self.assertEqual({}, planner.deletion_exemption(
                    diff([{'status': status, 'path': sibling}]), current))

    def test_coreless_backend_baseline_has_both_integration_gate_owners_and_test_anchor(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "cmd/baha/app_backend_selective_runtime_test.go"
        selected, unresolved = coverage_module.resolve_covered_gates([path], current)
        self.assertEqual(["integration/docker/coreless-lifecycle",
                          "integration/podman/coreless-lifecycle"], selected)
        self.assertEqual([], unresolved)
        component = next(row for row in current["components"] if row["path"] == path)
        self.assertEqual(["TestSelectiveBackendCleanupPreservesRuntimeBaseline"],
                         component["required_test_names"])
        executor = importlib.util.spec_from_file_location(
            "pre_release_integration", ROOT / "pre-release-integration.py")
        integration = importlib.util.module_from_spec(executor)
        executor.loader.exec_module(integration)
        with tempfile.TemporaryDirectory() as temporary:
            source = Path(temporary) / path
            source.parent.mkdir(parents=True)
            source.write_text("func TestSelectiveBackendCleanupPreservesRuntimeBaseline(t *testing.T) {}\n")
            application_path = Path(temporary) / "cmd/baha/app_application_backend_runtime_test.go"
            application_path.write_text(
                "func TestSelectiveApplicationBackendRuntimeAddRemoveReAdd(t *testing.T) {}\n")
            for gate in selected:
                self.assertEqual(
                    [["./cmd/baha", "-run", "^TestSelectiveBackendCleanupPreservesRuntimeBaseline$",
                      "-timeout", "20m"]],
                    integration.coreless_anchor_checks(gate, temporary))

    def test_environment_destroy_native_test_selects_both_coreless_gates(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "cmd/baha/env_destroy_integration_test.go"
        selected, unresolved = coverage_module.resolve_covered_gates([path], current)
        self.assertEqual(["integration/docker/coreless-lifecycle",
                          "integration/podman/coreless-lifecycle"], selected)
        self.assertEqual([], unresolved)
        component = next(row for row in current["components"] if row["path"] == path)
        self.assertTrue(component["runtime_specific"])
        self.assertEqual(["TestEnvironmentDestroyNativeLifecycle"],
                         component["required_test_names"])

    def test_environment_destroy_sources_resolve_both_coreless_gates(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        for path in ("cmd/baha/application_provider_authorization.go",
                     "internal/application/provider_preferences.go",
                     "cmd/baha/mcp_environment_destroy.go",
                     "cmd/baha/unified_cli.go"):
            with self.subTest(path=path):
                selected, unresolved = coverage_module.resolve_covered_gates([path], current)
                expected_gates = ["integration/docker/coreless-lifecycle",
                                  "integration/podman/coreless-lifecycle"]
                if path == "cmd/baha/mcp_environment_destroy.go":
                    expected_gates.insert(0, "atomic/static/mcp")
                self.assertEqual(expected_gates, selected)
                self.assertEqual([], unresolved)
                self.assertEqual(
                    ["native/docker/coreless-lifecycle",
                     "native/docker/environment-destroy",
                     "native/podman/coreless-lifecycle",
                     "native/podman/environment-destroy"],
                    coverage_module.resolve_native_checks([path], current))

    def test_environment_destroy_bindings_keep_existing_components(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        new_ids = {"source.cmd.bha.application.provider.authorization.go",
                   "source.internal_application.provider.preferences.go",
                   "source.cmd.baha.mcp.environment.destroy",
                   "source.cmd.baha.unified.cli",
                   "source.canonical-cli.internal.application.runtime.inspect",
                   "source.canonical-cli.cmd.baha.app.mcp.lifecycle.acceptance.test",
                   "source.canonical-cli.cmd.baha.app.runtime.retirement.native.test",
                   "source.internal_runtime_resolver_resolver_go"}
        expected = {
            "native/docker/coreless-lifecycle": {
                "source.cmd_baha_mcp_additional_read_tools_go",
                "cmd.baha.runtime_integration_test_support_test",
                "source.cmd.baha.app.backend.selective.runtime.test.go",
                "source.cmd.baha.app.application.backend.runtime.test.go",
                "source.cmd.baha.app.capability.runtime.test.go",
                "source.cmd.baha.app.https.selective.runtime.test.go",
                "source.cmd.baha.application.otlp.handoff.runtime.test.go",
                "source.internal_application_external_provider_resolution_go",
            } | new_ids,
            "native/podman/coreless-lifecycle": {
                "source.cmd_baha_mcp_additional_read_tools_go",
                "cmd.baha.runtime_integration_test_support_test",
                "source.cmd.baha.app.backend.selective.runtime.test.go",
                "source.cmd.baha.app.application.backend.runtime.test.go",
                "source.cmd.baha.app.capability.runtime.test.go",
                "source.cmd.baha.app.https.selective.runtime.test.go",
                "source.cmd.baha.application.otlp.handoff.runtime.test.go",
            } | new_ids,
            "native/docker/environment-destroy": {
                "source.cmd.baha.env.destroy.integration.test",
                "source.internal_application_external_provider_resolution_go",
            } | new_ids,
            "native/podman/environment-destroy": {
                "source.cmd.baha.env.destroy.integration.test",
            } | new_ids,
        }
        for check in current["native_checks"]:
            if check["id"] in expected:
                self.assertEqual(expected[check["id"]],
                                 set(check["source_components"]), check["id"])

    def test_0428_430_catalog_only_and_unrelated_changes_do_not_select_the_pair(self):
        # A catalog-only or unrelated diff must not newly select the
        # environment-destroy native pair through these components.
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        for path in ("scripts/pr-gate-coverage.json",
                     "docs/how-to/example.md",
                     "internal/application/provider_registry.go"):
            with self.subTest(path=path):
                self.assertEqual([], coverage_module.resolve_native_checks([path], current))

    def test_shared_backend_helper_maps_to_both_coreless_integration_gates(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "cmd/baha/app_backend_shared_runtime_test.go"
        selected, unresolved = coverage_module.resolve_covered_gates([path], current)
        self.assertEqual(["integration/docker/coreless-lifecycle",
                          "integration/podman/coreless-lifecycle"], selected)
        self.assertEqual([], unresolved)

    def test_application_backend_coreless_acceptance_is_anchored_to_both_integration_gates(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "cmd/baha/app_application_backend_runtime_test.go"
        selected, unresolved = coverage_module.resolve_covered_gates([path], current)
        self.assertEqual(["integration/docker/coreless-lifecycle",
                          "integration/podman/coreless-lifecycle"], selected)
        self.assertEqual([], unresolved)
        component = next(row for row in current["components"] if row["path"] == path)
        self.assertEqual(["TestSelectiveApplicationBackendRuntimeAddRemoveReAdd"],
                         component["required_test_names"])

    def test_coreless_executor_and_workflows_select_both_runtime_gates(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        expected = ["integration/docker/coreless-lifecycle",
                    "integration/podman/coreless-lifecycle"]
        paths = ["scripts/pre-release-integration.py",
                 ".github/workflows/pre-release.yml",
                 ".github/workflows/targeted-integration.yml"]
        for path in paths:
            with self.subTest(path=path):
                selected, unresolved = coverage_module.resolve_covered_gates([path], current)
                self.assertEqual(expected, selected)
                self.assertEqual([], unresolved)

    def test_runtime_suite_workflow_selects_docker_and_podman_light_gates(self):
        # Card 0428-352 (PR #1812 run 45771862723): a candidate that modifies
        # ONLY the reusable runtime suite fell through the planner's workflow
        # catch-all with selected_gates=[], so the PR Selected Runtime matrix
        # was [not-required] and the fourteen PR-scope Light runtime gates
        # (the seven families guided, lifecycle, policy, connectivity,
        # reconciliation, failure and full-destroy on both docker and podman,
        # jobs runtime_light_gates_* in the release requirements) never
        # executed. The catalog is the sole runtime-gate
        # authority: the planner replaces selected_gates with the
        # resolve_covered_gates output (pr-gate-plan.py plan(): "The catalog is
        # the sole authority for runtime gate selection."), so the catalog rows
        # - and no planner change, no workflow change - arm the route.
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        expected = sorted(gate["id"] for gate in requirements["gates"]
                         if any("light" in job for job in gate.get("jobs", []))
                         and "v0.4.27" in gate.get("required_for", []))
        self.assertEqual(14, len(expected))
        path = ".github/workflows/pre-release-runtime-suite.yml"
        selected, unresolved = coverage_module.resolve_covered_gates([path], current)
        self.assertEqual(expected, selected)
        self.assertEqual([], unresolved)
        # The release catalog must keep every selected gate executable.
        self.assertTrue(set(expected) <= {gate["id"] for gate in requirements["gates"]
                                         if "v0.4.27" in gate.get("required_for", [])})
        # The full trusted planner (real mapping, same inputs CI uses) resolves
        # the exact single-workflow-file diff shape to those fourteen gates.
        diff = {
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "modified", "path": path}],
        }
        result = planner.plan(diff, requirements, mapping)
        self.assertEqual("resolved", result["coverage_status"])
        self.assertEqual([], result["unresolved_coverage"])
        self.assertEqual(expected, result["selected_gates"])

    def test_coreless_fixture_acceptance_files_are_anchored_to_both_integration_gates(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        expected = ["integration/docker/coreless-lifecycle",
                    "integration/podman/coreless-lifecycle"]
        for path, test_name in (
            ("cmd/baha/app_capability_runtime_test.go", "TestApplicationCapabilityLifecycleExistingCore"),
            ("cmd/baha/app_https_selective_runtime_test.go", "TestSelectiveHTTPSRuntimeAddRemoveReAdd"),
            ("cmd/baha/application_otlp_handoff_runtime_test.go", "TestManagedRegisteredOTLPNativeConsumerHandoff"),
        ):
            with self.subTest(path=path):
                selected, unresolved = coverage_module.resolve_covered_gates([path], current)
                self.assertEqual(expected, selected)
                self.assertEqual([], unresolved)
                component = next(row for row in current["components"] if row["path"] == path)
                self.assertEqual([test_name], component["required_test_names"])

    def test_service_stop_maps_to_podman_lifecycle_and_executor_runs_test_anchor(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        for path in ("internal/runtime/service_stop.go", "internal/runtime/service_stop_test.go"):
            with self.subTest(path=path):
                selected, unresolved = coverage_module.resolve_covered_gates([path], current)
                self.assertEqual([LIFECYCLE], selected)
                self.assertEqual([], unresolved)
                component = next(row for row in current["components"] if row["path"] == path)
                self.assertEqual(["TestSelectedStopAcceptsPinnedContainerName"],
                                 component["required_test_names"])
        workflow = (ROOT.parent / ".github/workflows/pre-release-runtime-suite.yml").read_text()
        self.assertIn("run_native_test ./internal/runtime TestSelectedStopAcceptsPinnedContainerName",
                      workflow)

    def test_trusted_pr_plan_simulates_both_coreless_and_podman_lifecycle_routes(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        for path, expected in (
            ("cmd/baha/app_backend_selective_runtime_test.go",
             ["integration/docker/coreless-lifecycle", "integration/podman/coreless-lifecycle"]),
            ("internal/runtime/service_stop.go", ["atomic/podman/lifecycle"]),
            ("internal/runtime/service_stop_test.go", ["atomic/podman/lifecycle"]),
        ):
            with self.subTest(path=path):
                diff = {
                    "target_base_sha": "a" * 40,
                    "head_sha": "b" * 40,
                    "merge_base_sha": "c" * 40,
                    "integration_sha": "d" * 40,
                    "broad_required": False,
                    "reasons": [],
                    "changes": [{"status": "modified", "path": path}],
                }
                result = planner.plan(diff, requirements, mapping)
                self.assertEqual("resolved", result["coverage_status"])
                self.assertEqual([], result["unresolved_coverage"])
                self.assertEqual(expected, result["selected_gates"])

    def test_unknown_package_is_returned_for_conservative_fallback(self):
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["internal/unknown/new_surface.go"], catalog())
        self.assertEqual([], selected)
        self.assertEqual(["internal/unknown/new_surface.go"], unresolved)

    def test_unrelated_changes_do_not_select_runtime_gates(self):
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["docs/how-to/example.md"], catalog())
        self.assertEqual([], selected)
        self.assertEqual(["docs/how-to/example.md"], unresolved)

    def test_podman_native_check_is_runtime_specific(self):
        selected = coverage_module.resolve_native_checks(
            ["cmd/baha/installation_destroy_native_test.go"], catalog())
        self.assertEqual(["native/podman/installation-destroy"], selected)

    def test_second_target_conflict_selects_only_its_runtime_check(self):
        selected = coverage_module.resolve_native_checks(
            ["cmd/baha/second_target_conflict_native_test.go"], catalog())
        self.assertEqual(["native/podman/second-target-conflict"], selected)

    def test_workstation_onboarding_selects_docker_and_podman_for_docs_and_test_changes(self):
        expected = ["native/docker/onboarding", "native/podman/workstation-onboarding"]
        data = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        for path in (
                "cmd/baha/workstation_onboarding_remote_native_test.go",
                "docs/how-to/operator-api.md",
                "docs/how-to/remote-workstation.md",
                "docs/spec/zero-friction-workstation-onboarding-v0427.md"):
            with self.subTest(path=path):
                self.assertEqual(expected, coverage_module.resolve_native_checks([path], data))

    def test_runtime_neutral_native_checks_use_docker_representative(self):
        data = catalog()
        data["components"].append({"id": "neutral.native", "path": "internal/neutral/native.go",
                                   "surfaces": ["application.data-capabilities"]})
        data["native_checks"] += [
            {"id": "native/docker/neutral", "runtime": "docker", "covers": ["application.data-capabilities"],
             "source_components": ["neutral.native"], "selection_scope": "focused"},
            {"id": "native/podman/neutral", "runtime": "podman", "covers": ["application.data-capabilities"],
             "source_components": ["neutral.native"], "selection_scope": "focused"},
        ]
        selected = coverage_module.resolve_native_checks(["internal/neutral/native.go"], data)
        self.assertEqual(["native/docker/neutral"], selected)

    def test_mixed_neutral_and_podman_native_sources_keep_both_scoped_checks(self):
        data = catalog()
        data["components"].append({"id": "neutral.native", "path": "internal/neutral/native.go",
                                   "surfaces": ["application.data-capabilities"]})
        data["native_checks"] += [
            {"id": "native/docker/data-capabilities", "runtime": "docker",
             "covers": ["application.data-capabilities"],
             "source_components": ["neutral.native"], "selection_scope": "focused"},
            {"id": "native/podman/data-capabilities", "runtime": "podman",
             "covers": ["application.data-capabilities"],
             "source_components": ["neutral.native"], "selection_scope": "focused"},
        ]
        selected = coverage_module.resolve_native_checks([
            "internal/neutral/native.go", "cmd/baha/installation_destroy_native_test.go"], data)
        self.assertEqual([
            "native/docker/data-capabilities",
            "native/podman/installation-destroy",
        ], selected)

    def test_catalog_accounts_for_every_active_release_gate(self):
        self.assertEqual([], coverage_module.validate(catalog(), requirements()))

    # card 0428-208 / #1746 (Owner authorization 2026-11-23): the validator fix at
    # validate-pr-gate-coverage.py:249-256 keeps every currently-required release gate
    # mandatory (the `missing` rule is unchanged) while allowing catalog gates whose
    # required_for lists only a NEWER release (future coverage) without an `extra` fail.

    def test_future_only_catalog_entry_passes_as_release_only(self):
        # (b) a catalog gate whose required_for is only v0.4.28 is allowed while the
        # catalog release field stays v0.4.27; it is not reported as `extra`.
        data = catalog()
        data["gates"].append({
            "id": "atomic/static/ci-fast-check", "runtime": "static",
            "class": "static", "scope": "pr",
            "covers": ["source.gate.atomic.static.ci.fast.check"], "kind": "static",
            "selection_scope": "release-only",
        })
        data["surfaces"].append("source.gate.atomic.static.ci.fast.check")
        requirements_dict = requirements()
        requirements_dict["releases"] = ["v0.4.27", "v0.4.28"]
        requirements_dict["gates"].append(
            {"id": "atomic/static/ci-fast-check", "required_for": ["v0.4.28"]})
        self.assertEqual([], coverage_module.validate(data, requirements_dict))

    def test_missing_current_required_gate_still_fails(self):
        # (a) a gate required for the active release field must still be present; the
        # future-coverage allowance never masks a genuinely missing current gate.
        data = catalog()
        del data["gates"][0]  # drop DOCKER, still required at v0.4.27
        errors = coverage_module.validate(data, requirements())
        self.assertTrue(
            any("coverage catalog omits active release gates" in e for e in errors))
        self.assertTrue(any("atomic/docker/data-capabilities" in e for e in errors))

    def test_release_field_stays_hard_required(self):
        # (c) a release field absent from the releases list is still rejected outright.
        data = catalog()
        data["release"] = "v0.4.99"
        errors = coverage_module.validate(data, requirements())
        self.assertTrue(
            any("is not in release requirements" in e for e in errors))

    def test_current_required_gate_still_fails_when_future_gate_missing(self):
        # The future allowance must not drop the mandatory `missing` enforcement: a
        # catalog that carries a v0.4.28-only gate but omits a v0.4.27 gate fails on
        # the missing current gate, not silently passes.
        data = catalog()
        data["gates"].append({
            "id": "atomic/static/ci-fast-check", "runtime": "static",
            "class": "static", "scope": "pr",
            "covers": ["source.gate.atomic.static.ci.fast.check"], "kind": "static",
            "selection_scope": "release-only",
        })
        data["surfaces"].append("source.gate.atomic.static.ci.fast.check")
        data["gates"].pop(0)  # also drop DOCKER (required at v0.4.27)
        requirements_dict = requirements()
        requirements_dict["releases"] = ["v0.4.27", "v0.4.28"]
        requirements_dict["gates"].append(
            {"id": "atomic/static/ci-fast-check", "required_for": ["v0.4.28"]})
        errors = coverage_module.validate(data, requirements_dict)
        self.assertTrue(any("omits active release gates" in e for e in errors))
        self.assertTrue(any("atomic/docker/data-capabilities" in e for e in errors))

    def test_repo_core_paths_preserve_legacy_release_gate_coverage(self):
        legacy = json.loads((ROOT / "pre-release-runtime-impact.json").read_text())
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        release_spec = importlib.util.spec_from_file_location(
            "release_planner", ROOT / "pre-release-check-plan.py")
        release_planner = importlib.util.module_from_spec(release_spec)
        release_spec.loader.exec_module(release_planner)
        active_release_gates = release_planner.available_gates(requirements, current["release"])
        release_only_gates = {
            gate["id"] for gate in current["gates"]
            if gate.get("selection_scope") == "release-only"
        }
        for path, expected in legacy["core"].items():
            with self.subTest(path=path):
                selected, _ = coverage_module.resolve_covered_gates([path], current)
                if path == "cmd/baha/core_installation_runtime_test.go":
                    release_selected = release_planner.affected_gates(
                        [path], [], requirements, current["release"], current, legacy)
                    self.assertIn("integration/docker/core-bootstrap", release_selected)
                    self.assertNotIn("integration/docker/core-bootstrap", selected)
                    continue
                # The release impact map can include gates introduced by a newer
                # release. PR coverage remains pinned to its declared release,
                # so only require gates active for that coverage version here.
                expected = set(expected) & active_release_gates
                expected_release_only = expected & release_only_gates
                if path in {
                    "internal/identityprovider/keycloak_files.go",
                    "internal/identityprovider/keycloak_driver.go",
                    "internal/identityprovider/keycloak_admin_login_test.go",
                }:
                    # The stock HA identity runners execute during release qualification.
                    expected_release_only |= expected & {"ha/docker/identity", "ha/podman/identity"}
                if expected_release_only:
                    release_selected = release_planner.affected_gates(
                        [path], [], requirements, current["release"], current, legacy)
                    self.assertLessEqual(expected_release_only, set(release_selected))
                    self.assertTrue(expected_release_only.isdisjoint(selected))
                    expected -= expected_release_only
                # The full-release impact map names the two coreless integration
                # jobs, while PR CI executes this changed acceptance test through
                # the corresponding native lifecycle gates.
                if path == "cmd/baha/app_identity_selective_runtime_test.go":
                    expected = {gate.replace("integration/", "atomic/").replace(
                        "/coreless-lifecycle", "/lifecycle") for gate in expected}
                expected = {gate for gate in expected
                            if not (gate.startswith(("atomic/podman/", "integration/podman/")) and
                                    gate.replace("/podman/", "/docker/") in expected)}
                self.assertTrue(expected <= set(selected),
                                f"legacy gates {expected} missing from {selected}")

    def test_shared_openbao_login_change_uses_docker_pr_representative(self):
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["internal/openbao/bootstrap_auth.go"],
            json.loads((ROOT / "pr-gate-coverage.json").read_text()))
        self.assertEqual(["atomic/docker/control-plane-recovery"], selected)
        self.assertEqual([], unresolved)

    def test_package_surface_without_gate_owner_is_rejected(self):
        data = catalog()
        data["gates"] = [gate for gate in data["gates"] if gate["id"] != DOCKER and gate["id"] != PODMAN]
        errors = coverage_module.validate(data, requirements())
        self.assertTrue(any("has no release gate owner" in error for error in errors))

    def test_unknown_gate_and_path_traversal_are_rejected(self):
        data = catalog()
        data["packages"][0]["path"] = "../internal/runtime"
        data["gates"][0]["id"] = "atomic/docker/does-not-exist"
        errors = coverage_module.validate(data, requirements())
        self.assertTrue(any("normalized repository-relative directory" in error for error in errors))
        self.assertTrue(any("unknown release gate" in error for error in errors))

    def test_pr_plan_routes_podman_identity_to_its_runtime_gate(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        changes = [{"status": "modified", "path": "internal/runtime/container_identity.go"}]
        diff = {
            "target_base_sha": "a" * 40,
            "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40,
            "integration_sha": "d" * 40,
            "broad_required": False,
            "reasons": [],
            "changes": changes,
        }
        result = planner.plan(diff, requirements, mapping)
        self.assertEqual("resolved", result["coverage_status"])
        self.assertNotIn(DOCKER, result["selected_gates"])
        self.assertIn(PODMAN, result["selected_gates"])
        self.assertNotIn("atomic/podman/control-plane-recovery", result["selected_gates"])
        self.assertNotIn("atomic/podman/backup-restore", result["selected_gates"])
        self.assertNotIn("journey/podman", result["selected_gates"])
        self.assertEqual([PODMAN], result["selected_gates"])

    def test_pr_plan_routes_podman_container_identity_to_podman_gate(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        diff = {
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [
                {"status": "modified", "path": "internal/runtime/container_identity.go"},
                {"status": "modified", "path": "internal/runtime/container_identity_test.go"},
                {"status": "modified", "path": "internal/runtime/service_retirement_test.go"},
            ],
        }
        result = planner.plan(diff, requirements, mapping)
        self.assertEqual("resolved", result["coverage_status"])
        self.assertEqual(["atomic/podman/data-capabilities"], result["selected_gates"])

    def test_trusted_workflow_copies_gate_coverage_beside_planner(self):
        workflow = (ROOT.parent / ".github/workflows/ci.yml").read_text()
        step = workflow.split('          for policy_file in ', 1)[1].split(
            '          done', 1)[0]
        for policy_file in ("pr-gate-plan.py", "validate-pr-gate-coverage.py",
                            "pr-gate-coverage.json"):
            self.assertIn(policy_file, step)
            self.assertIn('git show "$controller:scripts/$policy_file"', step)

    def test_copied_trusted_planner_keeps_runtime_coverage(self):
        with tempfile.TemporaryDirectory() as folder:
            temp = Path(folder)
            for name in ("pr-gate-plan.py", "validate-pr-gate-coverage.py",
                         "pr-gate-coverage.json"):
                (temp / name).write_bytes((ROOT / name).read_bytes())
            diff = {
                "target_base_sha": "a" * 40, "head_sha": "b" * 40,
                "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
                "broad_required": False, "reasons": [],
                "changes": [{"status": "modified",
                             "path": "cmd/baha/app_identity_selective_runtime_test.go"}],
            }
            diff_path = temp / "diff.json"
            diff_path.write_text(json.dumps(diff))
            result = subprocess.check_output([
                "python3", str(temp / "pr-gate-plan.py"), "--diff", str(diff_path),
                "--requirements", str(ROOT / "release-requirements.json"),
                "--mapping", str(ROOT / "pr-gate-map-v1.json"),
            ], cwd=ROOT.parent, env={**__import__("os").environ,
                                    "GITHUB_REPOSITORY": "mcpdev80/baseharbor",
                                    "GITHUB_BASE_REF": "develop"}, text=True)
            plan_result = json.loads(result)
            self.assertEqual(["atomic/docker/lifecycle", "atomic/podman/lifecycle"],
                             plan_result["selected_gates"])

    def test_legacy_app_core_requirement_keeps_only_declared_narrow_gates(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        diff = {
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "modified", "path": "cmd/baha/app_core_requirement.go"}],
        }
        result = planner.plan(diff, requirements, mapping)
        self.assertEqual("resolved", result["coverage_status"])
        self.assertFalse(result["broad_required"])
        self.assertEqual([], result["unresolved_coverage"])
        self.assertEqual([
            "atomic/docker/data-capabilities", "atomic/docker/guided",
        ], result["selected_gates"])
        self.assertFalse(any("journey/" in gate for gate in result["selected_gates"]))

    def test_podman_doctor_change_selects_only_podman_lifecycle(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        diff = {
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "modified", "path": "cmd/baha/podman_doctor_checks.go"}],
        }
        result = planner.plan(diff, requirements, mapping)
        self.assertEqual(["atomic/podman/lifecycle"], result["selected_gates"])

    def test_unreviewed_runtime_file_is_rejected_not_falled_back(self):
        # Fail-loud guard (card 0428-242): a changed runtime source with no
        # declared catalog owner must abort with exit != 0, never resolve to a
        # broad false-pass. The conservative fallback never runs for an
        # uncataloged source.
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        diff = {
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "modified", "path": "internal/runtime/new_feature.go"}],
        }
        with self.assertRaises(ValueError) as ctx:
            planner.plan(diff, requirements, mapping, conservative_fallback=True)
        message = str(ctx.exception)
        self.assertIn("internal/runtime/new_feature.go", message)
        self.assertIn("scripts/pr-gate-coverage.json", message)
        self.assertIn("atomic.docker.data.capabilities", message)
        self.assertTrue("fallback_used" not in message)

    def test_unknown_source_is_rejected_not_falled_back(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        diff = {
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "added", "path": "internal/unknown/new.go"}],
        }
        with self.assertRaises(ValueError) as ctx:
            planner.plan(diff, requirements, mapping, conservative_fallback=True)
        self.assertIn("internal/unknown/new.go", str(ctx.exception))
        self.assertNotIn("go-unit-tests", str(ctx.exception))

    def test_runtime_hint_without_catalog_owner_is_rejected(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        diff = {
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "modified", "path": "internal/runtime/new_feature.go"}],
        }
        with self.assertRaises(ValueError):
            planner.plan(diff, requirements, mapping, conservative_fallback=True)

    # card 0428-242: catalog + fail-loud guardian.

    def test_app_broker_catalog_entry_resolves_to_data_capabilities_gates(self):
        # (catalog) cmd/baha/app_broker.go is declared with the two data.capabilities
        # surfaces, matching the app_apply.go pattern, and resolves to the atomic
        # data-capabilities gate (never empty/gray).
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        component = next(
            row for row in current["components"] if row["path"] == "cmd/baha/app_broker.go")
        self.assertEqual(
            ["source.gate.atomic.docker.data.capabilities",
             "source.gate.atomic.podman.data.capabilities"], component["surfaces"])
        selected, unresolved = coverage_module.resolve_covered_gates(
            ["cmd/baha/app_broker.go"], current)
        self.assertEqual(["atomic/docker/data-capabilities"], selected)
        self.assertEqual([], unresolved)

    def test_planner_catalogs_app_broker_as_resolved(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        diff = {
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "modified", "path": "cmd/baha/app_broker.go"}],
        }
        # The declarative catalog provides the runtime route for this CLI source.
        result = planner.plan(diff, requirements, mapping, conservative_fallback=True)
        self.assertEqual("resolved", result["coverage_status"])
        self.assertEqual([], result["unresolved_coverage"])
        self.assertEqual(["atomic/docker/data-capabilities"], result["selected_gates"])

    def test_uncataloged_source_is_rejected_with_precise_next_action(self):
        # (guardian) an uncataloged source aborts with exit != 0 and a message
        # that names the missing catalog id/path and the exact next step.
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        diff = {
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "modified", "path": "internal/runtime/new_feature.go"}],
        }
        with self.assertRaises(ValueError) as ctx:
            planner.plan(diff, requirements, mapping, conservative_fallback=True)
        message = str(ctx.exception)
        self.assertIn("internal/runtime/new_feature.go", message)
        self.assertIn("scripts/pr-gate-coverage.json", message)
        self.assertIn("source.internal_runtime_new_feature_go", message)
        self.assertIn("atomic.docker.data.capabilities", message)

    def test_ghost_source_absent_from_candidate_tree_fails_loud(self):
        # card 0428-278: a coverage row whose declared component path matches a
        # changed path but whose file is ABSENT from the candidate tree must
        # fail loud with the path and source id, never select its gate by
        # longest-prefix absorption. The Perses paths are registered for the
        # candidate. Keep this check independent of checkout state: an
        # explicitly empty synthetic tree must still reject them as ghosts.
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        for path in ("internal/metrics/perses_dashboard_provision.go",
                     "internal/metrics/perses_dashboard_provision_test.go"):
            with self.subTest(path=path):
                self.assertEqual([path],
                                 coverage_module.candidate_source_missing([path], current, tree=set()))

    def test_present_source_in_candidate_tree_does_not_fail(self):
        # The same rows are valid forward-registration when their declared
        # source is present in the same candidate; the guard then selects the
        # gate as before.
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "internal/metrics/perses_dashboard_provision.go"
        self.assertEqual([],
                         coverage_module.candidate_source_missing([path], current, tree={path}))
        selected, unresolved = coverage_module.resolve_covered_gates([path], current)
        self.assertEqual(["atomic/docker/data-capabilities"], selected)
        self.assertEqual([], unresolved)

    def test_real_existing_source_flagged_absent_when_tree_omits_it(self):
        # A source present on develop that a candidate tree would omit is a
        # genuine ghost too: the guard reports it.
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "internal/metrics/perses_backend_status.go"
        self.assertTrue((ROOT.parent / "internal/metrics" / "perses_backend_status.go").exists())
        self.assertEqual([path],
                         coverage_module.candidate_source_missing([path], current, tree=set()))

    def test_ghost_source_absent_fails_loud_through_planner(self):
        # End-to-end: the trusted planner aborts a ghost source row with a
        # message naming the path and source id. A second immutable candidate
        # commit adds that same forward-registered source and must resolve it,
        # even though the planner checkout remains on the base tree.
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        diff = {
            "target_base_sha": "6944e8761af6f07b801f55e39bb9a5409226c10b",
            "head_sha": "b" * 40, "merge_base_sha": "c" * 40,
            "integration_sha": "d" * 40, "broad_required": False, "reasons": [],
            "changes": [{"status": "modified",
                         "path": "internal/metrics/perses_dashboard_provision.go"}],
        }
        work = str((ROOT.parent).resolve())
        base_coverage = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        self.assertTrue(any(row.get("path") ==
                            "internal/metrics/perses_dashboard_provision.go"
                            for row in base_coverage.get("components", [])))

        def candidate_checkout(parent, *, present):
            dst = str(Path(parent) / "checkout")
            base_head = subprocess.check_output(
                ["git", "-C", work, "rev-parse", "HEAD"], text=True).strip()
            # Use a shared clone with its own refs and .git directory. Copying
            # a linked worktree's .git pointer would let fixture commits move
            # the real lane branch while this test runs locally.
            subprocess.run(["git", "clone", "--shared", "--no-checkout", work, dst],
                           check=True, stdout=subprocess.DEVNULL,
                           stderr=subprocess.DEVNULL)
            subprocess.run(["git", "-C", dst, "checkout", "--detach", base_head],
                           check=True, stdout=subprocess.DEVNULL,
                           stderr=subprocess.DEVNULL)
            source = Path(dst) / "internal" / "metrics" / "perses_dashboard_provision.go"
            if present:
                source.parent.mkdir(parents=True, exist_ok=True)
                source.write_text("// candidate forward-registration source\n")
                add_args = ["add", "--", "internal/metrics/perses_dashboard_provision.go"]
            else:
                if source.exists():
                    source.unlink()
                    add_args = ["add", "-u", "--", "internal/metrics/perses_dashboard_provision.go"]
                else:
                    add_args = None
            if add_args:
                subprocess.run(["git", "-C", dst, *add_args], check=True,
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            staged = subprocess.run(["git", "-C", dst, "diff", "--cached", "--quiet"])
            if staged.returncode:
                subprocess.run(["git", "-C", dst, "-c", "user.name=Test",
                                "-c", "user.email=test@example.invalid", "commit",
                                "-m", "set candidate source presence"], check=True,
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            candidate_sha = subprocess.check_output(
                ["git", "-C", dst, "rev-parse", "HEAD"], text=True).strip()
            # The trusted planner executes from the base checkout while it
            # inspects the candidate tree by immutable SHA.
            subprocess.run(["git", "-C", dst, "checkout", "--detach", base_head],
                           check=True, stdout=subprocess.DEVNULL,
                           stderr=subprocess.DEVNULL)
            return dst, candidate_sha
        with tempfile.TemporaryDirectory() as absent:
            dst, candidate_sha = candidate_checkout(absent, present=False)
            absent_diff = dict(diff, head_sha=candidate_sha)
            with patch.object(planner, "_base_catalog_document",
                              return_value=base_coverage):
                with self.assertRaises(ValueError) as ctx:
                    planner.plan(absent_diff, requirements, mapping,
                                 repository=dst, conservative_fallback=True)
            message = str(ctx.exception)
            self.assertIn("internal/metrics/perses_dashboard_provision.go", message)
            self.assertIn("source.internal_metrics_perses_dashboard_provision_go", message)
            self.assertIn("scripts/pr-gate-coverage.json", message)
        with tempfile.TemporaryDirectory() as present:
            dst, candidate_sha = candidate_checkout(present, present=True)
            present_diff = dict(diff, head_sha=candidate_sha)
            with patch.object(planner, "_base_catalog_document",
                              return_value=base_coverage):
                result = planner.plan(present_diff, requirements, mapping,
                                      repository=dst, conservative_fallback=True)
            self.assertEqual("resolved", result["coverage_status"])
            self.assertIn("atomic/docker/data-capabilities", result["selected_gates"])

    def test_unrelated_docs_change_is_not_ghost(self):
        current = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        self.assertEqual([],
                         coverage_module.candidate_source_missing(["docs/guide.md"], current, tree=set()))


class ReleaseDemoPinSelectionTests(unittest.TestCase):
    """v0.4.28 demo-ref must select the exact pin validator (regression guard).

    Regression: pr-gate-plan.py used to match only docs/releases/v0.4.27.demo-ref,
    so a v0.4.28 demo-ref change fell through to the broad Go fallback and never
    scheduled the exact immutable Demo SHA validator. Changed demo pins of ANY
    active release must select the pin-specific validator.
    """

    def _release_diff(self, path):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        return planner.plan({
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "modified", "path": path}],
        }, requirements, mapping)

    def test_v0428_demo_ref_selects_exact_pin_validator(self):
        # Regression: v0.4.28 fell through the old v0.4.27-only match and got
        # the broad Go fallback instead of the pin validator. When the mapping
        # targets v0.4.28 the v0.4.28 demo-ref resolves to the pin validator.
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        result = planner.plan({
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "modified", "path": "docs/releases/v0.4.28.demo-ref"}],
        }, requirements, {**mapping, "release": "v0.4.28"})
        self.assertEqual("resolved", result["coverage_status"])
        self.assertEqual([], result["unresolved_coverage"])
        selected_ids = [c.get("id") for c in result["required_validation_checks"]]
        self.assertIn("demo-source-pin-validation", selected_ids)
        # A data-only release pin must NOT fall back to the broad Go matrix.
        self.assertFalse(result["broad_required"])
        self.assertEqual([], result["selected_gates"])

    def test_v0427_demo_ref_still_selects_exact_pin_validator(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        result = planner.plan({
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "modified", "path": "docs/releases/v0.4.27.demo-ref"}],
        }, requirements, {**mapping, "release": "v0.4.27"})
        self.assertEqual("resolved", result["coverage_status"])
        self.assertEqual([], result["unresolved_coverage"])
        selected_ids = [c.get("id") for c in result["required_validation_checks"]]
        self.assertIn("demo-source-pin-validation", selected_ids)
        self.assertFalse(result["broad_required"])
        self.assertEqual([], result["selected_gates"])

    def test_demo_ref_release_must_match_mapping_release(self):
        # A demo-ref path for one active release while the mapping targets a
        # different active release MUST still resolve to the pin validator:
        # every active-release demo-ref is release-scoped to its own release,
        # independent of the mapping release. The mapping stays pinned at
        # v0.4.27 to preserve catalog coherence; the selector recognizes a
        # v0.4.28 demo-ref pin without relocating the release-gating stack.
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        result = planner.plan({
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [{"status": "modified", "path": "docs/releases/v0.4.28.demo-ref"}],
        }, requirements, {**mapping, "release": "v0.4.27"})
        self.assertEqual("resolved", result["coverage_status"])
        self.assertEqual([], result["unresolved_coverage"])
        selected_ids = [c.get("id") for c in result["required_validation_checks"]]
        self.assertEqual(["demo-source-pin-validation"], selected_ids)



class ProviderDependencyRoutingTests(unittest.TestCase):
    def test_grouped_dependency_paths_keep_their_actual_runtime_owners(self):
        current = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        pairs = {
            'internal/application/assets/valkey-image/Dockerfile': ('data-capabilities', 'durable-key-value'),
            'internal/application/management_ui.go': ('data-capabilities', 'mongodb-runtime'),
            'internal/providerui/application.go': ('data-capabilities',),
        }
        for path, gates in pairs.items():
            with self.subTest(path=path):
                atomic, unknown = coverage_module.resolve_covered_gates([path], current)
                self.assertEqual([], unknown)
                self.assertEqual({f'atomic/{runtime}/{gate}' for runtime in ('docker', 'podman')
                                  for gate in gates}, set(atomic))
                self.assertEqual(['native/docker/data-capabilities', 'native/podman/data-capabilities'],
                                 coverage_module.resolve_native_checks([path], current))
        for suffix, groups in (('-single', ()), ('', ('ha/docker/data', 'ha/podman/data'))):
            path = f'internal/runtime/assets/compose{suffix}.yaml'
            with self.subTest(path=path):
                gates, unknown = coverage_module.resolve_covered_gates([path], current)
                self.assertEqual([], unknown)
                self.assertEqual({'integration/docker/core-bootstrap', 'integration/podman/core-bootstrap',
                                  *groups}, set(gates))


    def test_application_provider_routes_are_fail_closed_without_both_native_bindings(self):
        current = json.loads((ROOT / 'pr-gate-coverage.json').read_text())
        path = 'internal/application/management_ui.go'
        changed = {path: 'modified'}
        present = {path}
        gates = {'atomic/docker/data-capabilities', 'atomic/podman/data-capabilities',
                 'atomic/docker/mongodb-runtime', 'atomic/podman/mongodb-runtime'}
        reason = planner.APPLICATION_LIFECYCLE_UNRESOLVED + path
        self.assertEqual({reason}, planner.trusted_application_provider_reasons(
            current, changed, present, gates))
        self.assertFalse(planner.trusted_application_provider_reasons(
            current, changed, present, gates - {'atomic/podman/mongodb-runtime'}))
        self.assertFalse(planner.trusted_application_provider_reasons(
            current, {path: 'renamed'}, present, gates))
        component = next(row['id'] for row in current['components'] if row['path'] == path)
        podman = next(row for row in current['native_checks'] if row['id'] == 'native/podman/data-capabilities')
        podman['source_components'].remove(component)
        self.assertFalse(planner.trusted_application_provider_reasons(current, changed, present, gates))


class PublishedDevelopPinTests(unittest.TestCase):
    def test_forwarded_release_pin_must_match_an_annotated_main_release(self):
        pin = 'docs/releases/v0.4.29.demo-ref'
        with tempfile.TemporaryDirectory() as directory:
            repo = Path(directory)
            git = ['git', '-C', directory, '-c', 'user.name=CI fixture',
                   '-c', 'user.email=ci-fixture@example.invalid']
            subprocess.run(git + ['init', '-q', '-b', 'main'], check=True)
            (repo / pin).parent.mkdir(parents=True)
            (repo / pin).write_text('b' * 40 + '\n')
            subprocess.run(git + ['add', '--', pin], check=True)
            subprocess.run(git + ['commit', '-qm', 'Published pin'], check=True)
            published = subprocess.check_output(git + ['rev-parse', 'HEAD'], text=True).strip()
            subprocess.run(git + ['update-ref', 'refs/remotes/origin/main', published], check=True)
            subprocess.run(git + ['tag', '-a', 'v0.4.29', '-m', 'Published release'], check=True)
            subprocess.run(git + ['tag', 'v0.4.28'], check=True)
            self.assertEqual(b'b' * 40 + b'\n', planner.published_develop_blob(
                repo, 'mcpdev80/baseharbor', 'develop', published, 'v0.4.29', pin))
            self.assertIsNone(planner.published_develop_blob(
                repo, 'mcpdev80/baseharbor', 'release/v0.4.29', published, 'v0.4.29', pin))
            self.assertIsNone(planner.published_develop_blob(
                repo, 'mcpdev80/baseharbor', 'develop', published, 'v0.4.28', pin))
            (repo / pin).write_text('c' * 40 + '\n')
            subprocess.run(git + ['commit', '-qam', 'Unpublished pin'], check=True)
            changed = subprocess.check_output(git + ['rev-parse', 'HEAD'], text=True).strip()
            subprocess.run(git + ['tag', '-a', 'v0.4.30', '-m', 'Unpublished tag'], check=True)
            for tag in ('v0.4.29', 'v0.4.30'):
                with self.subTest(tag=tag):
                    self.assertIsNone(planner.published_develop_blob(
                        repo, 'mcpdev80/baseharbor', 'develop', changed, tag, pin))


class ReleaseDemoPinSelectionRegression(unittest.TestCase):
    """Regression matrix for the release-scoped demo-ref selector.

    The selector must resolve any active release demo-ref to the exact
    demo-source-pin validation; it must reject non-pin, inactive or mixed
    change sets rather than falling to a broad fallback. Uses the real repo
    release catalog so the planner's catalog validation passes.
    """

    def _load(self):
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        mapping = json.loads((ROOT / "pr-gate-map-v1.json").read_text())
        return requirements, mapping

    def _diff(self, path, status="modified"):
        return {"target_base_sha": "a" * 40, "head_sha": "b" * 40,
                "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
                "broad_required": False, "reasons": [],
                "changes": [{"status": status, "path": path}]}

    def _active_releases(self):
        return json.loads((ROOT / "release-requirements.json").read_text())["releases"]

    def test_each_active_release_demo_ref_resolves_to_source_validation(self):
        # Every demo-ref in the active catalog resolves to the exact
        # demo-source-pin-validation, never a broad fallback.
        requirements, base_mapping = self._load()
        expected = ["demo-source-pin-validation"]
        for release in self._active_releases():
            with self.subTest(release=release):
                path = "docs/releases/{}.demo-ref".format(release)
                mapping = {**base_mapping, "release": release}
                result = planner.plan(self._diff(path), requirements, mapping)
                self.assertEqual("resolved", result["coverage_status"])
                self.assertEqual([], result["unresolved_coverage"])
                self.assertEqual([], result["selected_gates"])
                self.assertEqual(expected,
                                 [row["id"] for row in result["required_validation_checks"]])

    def test_v0427_demo_pin_is_resolved(self):
        # Baseline regression: the historical v0.4.27 pin still resolves.
        requirements, mapping = self._load()
        result = planner.plan(self._diff("docs/releases/v0.4.27.demo-ref"),
                              requirements, {**mapping, "release": "v0.4.27"})
        self.assertEqual("resolved", result["coverage_status"])
        self.assertEqual(["demo-source-pin-validation"],
                         [row["id"] for row in result["required_validation_checks"]])

    def test_v0428_demo_pin_is_resolved(self):
        # Regression for the v0.4.28 pin that previously fell through.
        requirements, mapping = self._load()
        result = planner.plan(self._diff("docs/releases/v0.4.28.demo-ref"),
                              requirements, {**mapping, "release": "v0.4.28"})
        self.assertEqual("resolved", result["coverage_status"])
        self.assertEqual(["demo-source-pin-validation"],
                         [row["id"] for row in result["required_validation_checks"]])

    def test_non_pin_release_metadata_stays_fallback(self):
        # A non-pin release-metadata path is NOT a demo-ref; it must not
        # resolve to the demo pin validation.
        requirements, mapping = self._load()
        result = planner.plan(self._diff("docs/releases/v0.4.27.md"),
                              requirements, {**mapping, "release": "v0.4.27"})
        self.assertNotEqual(["demo-source-pin-validation"],
                            [row["id"] for row in result["required_validation_checks"]])

    def test_demo_pin_mixed_with_other_change_is_unresolved(self):
        # A demo-ref pin plus any other changed path must stay unresolved,
        # because the pin must be a standalone modified file.
        requirements, mapping = self._load()
        diff = {
            "target_base_sha": "a" * 40, "head_sha": "b" * 40,
            "merge_base_sha": "c" * 40, "integration_sha": "d" * 40,
            "broad_required": False, "reasons": [],
            "changes": [
                {"status": "modified", "path": "docs/releases/v0.4.27.demo-ref"},
                {"status": "modified", "path": "docs/guide.md"},
            ],
        }
        result = planner.plan(diff, requirements, {**mapping, "release": "v0.4.27"})
        self.assertEqual("unresolved", result["coverage_status"])
        self.assertTrue(
            any("v0.4.27 Demo source pin" in m for m in result["unresolved_coverage"]))


class TrustedNativeMinimumTests(unittest.TestCase):
    """Review finding 0428-356: trusted per-source native minimum, fail-closed.

    A candidate may register a new production source only when the trusted
    minima file declares its native minimum, the candidate declares at least
    those native surfaces, and the focused native checks covering the minimum
    actually resolve for the source. An omitted required runtime stays
    required: the additive flow rejects the candidate instead of silently
    under-selecting.
    """

    SOURCE = "cmd/baha/trusted_minimum_repro.go"
    COMPONENT = "candidate.trusted_minimum_repro"
    NATIVE_SURFACE = "installation.destroy-retry"
    OTHER_NATIVE_SURFACE = "installation.second-target-conflict"
    FOCUSED_SURFACE = "runtime.container-ownership"

    def candidate(self, surfaces, *, runtime_specific=None, native_bindings=()):
        row = {"id": self.COMPONENT, "path": self.SOURCE, "surfaces": list(surfaces)}
        if runtime_specific is not None:
            row["runtime_specific"] = runtime_specific
        return {
            "schema": coverage_module.SCHEMA,
            "release": "v0.4.27",
            "components": [row],
            "native_checks": [
                {"id": check_id, "source_components": [self.COMPONENT]}
                for check_id in native_bindings
            ],
        }

    def additive(self, candidate, minima):
        return coverage_module.additive_candidate_coverage(
            catalog(), candidate, [self.SOURCE], requirements(),
            [self.SOURCE], native_minima=minima)

    def test_omitted_native_surface_fails_closed(self):
        # The review repro: a focused PR-gate surface without any
        # native-relevant surface must not satisfy the additive flow.
        candidate = self.candidate([self.FOCUSED_SURFACE])
        with self.assertRaisesRegex(
                ValueError,
                "shrink the trusted native minimum for cmd/baha/trusted_minimum_repro\\.go"
                ": missing installation\\.destroy-retry"):
            self.additive(candidate, {self.SOURCE: [self.NATIVE_SURFACE]})

    def test_omitted_native_check_binding_fails_closed(self):
        # The native surface is declared, but the source is left out of the
        # source_components of the matching native check: the omitted native
        # check must stay required and the candidate must be rejected.
        candidate = self.candidate([self.FOCUSED_SURFACE, self.NATIVE_SURFACE])
        with self.assertRaisesRegex(
                ValueError,
                "omits required native check binding for "
                "cmd/baha/trusted_minimum_repro\\.go: "
                "native/podman/installation-destroy"):
            self.additive(candidate, {self.SOURCE: [self.NATIVE_SURFACE]})

    def test_missing_trusted_minimum_entry_fails_closed(self):
        candidate = self.candidate(
            [self.FOCUSED_SURFACE, self.NATIVE_SURFACE],
            native_bindings=["native/podman/installation-destroy"])
        with self.assertRaisesRegex(
                ValueError,
                "missing trusted native minimum mapping for new production source "
                "cmd/baha/trusted_minimum_repro\\.go"):
            self.additive(candidate, {})

    def test_satisfied_minimum_resolves_and_binds_native_check(self):
        candidate = self.candidate(
            [self.NATIVE_SURFACE],
            native_bindings=["native/podman/installation-destroy"])
        merged = self.additive(candidate, {self.SOURCE: [self.NATIVE_SURFACE]})
        self.assertEqual(
            ["native/podman/installation-destroy"],
            coverage_module.resolve_native_checks([self.SOURCE], merged))
        row = next(row for row in merged["components"] if row["path"] == self.SOURCE)
        self.assertIn(self.NATIVE_SURFACE, row["surfaces"])

    def test_baseline_removal_fails_closed(self):
        # 0429-038 negative (invariant: strictly additive): a candidate snapshot
        # that drops an existing trusted-native-minima entry is rejected, so the
        # trusted baseline can never be shrunk by a candidate PR.
        trusted = {self.SOURCE: [self.NATIVE_SURFACE],
                   "cmd/baha/other_trusted_source.go": [self.NATIVE_SURFACE]}
        stripped = {path: surfaces for path, surfaces in trusted.items()
                    if path != "cmd/baha/other_trusted_source.go"}
        with self.assertRaisesRegex(
                ValueError, "candidate cannot remove or change trusted native minima"):
            coverage_module.approved_candidate_minima(
                trusted, stripped, [self.SOURCE, "cmd/baha/other_trusted_source.go"])

    def test_minimum_surface_redirect_fails_closed(self):
        # 0429-038 negative (invariant: strictly additive): a candidate snapshot
        # that redirects the surfaces of an existing trusted minima entry from
        # native surface A to native surface B is rejected. Additions may add
        # surfaces for new sources, never reword the trusted baseline.
        trusted = {self.SOURCE: [self.NATIVE_SURFACE],
                   "cmd/baha/other_trusted_source.go": [self.NATIVE_SURFACE]}
        redirect = {self.SOURCE: [self.OTHER_NATIVE_SURFACE],
                    "cmd/baha/other_trusted_source.go": [self.NATIVE_SURFACE]}
        with self.assertRaisesRegex(
                ValueError, "candidate cannot remove or change trusted native minima"):
            coverage_module.approved_candidate_minima(
                trusted, redirect, [self.SOURCE, "cmd/baha/other_trusted_source.go"])

    def test_runtime_specific_minimum_requires_both_native_bindings(self):
        minima = {self.SOURCE: [self.NATIVE_SURFACE, self.OTHER_NATIVE_SURFACE]}
        one_side = self.candidate(
            [self.NATIVE_SURFACE, self.OTHER_NATIVE_SURFACE], runtime_specific=True,
            native_bindings=["native/podman/installation-destroy"])
        with self.assertRaisesRegex(
                ValueError,
                "omits required native check binding for "
                "cmd/baha/trusted_minimum_repro\\.go: "
                "native/podman/second-target-conflict"):
            self.additive(one_side, minima)
        both = self.candidate(
            [self.NATIVE_SURFACE, self.OTHER_NATIVE_SURFACE], runtime_specific=True,
            native_bindings=["native/podman/installation-destroy",
                             "native/podman/second-target-conflict"])
        merged = self.additive(both, minima)
        self.assertEqual(
            ["native/podman/installation-destroy",
             "native/podman/second-target-conflict"],
            coverage_module.resolve_native_checks([self.SOURCE], merged))

    def test_empty_minimum_is_an_explicit_owner_declaration(self):
        candidate = self.candidate([self.FOCUSED_SURFACE])
        merged = self.additive(candidate, {self.SOURCE: []})
        row = next(row for row in merged["components"] if row["path"] == self.SOURCE)
        self.assertEqual([self.FOCUSED_SURFACE], row["surfaces"])

    def test_minimum_surface_without_native_owner_fails_closed(self):
        # An Owner minimum may only name surfaces a trusted native check
        # covers; an unbacked entry is invalid trusted data, not a free pass.
        candidate = self.candidate([self.FOCUSED_SURFACE, "application.lifecycle"])
        with self.assertRaisesRegex(
                ValueError,
                "references surfaces no native check covers: "
                "application\\.lifecycle"):
            self.additive(candidate, {self.SOURCE: ["application.lifecycle"]})

    def test_non_production_additions_stay_outside_the_minimum(self):
        row = {"id": "candidate.tools_helper", "path": "scripts/tools/helper.py",
               "surfaces": [self.FOCUSED_SURFACE]}
        candidate = {"schema": coverage_module.SCHEMA, "release": "v0.4.27",
                     "components": [row], "native_checks": []}
        merged = coverage_module.additive_candidate_coverage(
            catalog(), candidate, ["scripts/tools/helper.py"], requirements(),
            ["scripts/tools/helper.py"], native_minima={})
        self.assertTrue(any(entry["path"] == "scripts/tools/helper.py"
                            for entry in merged["components"]))

    def test_ordinary_go_test_additions_stay_outside_the_minimum(self):
        path = "cmd/baha/trusted_minimum_repro_test.go"
        row = {"id": "candidate.trusted_minimum_repro_test", "path": path,
               "surfaces": [self.FOCUSED_SURFACE]}
        candidate = {"schema": coverage_module.SCHEMA, "release": "v0.4.27",
                     "components": [row], "native_checks": []}
        merged = coverage_module.additive_candidate_coverage(
            catalog(), candidate, [path], requirements(), [path], native_minima={})
        self.assertTrue(any(entry["path"] == path for entry in merged["components"]))

    def test_lazy_default_load_fails_closed_without_a_minima_entry(self):
        # Without an injected mapping the validator loads the trusted file
        # beside it; the repository file declares no entry for this source.
        with self.assertRaisesRegex(
                ValueError,
                "missing trusted native minimum mapping for new production source "
                "cmd/baha/trusted_minimum_repro\\.go"):
            coverage_module.additive_candidate_coverage(
                catalog(), self.candidate([self.FOCUSED_SURFACE]),
                [self.SOURCE], requirements(), [self.SOURCE])

    def test_repository_minima_file_is_valid_trusted_data(self):
        self.assertTrue(coverage_module.native_minima_default_path().is_file())
        # 0428-288 registers the external OTLP resolution source with the two
        # coreless-lifecycle surfaces its fix qualifies on; validate the
        # declared contract instead of an empty mapping.
        minima = coverage_module.load_native_source_minima()
        self.assertIn("internal/application/external_provider_resolution.go", minima)
        self.assertEqual(
            ["source.gate.integration.docker.coreless.lifecycle",
             "source.gate.integration.podman.coreless.lifecycle"],
            minima["internal/application/external_provider_resolution.go"])

    def test_malformed_minima_files_fail_closed(self):
        cases = [
            {"schema": "wrong", "minima": []},
            {"schema": coverage_module.NATIVE_MINIMA_SCHEMA, "minima": {}},
            {"schema": coverage_module.NATIVE_MINIMA_SCHEMA,
             "minima": ["cmd/baha/x.go"]},
            {"schema": coverage_module.NATIVE_MINIMA_SCHEMA,
             "minima": [{"path": "docs/x.md", "surfaces": [self.NATIVE_SURFACE]}]},
            {"schema": coverage_module.NATIVE_MINIMA_SCHEMA,
             "minima": [{"path": "cmd/baha/x_test.go", "surfaces": [self.NATIVE_SURFACE]}]},
            {"schema": coverage_module.NATIVE_MINIMA_SCHEMA,
             "minima": [{"path": "cmd/*/x.go", "surfaces": [self.NATIVE_SURFACE]}]},
            {"schema": coverage_module.NATIVE_MINIMA_SCHEMA,
             "minima": [{"path": "cmd/baha/x.go", "surfaces": ["", self.NATIVE_SURFACE]}]},
            {"schema": coverage_module.NATIVE_MINIMA_SCHEMA,
             "minima": [{"path": "cmd/baha/x.go", "surfaces": [self.NATIVE_SURFACE]},
                        {"path": "cmd/baha/x.go", "surfaces": []}]},
        ]
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            for index, payload in enumerate(cases):
                source = directory / f"minima-{index}.json"
                source.write_text(json.dumps(payload))
                with self.subTest(payload=payload), self.assertRaises(ValueError):
                    coverage_module.load_native_source_minima(source)
            missing = directory / "absent.json"
            with self.assertRaisesRegex(ValueError, "unreadable trusted native source minima"):
                coverage_module.load_native_source_minima(missing)


class TrustedNativeQualificationGroupTests(unittest.TestCase):
    """Card 0428-429: explicit trusted-base native qualification signal.

    The optional ``native_qualification_groups`` signal is verified trusted-
    base policy only: it replaces the PR-head branch-name exception, requests
    its groups for every PR planned against that trusted base, and fails
    closed on any absent, duplicate, malformed or runtime-mismatched member.
    An absent signal requests nothing and leaves existing routing unchanged.
    """

    DOCKER_MEMBER = {"id": "native/docker/data-capabilities", "runtime": "docker"}
    PODMAN_MEMBER = {"id": "native/podman/data-capabilities", "runtime": "podman"}
    SIGNAL = {"id": "compose-service-ids",
              "members": [DOCKER_MEMBER, PODMAN_MEMBER]}

    def qualification_catalog(self, signal=...):
        data = catalog()
        data["native_checks"] += [
            {"id": "native/docker/data-capabilities", "runtime": "docker",
             "covers": ["application.data-capabilities"],
             "source_components": ["runtime.container-identity"],
             "selection_scope": "focused"},
            {"id": "native/podman/data-capabilities", "runtime": "podman",
             "covers": ["application.data-capabilities"],
             "source_components": ["runtime.container-identity"],
             "selection_scope": "focused"},
        ]
        if signal is not ...:
            data[coverage_module.NATIVE_QUALIFICATION_GROUPS_KEY] = signal
        return data

    def test_absent_signal_requests_nothing(self):
        data = catalog()
        self.assertNotIn(coverage_module.NATIVE_QUALIFICATION_GROUPS_KEY, data)
        self.assertEqual([], coverage_module.validate(data, requirements()))
        self.assertEqual([], coverage_module.resolve_native_qualification_groups(data))

    def test_empty_signal_list_requests_nothing(self):
        data = self.qualification_catalog([])
        self.assertEqual([], coverage_module.validate(data, requirements()))
        self.assertEqual([], coverage_module.resolve_native_qualification_groups(data))

    def test_explicit_signal_resolves_both_members_with_their_trusted_runtimes(self):
        data = self.qualification_catalog([self.SIGNAL])
        self.assertEqual([], coverage_module.validate(data, requirements()))
        self.assertEqual([self.DOCKER_MEMBER, self.PODMAN_MEMBER],
                         coverage_module.resolve_native_qualification_groups(data))

    def test_malformed_signals_fail_closed(self):
        docker = self.DOCKER_MEMBER
        podman = self.PODMAN_MEMBER
        cases = [
            ("non-array signal", "not-a-list", "must be an array"),
            ("group not an object", ["compose-service-ids"], "must be an object"),
            ("invalid group id",
             [{"id": "Compose Service IDs", "members": [docker, podman]}],
             "has invalid id"),
            ("duplicate group id",
             [self.SIGNAL, dict(self.SIGNAL, id="compose-service-ids")],
             "duplicate native qualification group"),
            ("members not an array",
             [{"id": "compose-service-ids", "members": docker}],
             "members must be a non-empty array"),
            ("members empty",
             [{"id": "compose-service-ids", "members": []}],
             "members must be a non-empty array"),
            ("member not an object",
             [{"id": "compose-service-ids",
               "members": ["native/docker/data-capabilities", podman]}],
             "must be an object"),
            ("member id invalid",
             [{"id": "compose-service-ids", "members": [{"id": "", "runtime": "docker"}]}],
             "has invalid id"),
            ("duplicate member id",
             [{"id": "compose-service-ids", "members": [docker, dict(docker)]}],
             "duplicate native qualification member"),
        ]
        for label, signal, needle in cases:
            data = self.qualification_catalog(signal)
            with self.subTest(label):
                problems = [error for error in coverage_module.validate(data, requirements())
                            if needle in error]
                self.assertTrue(problems, needle)
                with self.assertRaises(ValueError) as raised:
                    coverage_module.resolve_native_qualification_groups(data)
                self.assertIn(needle, str(raised.exception))

    def test_unknown_member_gate_fails_closed(self):
        data = self.qualification_catalog(
            [{"id": "compose-service-ids",
              "members": [self.DOCKER_MEMBER, self.PODMAN_MEMBER]}])
        data["native_checks"] = [
            row for row in data["native_checks"]
            if row["id"] != "native/podman/data-capabilities"]
        errors = coverage_module.validate(data, requirements())
        self.assertTrue(any("unknown native check" in error for error in errors), errors)
        with self.assertRaisesRegex(ValueError, "unknown native check"):
            coverage_module.resolve_native_qualification_groups(data)

    def test_runtime_mismatch_fails_closed(self):
        # Declared runtime differs from the trusted definition, and an
        # unsupported runtime value, both fail closed.
        mismatched = {"id": "compose-service-ids", "members": [
            self.DOCKER_MEMBER, {"id": "native/podman/data-capabilities",
                                 "runtime": "docker"}]}
        data = self.qualification_catalog([mismatched])
        errors = coverage_module.validate(data, requirements())
        self.assertTrue(any("does not match its trusted definition" in error
                            for error in errors), errors)
        with self.assertRaisesRegex(ValueError, "does not match its trusted definition"):
            coverage_module.resolve_native_qualification_groups(data)
        unsupported = {"id": "compose-service-ids", "members": [
            {"id": "native/docker/data-capabilities", "runtime": "kubernetes"}]}
        data = self.qualification_catalog([unsupported])
        self.assertTrue(any("does not match its trusted definition" in error
                            for error in coverage_module.validate(data, requirements())))
        with self.assertRaises(ValueError):
            coverage_module.resolve_native_qualification_groups(data)

    def test_release_only_member_cannot_be_required_for_pr_qualification(self):
        data = self.qualification_catalog([self.SIGNAL])
        for row in data["native_checks"]:
            if row["id"] == "native/podman/data-capabilities":
                row["selection_scope"] = "release-only"
        errors = coverage_module.validate(data, requirements())
        self.assertTrue(any("release-only" in error for error in errors), errors)
        with self.assertRaisesRegex(ValueError, "release-only"):
            coverage_module.resolve_native_qualification_groups(data)

    def test_duplicate_trusted_definition_fails_closed(self):
        data = self.qualification_catalog([self.SIGNAL])
        duplicate = next(row for row in data["native_checks"]
                         if row["id"] == "native/docker/data-capabilities")
        data["native_checks"].append(dict(duplicate))
        errors = coverage_module.validate(data, requirements())
        self.assertTrue(any("duplicate trusted native definitions" in error
                            for error in errors), errors)
        with self.assertRaisesRegex(ValueError, "duplicate trusted native definitions"):
            coverage_module.resolve_native_qualification_groups(data)



class TrustedNativeFamilyTests(unittest.TestCase):
    def test_application_candidate_lifecycle_family_binds_both_engines_and_recovery(self):
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        paths = ["cmd/baha/app_update.go", "cmd/baha/app_doctor_repair.go"]
        lookalikes = ["cmd/baha/app_update_unsafe.go", "cmd/baha/app_new.go",
                      "cmd/baha/mcp_tools.go", "cmd/baha/app_doctor_repair_test.go"]
        coverage, admitted = coverage_module.inherit_native_source_families(paths + lookalikes, trusted)
        self.assertEqual(set(paths), admitted)
        expected = sorted(f"{kind}/{engine}/{gate}" for engine in ("docker", "podman")
                          for kind, gate in (("atomic", "lifecycle"), ("atomic", "backup-restore"),
                                             ("atomic", "data-capabilities"), ("integration", "coreless-lifecycle")))
        native = sorted(f"native/{engine}/{gate}" for engine in ("docker", "podman")
                        for gate in ("coreless-lifecycle", "data-capabilities"))
        for path in paths:
            self.assertEqual((expected, []), coverage_module.resolve_covered_gates([path], coverage))
            self.assertEqual(native, coverage_module.resolve_native_checks([path], coverage))
        for gate in ("atomic/podman/backup-restore", "native/podman/coreless-lifecycle"):
            broken = copy.deepcopy(trusted)
            section = "native_checks" if gate.startswith("native/") else "gates"
            broken[section] = [row for row in broken[section] if row["id"] != gate]
            with self.assertRaises(ValueError):
                coverage_module.inherit_native_source_families(paths, broken)

    def test_new_backup_source_inherits_both_runtimes_without_catalog_changes(self):
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        backup = "internal/application/postgres_backup_recover.go"
        existing = "internal/application/backup_metadata.go"
        unrelated = "internal/application/unclassified.go"
        result, admitted = coverage_module.inherit_native_source_families(
            [backup, existing, unrelated], trusted)
        self.assertEqual({backup}, admitted)
        self.assertEqual(["native/docker/data-capabilities", "native/podman/data-capabilities"],
                         coverage_module.resolve_native_checks([backup], result))
        self.assertEqual(([DOCKER, PODMAN], [unrelated]),
                         coverage_module.resolve_covered_gates([backup, unrelated], result))
        self.assertEqual(coverage_module.resolve_covered_gates([existing], trusted),
                         coverage_module.resolve_covered_gates([existing], result))
        self.assertNotIn(backup, {row["path"] for row in trusted["components"]})
        # A family cannot resolve if one of its trusted runtime checks is absent.
        broken = {**trusted, "native_checks": [
            row for row in trusted["native_checks"]
            if row["id"] != "native/podman/data-capabilities"]}
        with self.assertRaisesRegex(ValueError, "missing a required check"):
            coverage_module.inherit_native_source_families([backup], broken)

    def test_remote_workstation_family_requires_both_engines_and_keeps_unknown_paths_unowned(self):
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        paths = ["cmd/baha/remote_offboard.go",
                 "internal/controlplaneruntime/workstation_auth.go",
                 "cmd/baha/remote_offboard_linux.go"]
        unrelated = ["cmd/baha/unclassified_sensitive.go",
                     "internal/controlplaneruntime/new_auth.go",
                     "cmd/baha/remote_offboard_unreviewed.go",
                     "cmd/baha/remote_offboard_test.go"]
        result, admitted = coverage_module.inherit_native_source_families(paths + unrelated, trusted)
        self.assertEqual(set(paths), admitted)
        expected = ["native/docker/onboarding", "native/podman/workstation-onboarding"]
        for path in paths:
            self.assertEqual(expected, coverage_module.resolve_native_checks([path], result))
        for path in unrelated:
            self.assertEqual((), coverage_module.trusted_native_family(path))
            self.assertNotIn(path, admitted)
        self.assertFalse(set(paths) & {row["path"] for row in trusted["components"]})
        for check in expected:
            broken = {**trusted, "native_checks": [
                row for row in trusted["native_checks"] if row["id"] != check]}
            with self.assertRaisesRegex(ValueError, "missing a required check"):
                coverage_module.inherit_native_source_families(paths, broken)


    def test_workstation_candidate_cannot_remove_trusted_native_routes(self):
        import copy
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "cmd/baha/remote_offboard.go"
        inherited, admitted = coverage_module.inherit_native_source_families([path], trusted)
        self.assertEqual({path}, admitted)
        candidate = copy.deepcopy(trusted)
        owner = next(row for row in inherited["components"] if row["path"] == path)
        candidate["components"].append({**owner, "surfaces": [], "runtime_specific": False})
        merged = coverage_module.additive_candidate_coverage(
            inherited, candidate, [], json.loads((ROOT / "release-requirements.json").read_text()), [path])
        self.assertEqual(["native/docker/onboarding", "native/podman/workstation-onboarding"],
                         coverage_module.resolve_native_checks([path], merged))

    def test_atomic_rotation_family_inherits_both_control_plane_recovery_gates(self):
        """Test that atomic credential-rotation files inherit both control-plane-recovery gates.
        
        Only the exact credential_rotation.go file and its specifically reviewed
        platform splits (linux/darwin/windows) should match. No pki, no replication,
        no arbitrary suffixes, no test files.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        # Test files that should match the atomic credential-rotation family
        matching_paths = [
            "cmd/baha/runtime_credential_rotation.go",
            "cmd/baha/runtime_credential_rotation_linux.go",
            "cmd/baha/runtime_credential_rotation_darwin.go",
            "cmd/baha/runtime_credential_rotation_windows.go",
        ]
        # Test files that should NOT match (unrelated sources or too-broad patterns)
        unrelated_paths = [
            "cmd/baha/runtime_pki_rotation.go",  # pki not allowed
            "cmd/baha/runtime_replication_rotation.go",  # replication not allowed
            "cmd/baha/runtime_credential_rotation_test.go",  # test files not allowed
            "cmd/baha/runtime_credential_rotation_extra.go",  # arbitrary suffix not allowed
            "cmd/baha/runtime_lifecycle.go",
            "cmd/baha/runtime_start.go",
            "cmd/baha/machine_http_dev_credentials.go",
            "cmd/baha/unrelated_rotation.go",
        ]
        
        # Verify trusted_native_family matches correctly
        for path in matching_paths:
            family = coverage_module.trusted_native_family(path)
            self.assertEqual(
                ("atomic/docker/control-plane-recovery", "atomic/podman/control-plane-recovery"),
                family,
                f"Expected control-plane-recovery family for {path}, got {family}"
            )
        
        for path in unrelated_paths:
            family = coverage_module.trusted_native_family(path)
            self.assertEqual((), family, f"Expected no family for {path}, got {family}")
        
        # Test inherit_native_source_families with matching paths
        result, admitted = coverage_module.inherit_native_source_families(matching_paths, trusted)
        self.assertEqual(set(matching_paths), admitted)
        
        # Verify that the inherited components have the correct surfaces
        for path in matching_paths:
            component = next((row for row in result["components"] if row["path"] == path), None)
            self.assertIsNotNone(component, f"Component not found for {path}")
            self.assertTrue(component["runtime_specific"], f"Component should be runtime_specific for {path}")
            # Should have surfaces from both atomic gates
            surfaces = component["surfaces"]
            self.assertIn("source.gate.atomic.docker.control.plane.recovery", surfaces)
            self.assertIn("source.gate.atomic.podman.control.plane.recovery", surfaces)
        
        # Verify that unrelated paths are not admitted
        result2, admitted2 = coverage_module.inherit_native_source_families(unrelated_paths, trusted)
        self.assertEqual(set(), admitted2)

    def test_http_gateway_family_inherits_all_four_reviewed_pairs(self):
        """Card 0429-069: the reviewed HTTP gateway seam binds all four pairs.

        Only the exact http_gateway.go file and its specifically reviewed
        platform splits (linux/darwin/windows) match; no arbitrary suffixes and
        no test files. The family binds every reviewed pair: the atomic
        data-capabilities, observability and loki-runtime gates for both
        engines plus both native data-capabilities checks.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        # Test files that should match the HTTP gateway family
        matching_paths = [
            "internal/serviceaccess/http_gateway.go",
            "internal/serviceaccess/http_gateway_linux.go",
            "internal/serviceaccess/http_gateway_darwin.go",
            "internal/serviceaccess/http_gateway_windows.go",
        ]
        # Test files that should NOT match (unrelated sources or too-broad patterns)
        unrelated_paths = [
            "internal/serviceaccess/http_gateway_test.go",  # test files not allowed
            "internal/serviceaccess/http_gateway_extra.go",  # arbitrary suffix not allowed
            "internal/serviceaccess/other_service.go",
            "internal/devgateway/gateway.go",
            "cmd/baha/machine_http_dev_credentials.go",
        ]
        expected_family = (
            "atomic/docker/data-capabilities", "atomic/podman/data-capabilities",
            "atomic/docker/observability", "atomic/podman/observability",
            "atomic/docker/loki-runtime", "atomic/podman/loki-runtime",
            "native/docker/data-capabilities", "native/podman/data-capabilities",
        )
        expected_gates = [
            "atomic/docker/data-capabilities", "atomic/docker/loki-runtime",
            "atomic/docker/observability", "atomic/podman/data-capabilities",
            "atomic/podman/loki-runtime", "atomic/podman/observability",
        ]
        expected_native = ["native/docker/data-capabilities", "native/podman/data-capabilities"]
        expected_surfaces = {
            "source.gate.atomic.docker.data.capabilities",
            "source.gate.atomic.podman.data.capabilities",
            "source.gate.atomic.docker.observability",
            "source.gate.atomic.podman.observability",
            "gate.loki-runtime",
        }
        for path in matching_paths:
            family = coverage_module.trusted_native_family(path)
            self.assertEqual(
                expected_family,
                family,
                f"Expected HTTP gateway family for {path}, got {family}"
            )

        for path in unrelated_paths:
            family = coverage_module.trusted_native_family(path)
            self.assertEqual((), family, f"Expected no family for {path}, got {family}")

        # Test inherit_native_source_families with matching paths
        result, admitted = coverage_module.inherit_native_source_families(matching_paths, trusted)
        self.assertEqual(set(matching_paths), admitted)

        # Verify that the inherited components carry exactly the explicit, narrow
        # Gate->Surface map of the family: data-capabilities, observability and
        # the shared gate.loki-runtime surface (never a blind source.gate.*
        # prefix of unrelated catalog content).
        component_id = "source.inherited.internal.serviceaccess.http_gateway"
        for path in matching_paths:
            component = next((row for row in result["components"] if row["path"] == path), None)
            self.assertIsNotNone(component, f"Component not found for {path}")
            self.assertTrue(component["runtime_specific"], f"Component should be runtime_specific for {path}")
            self.assertEqual(expected_surfaces, set(component["surfaces"]),
                             f"Wrong inherited surfaces for {path}")
            self.assertEqual(expected_gates, coverage_module.resolve_covered_gates([path], result)[0],
                             f"Wrong atomic gate resolution for {path}")
            self.assertEqual(expected_native, coverage_module.resolve_native_checks([path], result),
                             f"Wrong native resolution for {path}")
        # Both native data-capabilities checks must claim the inherited component.
        for check_id in expected_native:
            row = next(row for row in result["native_checks"] if row["id"] == check_id)
            self.assertIn(component_id, row["source_components"],
                          f"{check_id} must claim the inherited HTTP gateway component")

        # Test unrelated paths are not admitted
        result2, admitted2 = coverage_module.inherit_native_source_families(unrelated_paths, trusted)
        self.assertEqual(set(), admitted2)

    def test_adversarial_credential_rotation_spoof_rejected(self):
        """Adversarial test: reject path spoof, unsupported suffix, and test-to-production spoof.
        
        Per card 0429-069 scope: reject candidate arbitrary mapping/minima, path spoof,
        unsupported suffix, unknown/ambiguous path, missing/wrong/duplicate base route
        or surface, deleted/absent source, stale/mismatched trusted artifact and
        one-engine downgrade.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        
        # Path spoof attempts: files that look like credential_rotation but aren't exact matches
        spoof_paths = [
            "cmd/baha/runtime_credential_rotation_backup.go",  # unsupported suffix
            "cmd/baha/runtime_credential_rotation_v2.go",  # unsupported suffix
            "cmd/baha/runtime_credential_rotation_test.go",  # test file spoof
            "cmd/baha/runtime_credentials_rotation.go",  # plural spoof
            "cmd/baha/runtime_credential_rotate.go",  # verb form spoof
            "cmd/baha/runtime_credential_rotation.go.bak",  # backup file spoof
        ]
        
        for path in spoof_paths:
            family = coverage_module.trusted_native_family(path)
            self.assertEqual((), family, f"Spoof path {path} should not match family, got {family}")
        
        # Verify spoof paths are not admitted
        result, admitted = coverage_module.inherit_native_source_families(spoof_paths, trusted)
        self.assertEqual(set(), admitted, "Spoof paths should not be admitted")
        
        # Verify no new components were added for spoof paths
        self.assertEqual(len(trusted["components"]), len(result["components"]),
                        "No new components should be added for spoof paths")

    def test_adversarial_http_gateway_spoof_rejected(self):
        """Adversarial test: reject HTTP gateway path spoof and unsupported suffix.
        
        Per card 0429-069 scope: reject candidate arbitrary mapping/minima, path spoof,
        unsupported suffix, unknown/ambiguous path.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        
        # Path spoof attempts for HTTP gateway
        spoof_paths = [
            "internal/serviceaccess/http_gateway_backup.go",  # unsupported suffix
            "internal/serviceaccess/http_gateway_v2.go",  # unsupported suffix
            "internal/serviceaccess/http_gateway_test.go",  # test file spoof
            "internal/serviceaccess/http_gateways.go",  # plural spoof
            "internal/serviceaccess/httpgateway.go",  # no underscore spoof
            "internal/serviceaccess/http_gateway.go.bak",  # backup file spoof
        ]
        
        for path in spoof_paths:
            family = coverage_module.trusted_native_family(path)
            self.assertEqual((), family, f"Spoof path {path} should not match family, got {family}")
        
        # Verify spoof paths are not admitted
        result, admitted = coverage_module.inherit_native_source_families(spoof_paths, trusted)
        self.assertEqual(set(), admitted, "Spoof paths should not be admitted")

    def test_family_inheritance_rejects_duplicate_trusted_definitions(self):
        """Card 0429-069 negative: duplicate gate or native definitions fail closed.

        A family ID that resolves to more than one trusted definition (a stale
        duplicate row) must not silently pick one; inheritance aborts.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "internal/serviceaccess/http_gateway.go"
        for duplicate_id, array in (("atomic/podman/loki-runtime", "gates"),
                                    ("native/podman/data-capabilities", "native_checks")):
            broken = copy.deepcopy(trusted)
            row = next(row for row in broken[array] if row["id"] == duplicate_id)
            broken[array].append(dict(row))
            with self.assertRaisesRegex(ValueError, "duplicate trusted definitions"):
                coverage_module.inherit_native_source_families([path], broken)

    def test_family_inheritance_rejects_wrong_runtime_and_scope(self):
        """Card 0429-069 negative: wrong runtime and release-only scope fail closed."""
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "internal/serviceaccess/http_gateway.go"
        # Wrong runtime: the docker observability gate claims the podman runtime.
        broken = copy.deepcopy(trusted)
        row = next(row for row in broken["gates"] if row["id"] == "atomic/docker/observability")
        row["runtime"] = "podman"
        with self.assertRaisesRegex(ValueError, "wrong runtime"):
            coverage_module.inherit_native_source_families([path], broken)
        # Non-focused scope: a release-only family gate cannot back inheritance.
        broken = copy.deepcopy(trusted)
        row = next(row for row in broken["gates"] if row["id"] == "atomic/podman/loki-runtime")
        row["selection_scope"] = "release-only"
        with self.assertRaisesRegex(ValueError, "focused scope"):
            coverage_module.inherit_native_source_families([path], broken)
        # Missing family check: dropping one native data-capabilities check.
        broken = copy.deepcopy(trusted)
        broken["native_checks"] = [row for row in broken["native_checks"]
                                   if row["id"] != "native/podman/data-capabilities"]
        with self.assertRaisesRegex(ValueError, "missing a required check"):
            coverage_module.inherit_native_source_families([path], broken)

    def test_family_inheritance_rejects_drifted_protected_surfaces(self):
        """Card 0429-069 negative: a stale catalog whose covers drift fails closed.

        This is the stale-catalog guard: if a family gate no longer covers its
        protected surface (including the shared gate.loki-runtime surface of
        the loki-runtime gates, which a blind source.gate.* filter would drop),
        inheritance must abort instead of emitting a partial route.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "internal/serviceaccess/http_gateway.go"
        cases = (
            ("gates", "atomic/docker/observability", "source.gate.atomic.docker.observability"),
            ("gates", "atomic/podman/loki-runtime", "gate.loki-runtime"),
        )
        for array, check_id, surface in cases:
            broken = copy.deepcopy(trusted)
            row = next(row for row in broken[array] if row["id"] == check_id)
            row["covers"] = [item for item in row["covers"] if item != surface]
            with self.assertRaisesRegex(ValueError, "drifted covers"):
                coverage_module.inherit_native_source_families([path], broken)
        # A native check whose covers drift onto the wrong engine surface also
        # fails closed with the drifted-covers guard.
        broken = copy.deepcopy(trusted)
        row = next(row for row in broken["native_checks"] if row["id"] == "native/podman/data-capabilities")
        row["covers"] = ["source.gate.atomic.docker.data.capabilities"]
        with self.assertRaisesRegex(ValueError, "drifted covers"):
            coverage_module.inherit_native_source_families([path], broken)

    def test_family_resolution_mismatch_fails_closed(self):
        """Card 0429-069 negative: a divergent resolved route fails closed.

        An extra catalog owner that also claims a family surface makes the
        resolved route set diverge from the exact expected family IDs; the
        inheritance verification against the policy constants must reject it.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "internal/serviceaccess/http_gateway.go"
        broken = copy.deepcopy(trusted)
        row = next(row for row in broken["gates"] if row["id"] == "ha/docker/observability")
        row["covers"] = list(row["covers"]) + ["source.gate.atomic.docker.observability"]
        with self.assertRaisesRegex(ValueError, "resolution mismatch"):
            coverage_module.inherit_native_source_families([path], broken)

    def test_candidate_cannot_shrink_or_replace_inherited_family_routes(self):
        """Card 0429-069: a candidate bootstrap row can only merge additively.

        The actual #2247 candidate bootstrap row for the HTTP gateway seam is
        narrower than the reviewed family (data-capabilities only). Merging it
        must not shrink the inherited surfaces or the exact family routes.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        path = "internal/serviceaccess/http_gateway.go"
        inherited, admitted = coverage_module.inherit_native_source_families([path], trusted)
        self.assertEqual({path}, admitted)
        candidate = copy.deepcopy(trusted)
        candidate["components"].append({
            "id": "candidate.http.gateway",
            "path": path,
            "surfaces": ["source.gate.atomic.docker.data.capabilities"],
            "runtime_specific": True,
        })
        merged = coverage_module.additive_candidate_coverage(
            inherited, candidate, [], requirements, [path])
        component = next(row for row in merged["components"] if row["path"] == path)
        self.assertEqual({
            "source.gate.atomic.docker.data.capabilities",
            "source.gate.atomic.podman.data.capabilities",
            "source.gate.atomic.docker.observability",
            "source.gate.atomic.podman.observability",
            "gate.loki-runtime",
        }, set(component["surfaces"]))
        self.assertEqual([
            "atomic/docker/data-capabilities", "atomic/docker/loki-runtime",
            "atomic/docker/observability", "atomic/podman/data-capabilities",
            "atomic/podman/loki-runtime", "atomic/podman/observability",
        ], coverage_module.resolve_covered_gates([path], merged)[0])
        self.assertEqual(["native/docker/data-capabilities", "native/podman/data-capabilities"],
                         coverage_module.resolve_native_checks([path], merged))

    def test_candidate_cannot_inject_minima_for_inherited_family_source(self):
        """Card 0429-069 negative: minima cannot be injected for an inherited source.

        An inherited family source is already trusted policy; an approved
        minimum for it without a newly registered production mapping fails
        closed instead of silently registering a new candidate source.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        path = "internal/serviceaccess/http_gateway.go"
        inherited, _ = coverage_module.inherit_native_source_families([path], trusted)
        candidate = {"schema": trusted["schema"], "release": trusted["release"],
                     "components": [], "native_checks": []}
        with self.assertRaisesRegex(
                ValueError, "approved minimum has no newly registered production mapping"):
            coverage_module.additive_candidate_coverage(
                inherited, candidate, [], requirements, [path],
                approved_native_additions={path: [
                    "source.gate.atomic.docker.data.capabilities"]})

    def test_spoofed_family_lookalike_requires_trusted_minima(self):
        """Card 0429-069 negative: a family look-alike never inherits and needs minima.

        A production path that only looks like a reviewed family member stays
        outside the family; registering it as a candidate source without a
        trusted minima entry fails closed.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        path = "cmd/baha/runtime_credential_rotation_backup.go"
        self.assertEqual((), coverage_module.trusted_native_family(path))
        candidate = {"schema": trusted["schema"], "release": trusted["release"],
                     "components": [{
                         "id": "candidate.spoof",
                         "path": path,
                         "surfaces": ["source.gate.atomic.docker.control.plane.recovery",
                                      "source.gate.atomic.podman.control.plane.recovery"],
                         "runtime_specific": True}],
                     "native_checks": []}
        with self.assertRaisesRegex(ValueError, "missing trusted native minimum mapping"):
            coverage_module.additive_candidate_coverage(
                trusted, candidate, [path], requirements, [path])

    def test_pr_2237_credential_rotation_exact_replay(self):
        """Card 0429-069: exact #2237 (card 0429-056) source inventory replay.

        Replays the exact changed inventory of PR #2237 through the corrected
        policy: the credential-rotation source inherits exactly both atomic
        control-plane-recovery gates; its candidate bootstrap row merges
        additively without changing the family routes.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        paths = ["cmd/baha/runtime_credential_rotation.go",
                 "cmd/baha/runtime_openbao_readiness_test.go",
                 "scripts/pr-gate-coverage.json"]
        result, admitted = coverage_module.inherit_native_source_families(paths, trusted)
        self.assertEqual({"cmd/baha/runtime_credential_rotation.go"}, admitted)
        expected_gates = ["atomic/docker/control-plane-recovery",
                          "atomic/podman/control-plane-recovery"]
        self.assertEqual(expected_gates,
                         coverage_module.resolve_covered_gates(
                             ["cmd/baha/runtime_credential_rotation.go"], result)[0])
        self.assertEqual([], coverage_module.resolve_native_checks(
            ["cmd/baha/runtime_credential_rotation.go"], result))
        # The actual #2237 candidate bootstrap row (same two surfaces) merges
        # additively; the family route stays exact.
        candidate = {"schema": trusted["schema"], "release": trusted["release"],
                     "components": [{
                         "id": "source.cmd.baha.runtime_credential_rotation.go",
                         "path": "cmd/baha/runtime_credential_rotation.go",
                         "surfaces": ["source.gate.atomic.docker.control.plane.recovery",
                                      "source.gate.atomic.podman.control.plane.recovery"],
                         "runtime_specific": True}],
                     "native_checks": []}
        merged = coverage_module.additive_candidate_coverage(
            result, candidate, [], requirements, paths)
        self.assertEqual(expected_gates,
                         coverage_module.resolve_covered_gates(
                             ["cmd/baha/runtime_credential_rotation.go"], merged)[0])

    def test_pr_2247_http_gateway_exact_replay(self):
        """Card 0429-069: exact #2247 (card 0429-066) source inventory replay.

        Replays the exact changed inventory of PR #2247 through the corrected
        policy: the HTTP gateway source inherits all four reviewed pairs; its
        narrower candidate bootstrap row merges additively without shrinking
        the family routes.
        """
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        paths = ["internal/serviceaccess/http_gateway.go",
                 "internal/serviceaccess/http_gateway_test.go",
                 "scripts/pr-gate-coverage.json",
                 "scripts/pr-native-source-minima.json"]
        result, admitted = coverage_module.inherit_native_source_families(paths, trusted)
        self.assertEqual({"internal/serviceaccess/http_gateway.go"}, admitted)
        expected_gates = [
            "atomic/docker/data-capabilities", "atomic/docker/loki-runtime",
            "atomic/docker/observability", "atomic/podman/data-capabilities",
            "atomic/podman/loki-runtime", "atomic/podman/observability",
        ]
        self.assertEqual(expected_gates,
                         coverage_module.resolve_covered_gates(
                             ["internal/serviceaccess/http_gateway.go"], result)[0])
        self.assertEqual(["native/docker/data-capabilities", "native/podman/data-capabilities"],
                         coverage_module.resolve_native_checks(
                             ["internal/serviceaccess/http_gateway.go"], result))
        # The actual #2247 candidate bootstrap row (data-capabilities only)
        # merges additively; the full family route survives.
        candidate = {"schema": trusted["schema"], "release": trusted["release"],
                     "components": [{
                         "id": "source.internal_serviceaccess_http_gateway_go",
                         "path": "internal/serviceaccess/http_gateway.go",
                         "surfaces": ["source.gate.atomic.docker.data.capabilities"],
                         "runtime_specific": True}],
                     "native_checks": []}
        merged = coverage_module.additive_candidate_coverage(
            result, candidate, [], requirements, paths)
        self.assertEqual(expected_gates,
                         coverage_module.resolve_covered_gates(
                             ["internal/serviceaccess/http_gateway.go"], merged)[0])
        self.assertEqual(["native/docker/data-capabilities", "native/podman/data-capabilities"],
                         coverage_module.resolve_native_checks(
                             ["internal/serviceaccess/http_gateway.go"], merged))


    def test_compose_resource_inventory_family_exact_and_future_splits(self):
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        paths = ["internal/runtime/compose_resources.go", "internal/runtime/compose_resources_inventory.go",
                 "internal/runtime/compose_resources_networks_linux.go"]
        gates = sorted(f"atomic/{engine}/{gate}" for engine in ("docker", "podman")
                       for gate in ("lifecycle", "connectivity", "data-capabilities"))
        native = ["native/docker/data-capabilities", "native/podman/data-capabilities"]
        inherited, admitted = coverage_module.inherit_native_source_families(paths, trusted)
        self.assertEqual(set(paths), admitted)
        for path in paths:
            self.assertEqual((gates, []), coverage_module.resolve_covered_gates([path], inherited))
            self.assertEqual(native, coverage_module.resolve_native_checks([path], inherited))
        rejected = ["internal/runtime/compose_resources_test.go", "internal/runtime/compose_resources_inventory_native_test.go",
                    "internal/runtime/compose_resources_backup.go", "internal/runtime/compose_resources_inventory_bypass.go",
                    "internal/runtime/compose_resources.go.bak", "internal/runtime/compose_files.go"]
        self.assertTrue(all(not coverage_module.trusted_native_family(path) for path in rejected))
        self.assertEqual(set(), coverage_module.inherit_native_source_families(rejected, trusted)[1])
        candidate = {"schema": trusted["schema"], "release": trusted["release"],
                     "components": [{"id": "candidate.compose.inventory", "path": paths[1],
                                     "surfaces": ["source.gate.atomic.docker.data.capabilities"], "runtime_specific": False}],
                     "native_checks": []}
        merged = coverage_module.additive_candidate_coverage(inherited, candidate, [], requirements, paths)
        self.assertEqual((gates, []), coverage_module.resolve_covered_gates(paths, merged))
        self.assertEqual(native, coverage_module.resolve_native_checks(paths, merged))
        with self.assertRaisesRegex(ValueError, "approved minimum has no newly registered production mapping"):
            coverage_module.additive_candidate_coverage(inherited, candidate, [], requirements, paths,
                approved_native_additions={paths[1]: ["source.gate.atomic.docker.data.capabilities"]})

    def test_compose_resource_inventory_family_protected_connectivity_drift(self):
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        path = "internal/runtime/compose_resources_inventory.go"
        for change in ("missing", "duplicate", "surface", "runtime", "scope"):
            broken = copy.deepcopy(trusted)
            row = next(r for r in broken["gates"] if r["id"] == "atomic/podman/connectivity")
            if change == "missing": broken["gates"].remove(row)
            elif change == "duplicate": broken["gates"].append(dict(row))
            elif change == "surface": row["covers"].remove("source.gate.atomic.podman.connectivity")
            elif change == "runtime": row["runtime"] = "docker"
            elif change == "scope": row["selection_scope"] = "release-only"
            with self.assertRaises(ValueError):
                coverage_module.inherit_native_source_families([path], broken)

    def test_native_backend_and_otlp_family_prototype(self):
        trusted = json.loads((ROOT / "pr-gate-coverage.json").read_text())
        requirements = json.loads((ROOT / "release-requirements.json").read_text())
        valkey = ["internal/application/"+x+".go" for x in ("backend_tls","runtime_backend_probe","provider_pki_rotation_runtime","runtime_lifecycle","valkey_ha","valkey_credential_rotation","valkey_credential_rotation_helpers","valkey_credential_rotation_runtime")]
        otlp = ["internal/telemetry/"+x+".go" for x in ("otlp","otlp_identity","realization","runtime_retirement")]
        inherited, admitted = coverage_module.inherit_native_source_families(valkey+otlp, trusted)
        self.assertEqual(set(valkey+otlp), admitted)
        families = [
            (valkey[4:], ("data-capabilities", "lifecycle", "durable-key-value"), False, True),
            ([valkey[0], valkey[2]], ("data-capabilities", "observability", "policy",
                                    "control-plane-recovery", "durable-key-value", "rabbitmq-runtime", "mongodb-runtime"), False, True),
            ([valkey[1]], ("data-capabilities", "observability", "policy",
                          "control-plane-recovery", "durable-key-value"), False, True),
            ([valkey[3]], ("data-capabilities", "lifecycle", "connectivity", "observability", "policy",
                          "durable-key-value", "rabbitmq-runtime", "mongodb-runtime"), True, True),
            (otlp, ("observability", "tempo-runtime"), True, False),
        ]
        for paths, names, coreless, data in families:
            expected_gates = {f"atomic/{e}/{g}" for e in ("docker", "podman") for g in names}
            expected_native = {f"native/{e}/data-capabilities" for e in ("docker", "podman")} if data else set()
            if coreless:
                expected_gates.update(f"integration/{e}/coreless-lifecycle" for e in ("docker", "podman"))
                expected_native.update(f"native/{e}/coreless-lifecycle" for e in ("docker", "podman"))
            for path in paths:
                self.assertEqual((sorted(expected_gates), []), coverage_module.resolve_covered_gates([path], inherited))
                self.assertEqual(sorted(expected_native), coverage_module.resolve_native_checks([path], inherited))
        unknown=["internal/application/valkey_credential_rotation_bypass.go","internal/application/backend_tls_test.go","internal/application/other_tls.go","internal/telemetry/otlp_identity_test.go","internal/telemetry/otlp_identity_untrusted.go","internal/telemetry/unknown.go","internal/authority/otlp.go"]
        self.assertEqual(set(),coverage_module.inherit_native_source_families(unknown,trusted)[1])
        candidate={"schema":trusted["schema"],"release":trusted["release"],"components":[{"id":"candidate.bad","path":valkey[0],"surfaces":["source.gate.atomic.docker.data.capabilities"],"runtime_specific":False}],"native_checks":[]}
        merged=coverage_module.additive_candidate_coverage(inherited,candidate,[],requirements,valkey+otlp)
        self.assertEqual(coverage_module.resolve_covered_gates(valkey,inherited),coverage_module.resolve_covered_gates(valkey,merged))
        with self.assertRaises(ValueError):
            coverage_module.additive_candidate_coverage(inherited,candidate,[],requirements,valkey+otlp,approved_native_additions={valkey[0]:["source.gate.atomic.docker.data.capabilities"]})
        import copy
        for paths, gate, surface, group in (
                (valkey[4:], "atomic/podman/durable-key-value", "gate.durable-key-value", "gates"),
                (valkey[:1], "atomic/docker/rabbitmq-runtime", "gate.rabbitmq-runtime", "gates"),
                (valkey[:1], "atomic/podman/mongodb-runtime", "gate.mongodb-runtime", "gates"),
                (otlp, "atomic/podman/tempo-runtime", "gate.tempo-runtime", "gates"),
                (otlp, "integration/docker/coreless-lifecycle", "source.gate.integration.docker.coreless.lifecycle", "gates"),
                (otlp, "native/podman/coreless-lifecycle", "source.gate.integration.podman.coreless.lifecycle", "native_checks")):
            for problem in ("duplicate", "missing", "runtime", "surface", "scope"):
                with self.subTest(gate=gate, problem=problem):
                    broken = copy.deepcopy(trusted)
                    row = next(r for r in broken[group] if r["id"] == gate)
                    if problem == "duplicate": broken[group].append(copy.deepcopy(row))
                    elif problem == "missing": broken[group].remove(row)
                    elif problem == "runtime": row["runtime"] = "podman" if row["runtime"] == "docker" else "docker"
                    elif problem == "surface": row["covers"].remove(surface)
                    else: row["selection_scope"] = "release-only"
                    with self.assertRaises(ValueError):
                        coverage_module.inherit_native_source_families(paths, broken)



if __name__ == "__main__":
    unittest.main()
