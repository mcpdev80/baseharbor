"""Regression: the reusable runtime workflow always schedules exactly one gate job.

An empty/unknown reuse hint must execute the native gate, never suppress the
only workflow_call job. The gate always exists; only its steps are selected.
"""
from pathlib import Path
import re
import unittest

WORKFLOW = Path(__file__).resolve().parent.parent / ".github/workflows/pre-release-runtime-suite.yml"


class RuntimeWorkflowRoutingTests(unittest.TestCase):
    def test_exactly_one_unconditional_reusable_gate_job(self):
        text = WORKFLOW.read_text()
        jobs_section = text.split("jobs:\n", 1)[1].split("\n'on':", 1)[0]
        names = re.findall(r"^  ([a-z][a-z0-9_-]*):$", jobs_section, re.MULTILINE)
        self.assertEqual(["gate"], names)
        gate_header = jobs_section.split("    steps:\n", 1)[0]
        self.assertNotRegex(gate_header, r"(?m)^    if:")
        self.assertIn("reuse_from:", text)

    def test_reused_path_is_only_a_report_step(self):
        text = WORKFLOW.read_text()
        self.assertIn("if: inputs.reuse_from != ''", text)
        self.assertIn("Reused native gate", text)
        self.assertIn("if: inputs.evidence_reuse && inputs.reuse_from != ''", text)

    def test_all_execution_steps_require_no_reuse(self):
        text = WORKFLOW.read_text().split("jobs:\n", 1)[1].split("\n'on':", 1)[0]
        blocks = re.split(r"(?m)^    - (?:name|uses): ", text)[1:]
        self.assertGreaterEqual(len(blocks), 15)
        executable = [block for block in blocks
                      if not any(label in block for label in (
                          "Download prior gate evidence", "Validate prior gate evidence",
                          "Report previously qualified", "Upload passed gate evidence",
                          "Upload propagated gate evidence", "Create passed gate evidence",
                          "Require candidate gate execution",
                          "Require actual v0.4.29 lifecycle qualification"))]
        for index, block in enumerate(executable):
            with self.subTest(step=index):
                # Multiline conditions still begin with the same safe predicate.
                self.assertRegex(block, r"(?m)^      if: inputs.reuse_from == ''(?: && .+)?$")
                self.assertEqual(1, len(re.findall(r"(?m)^      if:", block)),
                                 "duplicate YAML if key in runtime step")

    def test_v0429_lifecycle_guard_runs_even_when_reuse_is_requested(self):
        text = WORKFLOW.read_text()
        block = text.split('    - name: Require actual v0.4.29 lifecycle qualification\n', 1)[1].split('\n    - ', 1)[0]
        self.assertIn("if: inputs.tag == 'v0.4.29' && inputs.gate == 'lifecycle' && inputs.qualification_base_sha != ''", block)
        self.assertIn('REUSED_RUN: ${{ inputs.reuse_from }}', block)
        self.assertIn('test -z "$REUSED_RUN"', block)
        self.assertIn('test "$CANDIDATE_ARTIFACT" = pre-release-runtime-candidate', block)

    def test_formal_reuse_does_not_request_a_current_candidate_artifact(self):
        workflow = (WORKFLOW.parent / "pre-release.yml").read_text()
        start = workflow.index("  static_gates:\n")
        end = workflow.index("  runtime_heavy_gates:\n", start)
        atomic_checks = workflow[start:end]
        for artifact, count in (("pre-release-source-candidate", 1),
                                ("pre-release-runtime-candidate", 4)):
            assignment = (
                "      candidate_artifact: ${{ (!matrix.evidence_reuse || matrix.reuse_from == '')"
                f" && '{artifact}' || '' }}}}\n"
            )
            self.assertEqual(count, atomic_checks.count(assignment))

    def test_candidate_execution_verifier_rejects_reuse_and_missing_results(self):
        text = WORKFLOW.read_text()
        block = text.split('    - name: Require candidate gate execution\n', 1)[1].split('\n    - ', 1)[0]
        self.assertIn("if: always() && inputs.candidate_artifact != ''", block)
        # Reuse path: when REUSED_RUN is set, evidence was already validated and we exit early.
        self.assertIn('if [ -n "$REUSED_RUN" ]; then', block)
        self.assertIn('exit 0', block)
        for gate_class in ('static', 'runtime', 'integration'):
            self.assertIn(f'{gate_class}) test "${gate_class.upper()}_GATE_OUTCOME" = success', block)
        self.assertIn('*) exit 1 ;;', block)


if __name__ == "__main__":
    unittest.main()
