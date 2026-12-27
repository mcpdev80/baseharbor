"""Regression coverage for exact Pre-Release native profile selection."""
import importlib.util
import json
from pathlib import Path
import unittest


MODULE_PATH = Path(__file__).with_name("pre-release-test-scope.py")
SPEC = importlib.util.spec_from_file_location("pre_release_test_scope", MODULE_PATH)
SCOPE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(SCOPE)


HA_INPUTS = json.loads(
    (MODULE_PATH.parents[1] / "scripts/pre-release-runtime-impact.json").read_text()
)["ha_observability_inputs"]


class ProfileSelectionTests(unittest.TestCase):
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

    def test_coreless_secrets_profiles_remain_in_application_shard(self):
        selective = "TestSelectiveSecretsRuntimeAddRemoveReAdd"
        shared = "TestSharedSecretsRuntimePreservesSiblingAndRetiresLastConsumer"
        management_path = "cmd/baha/application_management_dependency.go"
        compose_path = "internal/runtime/compose_resources.go"
        for runtime in ("docker", "podman"):
            gate = f"integration/{runtime}/coreless-lifecycle"
            for paths, expected in (
                ([management_path, compose_path], [selective, shared]),
                ([management_path], [selective, shared]),
                (["cmd/baha/application_broker_observation.go"], [selective, shared]),
                (["cmd/baha/core_installation.go"], [selective, shared]),
                (["cmd/baha/target.go"], [selective, shared]),
                (["internal/identityprovider/core.go"], [selective, shared]),
                (["cmd/baha/app_secrets_selective_runtime_test.go"], [selective, shared]),
                (["cmd/baha/app_secrets_shared_runtime_test.go"], [shared]),
            ):
                with self.subTest(runtime=runtime, paths=paths):
                    selected = SCOPE.select_scopes({gate}, paths, True, {})
                    secrets = [(kind, shard, test) for kind, shard, tests, _ in selected
                               for test in tests if test in (selective, shared)]
                    self.assertEqual(secrets, [(f"coreless_{runtime}", "application", test)
                                               for test in expected])
                    if paths == [management_path, compose_path]:
                        self.assertEqual(selected, SCOPE.select_scopes({gate}, [], False, {}))
                    else:
                        expected_profiles = [("application", expected)]
                        if paths == ["internal/identityprovider/core.go"]:
                            expected_profiles.insert(0, (
                                "identity-backend", ["TestSelectiveIdentityRuntimeAddRemoveReAdd"],
                            ))
                        self.assertEqual([(shard, tests) for _, shard, tests, _ in selected],
                                         expected_profiles)
                        self.assertIn(paths[0], selected[-1][3])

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
