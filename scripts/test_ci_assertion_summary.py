import importlib.util
import os
import pathlib
import subprocess
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("assertions", pathlib.Path(__file__).with_name("ci-assertion-summary.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class AssertionSummaryTests(unittest.TestCase):
    def test_passing_guided_transcript_does_not_hide_the_original_native_failure(self):
        successful_transcript = (
            "test_04_nonzero_with_foreign_error_aborts (test_consent_capture.ConsentCaptureRegression.test_04) "
            "... Application name [demo]:core: panic: expected test inputok\n"
            + "Error: expected consent test input\n" * 10
            + "Ran 25 tests in 37.421s\n\nOK\n"
        )
        native_failure = "Managed Demo operator setup failed during operator-form-submit-http-400"
        group_failure = "demo-guided ERROR — selected acceptance gate failed"
        result = module.summarize(successful_transcript + native_failure + "\n" + group_failure)
        self.assertEqual([native_failure, group_failure], result["assertions"])

    def test_failed_or_interrupted_unittest_output_remains_visible(self):
        failure = "test_fails (suite.test_fails) ... Error: genuine test failure"
        for ending in ("", "\nRan 1 test in 0.001s\n\nFAILED (errors=1)\n"):
            with self.subTest(ending=ending):
                result = module.summarize(failure + ending)
                self.assertIn(failure, result["assertions"])

    def test_failure_survives_cleanup_and_redacts_credentials(self):
        result = module.summarize('Error: preflight failed password="secret phrase" token=secret-token postgres://alice:pass@db/a\n[acceptance] cleanup: FAILED cleanup\n[runtime-reset] FAILED teardown')
        text = str(result)
        for secret in ["secret phrase", "secret-token", "alice:pass", "teardown", "FAILED cleanup"]:
            self.assertNotIn(secret, text)
        self.assertEqual("preflight", result["classification"])
        self.assertIn("preflight failed", text)

    def test_output_is_bounded_and_signature_ignores_secret_values(self):
        result = module.summarize("\n".join(["Error: tls certificate " + "a" * 3000] * 1000))
        self.assertLessEqual(len(result["assertions"]), 8)
        self.assertLessEqual(max(map(len, result["assertions"])), 300)
        self.assertEqual(module.summarize("Error: tls token=first")["failure_key"], module.summarize("Error: tls token=second")["failure_key"])


class FailureDiagnosticsTests(unittest.TestCase):
    def test_summary_does_not_claim_that_runner_local_diagnostics_were_uploaded(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            docker = root / "docker"
            docker.write_text("#!/bin/sh\nexit 0\n")
            docker.chmod(0o700)
            summary = root / "github-step-summary.md"
            script = pathlib.Path(__file__).with_name("ci-failure-diagnostics.sh")
            output = root / "diagnostics"
            subprocess.run(
                ["bash", script, "docker", output],
                env={**os.environ, "PATH": f"{root}:{os.environ['PATH']}", "GITHUB_STEP_SUMMARY": str(summary)},
                check=True,
            )
            report = summary.read_text()
            self.assertEqual(report, (output / "summary.md").read_text())
            self.assertIn("### Runtime snapshot", report)
            self.assertNotIn("is attached", report)
            self.assertNotIn("Artifact GC", report)


if __name__ == "__main__":
    unittest.main()
