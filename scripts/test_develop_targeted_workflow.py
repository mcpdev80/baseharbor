"""Regression contract for the existing targeted dual-runtime acceptance route."""
from pathlib import Path
import unittest


class TargetedDevelopWorkflowTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.workflow = (Path(__file__).parents[1] / ".github/workflows/targeted-demo-acceptance.yml").read_text()

    def test_source_preflight_is_required_for_dual_runtime(self):
        content = self.workflow
        self.assertIn("needs: [resolve, ecosystem_source]", content)
        self.assertIn("needs.ecosystem_source.result == 'success'", content)
        self.assertIn("scripts/develop-ecosystem-source.py", content)

    def test_both_runtime_paths_and_required_final(self):
        content = self.workflow
        self.assertIn('{"runtime":"docker","gate":"lifecycle"}', content)
        self.assertIn('{"runtime":"podman","gate":"lifecycle"}', content)
        self.assertIn("needs: [resolve, ecosystem_source, selected_gate, consumer_integration]", content)
        self.assertIn("python3 scripts/develop-ecosystem-final.py", content)
        self.assertIn("uses: ./.github/workflows/pre-release.yml", content)
        self.assertIn("develop_mode: true", content)
        self.assertIn("only_gates: integration/docker/remote-target,integration/podman/remote-target,integration/static/live-console", content)
        self.assertIn("develop_ecosystem_result:", content)

    def test_reference_journey_installs_verified_oras_before_core_bootstrap(self):
        content = self.workflow
        install = content.index("Install verified ORAS for Core bootstrap")
        journey = content.index("Run complete reference journey")
        self.assertLess(install, journey)
        self.assertIn("run: bash scripts/ci-install-oras.sh", content)
        self.assertIn("BASEHARBOR_ALLOW_MUTABLE_DEVELOPMENT_IMAGE=1 \\", content)

    def test_pre_release_reference_journey_supports_its_preloaded_local_runtime_image(self):
        release = (Path(__file__).parents[1] / ".github/workflows/pre-release.yml").read_text()
        install = release.index("Install verified ORAS for Core bootstrap")
        journey = release.index("Run complete reference journey")
        self.assertLess(install, journey)
        self.assertIn("BASEHARBOR_ALLOW_MUTABLE_DEVELOPMENT_IMAGE=1 \\", release)

    def test_release_workflow_reuses_actual_native_jobs_and_final(self):
        release = (Path(__file__).parents[1] / ".github/workflows/pre-release.yml").read_text()
        self.assertIn("develop_mode:", release)
        self.assertIn("scripts/develop-ecosystem-source.py", release)
        for job in ("integration_remote_target_docker:", "integration_remote_target_podman:",
                    "integration_live_console:", "  checks:"):
            self.assertIn(job, release)
        self.assertIn("assert job['result'] == expected", release)
        self.assertIn('test "$ONLY_GATES" = "integration/docker/remote-target,integration/podman/remote-target,integration/static/live-console"', release)

    def test_pre_release_binds_frozen_promotion_and_records_qualification_line(self):
        release = (Path(__file__).parents[1] / ".github/workflows/pre-release.yml").read_text()
        self.assertIn('develop_sha: ${{ steps.release.outputs.develop_sha }}', release)
        self.assertIn('git merge-base --is-ancestor "$develop_sha" "$core_sha"', release)
        self.assertIn('test "$INPUT_DEVELOP_SHA" = "$develop_sha"', release)
        self.assertIn('test "$(git rev-parse HEAD)" = "$PROMOTION_HEAD"', release)
        self.assertIn('parents="$(git show -s --format=%P "$INTEGRATION_SHA")"', release)
        self.assertIn('test "$parents" = "$PROMOTION_BASE $PROMOTION_HEAD"', release)
        self.assertIn(
            'test "$(git rev-parse \'HEAD^{tree}\')" = "$(git rev-parse "$INTEGRATION_SHA^{tree}")"',
            release,
        )
        self.assertIn('git merge-base --is-ancestor "$PROMOTION_BASE" HEAD', release)
        self.assertIn('develop_sha="$(git merge-base origin/develop HEAD)"', release)
        self.assertIn('value: ${{ jobs.source_prepare.outputs.candidate_sha }}', release)
        self.assertIn('value: ${{ jobs.source_prepare.outputs.develop_sha }}', release)
        self.assertIn('Qualification binding: tag=%s candidate_sha=%s develop_ancestor_sha=%s demo_sha=%s suite=%s', release)
        self.assertIn('if [[ "$QUALIFY" == true && "$GITHUB_BASE_REF" != main ]]; then', release)
        self.assertIn('line="${GITHUB_BASE_REF#maintenance/}"', release)

    def test_development_is_not_blocked_by_moving_consumer_heads(self):
        content = self.workflow
        self.assertNotIn("      - develop", content)
        self.assertNotIn('if [ "$GITHUB_REF_NAME" = develop ]; then', content)
        self.assertIn('test "$EVENT_NAME" = workflow_dispatch', content)
        self.assertIn("    if: always() && github.event_name == 'workflow_dispatch' && inputs.runtime == 'both'", content)
        self.assertIn('      - "runtime-validation/targeted/**"', content)

    def test_missing_consumer_sha_cannot_launch_dual_runtime(self):
        content = self.workflow
        self.assertIn('[[ "$DISPATCH_CONSOLE_REF" =~ ^[0-9a-f]{40}$ ]]', content)
        self.assertIn('[[ "$DISPATCH_CONNECTOR_REF" =~ ^[0-9a-f]{40}$ ]]', content)
        self.assertIn('[[ "$ref" =~ ^[0-9a-f]{40}$ ]]', content)


if __name__ == "__main__":
    unittest.main()
