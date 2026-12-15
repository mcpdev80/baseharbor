"""Regression coverage for exact Pre-Release native profile selection."""
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest import mock

import yaml


MODULE_PATH = Path(__file__).with_name("pre-release-test-scope.py")
SPEC = importlib.util.spec_from_file_location("pre_release_test_scope", MODULE_PATH)
SCOPE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(SCOPE)


RELEASE_IMPACT = json.loads(
    (MODULE_PATH.parents[1] / "scripts/pre-release-runtime-impact.json").read_text()
)
HA_INPUTS = RELEASE_IMPACT["ha_observability_inputs"]


class ProfileSelectionTests(unittest.TestCase):
    def test_v0428_qualification_executes_native_profiles_on_both_runtimes(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "outputs"
            args = ["pre-release-test-scope.py", "--qualification", "true", "--tag", "v0.4.28",
                    "--repo", "owner/project", "--run-id", "42", "--output", str(output),
                    "--only-gates", "integration/docker/core-bootstrap,integration/podman/core-bootstrap",
                    "--changed-paths", '["cmd/baha/core_installation.go"]',
                    "--ha-docker", "[]", "--ha-podman", "[]"]
            with mock.patch("sys.argv", args), mock.patch.dict("os.environ", {"GH_TOKEN": "fixture"}), \
                    mock.patch.object(SCOPE, "git_tree", return_value={}), mock.patch.object(
                        SCOPE, "previous_profiles", side_effect=AssertionError("previous profile lookup")):
                SCOPE.main()
            fields = dict(line.split("=", 1) for line in output.read_text().splitlines())
        for runtime in ("docker", "podman"):
            row, = json.loads(fields["bootstrap_" + runtime])
            self.assertEqual(row["scope"], "installation")
            self.assertEqual(row["runtime"], runtime)
            self.assertEqual(fields["bootstrap_" + runtime + "_count"], "1")

    def test_bootstrap_installation_change_does_not_select_templates(self):
        gates = {"integration/docker/core-bootstrap", "integration/podman/core-bootstrap"}
        selected = SCOPE.select_scopes(gates, ["cmd/baha/core_installation.go"], True, HA_INPUTS)
        self.assertEqual({(kind, scope) for kind, scope, *_ in selected}, {
            ("bootstrap_docker", "installation"),
            ("bootstrap_podman", "installation"),
        })

    def test_bootstrap_template_change_selects_template_case_only(self):
        gates = {"integration/docker/core-bootstrap", "integration/podman/core-bootstrap"}
        selected = SCOPE.select_scopes(gates, ["templates/service.yaml"], True, HA_INPUTS)
        self.assertEqual({(kind, scope) for kind, scope, *_ in selected}, {
            ("bootstrap_docker", "templates"),
            ("bootstrap_podman", "templates"),
        })

    def test_affected_workstation_profile_reuses_both_exact_native_executors(self):
        gates = {"integration/docker/core-bootstrap", "integration/podman/core-bootstrap"}
        paths = ["cmd/baha/onboarding_managed_service.go"]
        selected = SCOPE.select_scopes(gates, paths, True, HA_INPUTS,
                                       RELEASE_IMPACT["workstation_onboarding_inputs"])
        self.assertEqual({(kind, scope) for kind, scope, *_ in selected}, {
            ("bootstrap_docker", "workstation"), ("bootstrap_podman", "workstation"),
        })
        workflow = yaml.safe_load(Path(SCOPE.WORKFLOW).read_text())
        for runtime, native in (("docker", "onboarding"), ("podman", "workstation-onboarding")):
            steps = workflow["jobs"]["integration_core_" + runtime]["steps"]
            runner = next(step for step in steps if step.get("name") == "Run the exact native workstation onboarding profile")
            self.assertEqual("matrix.scope == 'workstation'", runner["if"])
            self.assertIn(f"bash scripts/ci-native-pr-gate.sh native/{runtime}/{native}", runner["run"])
        unrelated = SCOPE.select_scopes(gates, ["templates/service.yaml"], True, HA_INPUTS,
                                        RELEASE_IMPACT["workstation_onboarding_inputs"])
        self.assertEqual({"templates"}, {scope for _, scope, *_ in unrelated})

    def test_coreless_change_selects_affected_test_in_its_shard(self):
        selected = SCOPE.select_scopes(
            {"integration/docker/coreless-lifecycle"},
            ["cmd/baha/app_identity_selective_runtime_test.go"], True, HA_INPUTS,
        )
        self.assertEqual(len(selected), 1)
        kind, shard, tests, _ = selected[0]
        self.assertEqual((kind, shard, tests), (
            "coreless_docker", "identity-backend", ["TestSelectiveIdentityRuntimeAddRemoveReAdd"],
        ))

    def test_ha_change_selects_only_matching_provider(self):
        selected = SCOPE.select_scopes(
            {"ha/docker/observability"}, ["internal/metrics/prometheus_ha_runtime_integration_test.go"], True, HA_INPUTS,
        )
        self.assertEqual(len(selected), 1)
        kind, scope, tests, _ = selected[0]
        self.assertEqual((kind, scope, tests), ("ha_docker", "observability-prometheus", []))

    def test_loki_and_otel_changes_select_only_their_provider(self):
        for changed_path, expected in (
            ("internal/logs/loki_ha_runtime_integration_test.go", "observability-loki"),
            ("internal/telemetry/otlp_ha_runtime_integration_test.go", "observability-otel"),
        ):
            with self.subTest(provider=expected):
                selected = SCOPE.select_scopes(
                    {"ha/docker/observability"}, [changed_path], True, HA_INPUTS,
                )
                self.assertEqual([(kind, scope) for kind, scope, *_ in selected],
                                 [("ha_docker", expected)])

    def test_profile_identity_changes_when_impact_catalog_changes(self):
        workflow = Path(SCOPE.WORKFLOW).read_text()
        row = ("bootstrap_docker", "installation", ["TestCoreOnlyBootstrapRuntimeAcceptance"],
               ("cmd/baha/core_installation*.go",))
        before = SCOPE.cacheable_row(*row, {"scripts/pre-release-runtime-impact.json": "100644 blob 1"}, workflow)
        after = SCOPE.cacheable_row(*row, {"scripts/pre-release-runtime-impact.json": "100644 blob 2"}, workflow)
        self.assertNotEqual(before["job"], after["job"])

    def test_observability_provider_can_be_omitted_when_unaffected(self):
        provider_inputs = {key: value for key, value in HA_INPUTS.items() if key != "otel"}
        selected = SCOPE.select_scopes(
            {"ha/podman/observability"}, ["internal/traces/tempo_ha_runtime_integration_test.go"], True, provider_inputs,
        )
        self.assertEqual([(kind, scope) for kind, scope, *_ in selected],
                         [("ha_podman", "observability-tempo")])

    def test_selected_gate_without_affected_profile_fails_closed(self):
        with self.assertRaisesRegex(ValueError, "no affected test profile"):
            SCOPE.select_scopes(
                {"integration/docker/core-bootstrap"}, ["README.md"], True, HA_INPUTS,
            )


if __name__ == "__main__":
    unittest.main()
