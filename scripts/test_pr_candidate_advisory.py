"""Focused regression contracts for required same-PR gate declarations."""
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location(
    "dispatch", Path(__file__).with_name("pr-candidate-gate-dispatch.py"))
dispatch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(dispatch)


def descriptor():
    return {"id": "new-regression", "runtime": "go_test",
            "paths": ["internal/example/"],
            "checks": [{"kind": "go_test", "target": "./internal/example", "name": "TestExact"}]}


class CandidateGateTests(unittest.TestCase):
    def load(self, *rows):
        return dispatch.load_manifest(json.dumps({"schema": dispatch.SCHEMA, "gates": rows}))

    def test_bootstrap_and_later_source_change_select_the_gate(self):
        row = descriptor()
        manifest = self.load(row)
        self.assertEqual([row], dispatch.required_gates({}, manifest, [dispatch.MANIFEST], []))
        self.assertEqual([row], dispatch.required_gates(
            manifest, manifest, ["internal/example/example.go"], []))
        self.assertEqual([], dispatch.required_gates(manifest, manifest, ["README.md"], []))

    def test_cannot_remove_trusted_requirement_or_skip_new_gate(self):
        manifest = self.load(descriptor())
        with self.assertRaisesRegex(ValueError, "removed or changed"):
            dispatch.required_gates(manifest, {}, [], [])
        with self.assertRaisesRegex(ValueError, "missing executable"):
            dispatch.required_gates({}, {}, [], ["new-regression"])

    def test_duplicate_or_shell_expression_is_rejected(self):
        row = descriptor()
        with self.assertRaisesRegex(ValueError, "duplicate"):
            self.load(row, row)
        row["checks"][0]["target"] = "./internal/example; echo pass"
        with self.assertRaisesRegex(ValueError, "one package"):
            self.load(row)

    def test_go_success_requires_the_exact_pass_event(self):
        check = descriptor()["checks"][0]
        check["target"] = "./internal"
        root = Path(__file__).resolve().parent.parent
        for events, passed in [([], False), (["run", "skip"], False), (["run", "pass"], True)]:
            with self.subTest(events=events):
                output = "\n".join(json.dumps({"Test": "TestExact", "Action": action})
                                   for action in events)
                with patch.object(dispatch.subprocess, "run",
                                  return_value=subprocess.CompletedProcess([], 0, stdout=output)):
                    self.assertEqual(passed, dispatch.execute(check, root, {}))

    def test_python_executor_requires_one_real_passing_test(self):
        root = Path(__file__).resolve().parent.parent
        check = {"kind": "python_unittest", "target": "scripts/test_pr_candidate_advisory.py",
                 "name": "CandidateGateTests.test_bootstrap_and_later_source_change_select_the_gate"}
        self.assertTrue(dispatch.execute(check, root, os.environ.copy()))
        check["name"] = "CandidateGateTests.test_missing"
        self.assertFalse(dispatch.execute(check, root, os.environ.copy()))


if __name__ == "__main__":
    unittest.main()
