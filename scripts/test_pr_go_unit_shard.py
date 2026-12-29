"""Regression tests for the deterministic, fail-closed Go PR unit shards."""
import importlib.util
import io
import json
from pathlib import Path
import re
import subprocess
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("go_shards", Path(__file__).with_name("pr-go-unit-shard.py"))
shards = importlib.util.module_from_spec(spec)
spec.loader.exec_module(shards)


class GoUnitShardTests(unittest.TestCase):
    def test_every_discovered_cli_test_is_assigned_exactly_once(self):
        names = ["TestA", "TestB", "TestC", "TestD", "TestE", "ExampleFoo", "FuzzBar"]
        with patch.object(shards, "owner_loan_cohort", return_value=set()):
            partitions = [shards.selected_tests(names, f"cli-{index}") for index in range(4)]
        self.assertEqual(set(names), set().union(*map(set, partitions)))
        self.assertEqual(len(names), sum(map(len, partitions)))
        with patch.object(shards, "owner_loan_cohort", return_value=set()):
            self.assertEqual(partitions, [shards.selected_tests(names, f"cli-{index}")
                                          for index in range(4)])
        with self.assertRaises(ValueError):
            shards.selected_tests(names, "cli-9")

    def test_owner_loan_tests_keep_their_shared_process_order(self):
        cohort = shards.owner_loan_cohort()
        self.assertGreaterEqual(len(cohort), 7)
        assignments = [index for index in range(4)
                       if cohort.intersection(shards.selected_tests(sorted(cohort), f"cli-{index}"))]
        self.assertEqual(1, len(assignments))
        self.assertEqual(cohort, set(shards.selected_tests(sorted(cohort), f"cli-{assignments[0]}")))

    def test_missing_go_test_inventory_rejected(self):
        response = subprocess.CompletedProcess(["go"], 0, stdout="ok\n")
        with patch.object(shards, "run", return_value=response):
            with self.assertRaisesRegex(RuntimeError, "empty"):
                shards.discover_cli_tests()

    def test_cli_shard_requires_actual_test_execution_not_just_exit_zero(self):
        names = sorted(shards.REQUIRED_CLIENT_TESTS | {f"TestExtra{i}" for i in range(20)})
        listed = subprocess.CompletedProcess(["go"], 0, stdout="\n".join(names))
        # The Go command can exit successfully when its -run regex matches no tests.
        fake_green = subprocess.CompletedProcess(["go"], 0, stdout=json.dumps({
            "Action": "pass", "Package": "github.com/mcpdev80/baseharbor/cmd/baha"
        }))
        with patch.object(shards, "owner_loan_cohort", return_value=set()), patch.object(shards, "run", side_effect=[listed, fake_green]):
            with self.assertRaisesRegex(RuntimeError, "incomplete"):
                shards.cli("cli-0")

    def test_cli_shard_rejects_skipped_mandatory_client_tests(self):
        names = sorted(shards.REQUIRED_CLIENT_TESTS | {f"TestExtra{i}" for i in range(40)})
        with patch.object(shards, "owner_loan_cohort", return_value=set()):
            chosen = shards.selected_tests(names, "cli-1")
        required = shards.REQUIRED_CLIENT_TESTS & set(chosen)
        self.assertTrue(required)
        events = []
        for name in chosen:
            events.extend((
                {"Action": "run", "Test": name},
                {"Action": "skip" if name in required else "pass", "Test": name},
            ))
        listed = subprocess.CompletedProcess(["go"], 0, stdout="\n".join(names))
        execution = subprocess.CompletedProcess(["go"], 0, stdout="\n".join(map(json.dumps, events)))
        with patch.object(shards, "owner_loan_cohort", return_value=set()), patch.object(shards, "run", side_effect=[listed, execution]):
            with self.assertRaisesRegex(RuntimeError, "required-not-passed"):
                shards.cli("cli-1")

    def test_cli_shard_emits_per_test_executed_pass_skip_ledger(self):
        names = sorted(shards.REQUIRED_CLIENT_TESTS | {f"TestExtra{i}" for i in range(40)})
        with patch.object(shards, "owner_loan_cohort", return_value=set()):
            chosen = shards.selected_tests(names, "cli-2")
        # At least one required client test must be in this shard to prove a
        # directly verifiable per-test pass line for one concrete test.
        self.assertTrue(shards.REQUIRED_CLIENT_TESTS & set(chosen))
        # Skip one non-required test so the ledger shows both a pass and a skip
        # while the fail-closed required-not-passed guard stays satisfied.
        extra = [n for n in chosen if n not in shards.REQUIRED_CLIENT_TESTS]
        self.assertTrue(extra)
        skip_name = sorted(extra)[0]
        events = []
        for name in chosen:
            events.extend((
                {"Action": "run", "Test": name},
                {"Action": "pass" if name != skip_name else "skip", "Test": name},
            ))
        listed = subprocess.CompletedProcess(["go"], 0, stdout="\n".join(names))
        execution = subprocess.CompletedProcess(["go"], 0, stdout="\n".join(map(json.dumps, events)))
        with patch.object(shards, "owner_loan_cohort", return_value=set()), patch.object(shards, "run", side_effect=[listed, execution]):
            with patch("builtins.print") as printed:
                shards.cli("cli-2")
        ledger = "\n".join(call.args[0] for call in printed.call_args_list)
        self.assertIn("shard-test-out:BEGIN", ledger)
        self.assertIn("shard-test-out:END", ledger)
        self.assertIn(f"shard-test-out {skip_name} skip", ledger)
        self.assertIn(f"shard-test-out {chosen[0]} pass", ledger)
        self.assertEqual(ledger.count("shard-test-out "), len(chosen))

    def test_cli_shard_ledger_lists_pass_for_executed_test(self):
        names = sorted(shards.REQUIRED_CLIENT_TESTS | {"TestOnlySelected"})
        with patch.object(shards, "owner_loan_cohort", return_value=set()):
            chosen = shards.selected_tests(names, "cli-3")
        events = []
        for name in chosen:
            events.extend((
                {"Action": "run", "Test": name},
                {"Action": "pass", "Test": name},
            ))
        listed = subprocess.CompletedProcess(["go"], 0, stdout="\n".join(names))
        execution = subprocess.CompletedProcess(["go"], 0, stdout="\n".join(map(json.dumps, events)))
        with patch.object(shards, "owner_loan_cohort", return_value=set()), patch.object(shards, "run", side_effect=[listed, execution]):
            with patch("builtins.print") as printed:
                shards.cli("cli-3")
        ledger = "\n".join(call.args[0] for call in printed.call_args_list)
        self.assertIn("shard-test-out TestOnlySelected pass", ledger)

    def test_non_cli_inventory_excludes_cli_but_keeps_all_other_packages(self):
        listed = subprocess.CompletedProcess(["go"], 0, stdout="\n".join((
            "github.com/mcpdev80/baseharbor/cmd/baha",
            "github.com/mcpdev80/baseharbor/internal/deployment",
            "github.com/mcpdev80/baseharbor/internal/stableid",
        )))
        with patch.object(shards, "run", return_value=listed), patch.object(
                shards, "run_package_tests", return_value=0) as execute:
            shards.packages()
        execute.assert_called_once_with(["-count=1", "github.com/mcpdev80/baseharbor/internal/deployment",
                                         "github.com/mcpdev80/baseharbor/internal/stableid"])


class GoPackageEvidenceTests(unittest.TestCase):
    P = "github.com/mcpdev80/baseharbor/internal/a"
    Q = "github.com/mcpdev80/baseharbor/internal/b"

    @staticmethod
    def row(package, action, test=None):
        value = {"Action": action, "Package": package}
        if test is not None:
            value["Test"] = test
        return value

    def prove(self, rows):
        data = b"".join((json.dumps(x).encode() if isinstance(x, dict) else x) + b"\n" for x in rows)
        emitted = []
        complete = shards.emit_package_evidence(io.BytesIO(data), emit=lambda line, **_: emitted.append(line))
        return complete, emitted

    def valid(self):
        return [self.row(self.P, "start"), self.row(self.Q, "start"),
                self.row(self.P, "run", "TestSame"), self.row(self.Q, "run", "TestSame"),
                {"Action": "output", "Package": self.P, "Output": "SECRET-test-payload"},
                self.row(self.P, "run", "TestSame/SECRET-subtest"),
                self.row(self.P, "pass", "TestSame/SECRET-subtest"),
                self.row(self.P, "pass", "TestSame"), self.row(self.Q, "skip", "TestSame"),
                self.row(self.P, "pass"), self.row(self.Q, "pass")]

    def test_package_qualified_actual_run_pass_skip_no_raw_payload(self):
        complete, emitted = self.prove(self.valid())
        self.assertTrue(complete)
        values = [json.loads(x.split(" ", 1)[1]) for x in emitted]
        self.assertIn({"package": self.P, "test": "TestSame", "action": "pass"}, values)
        self.assertIn({"package": self.Q, "test": "TestSame", "action": "skip"}, values)
        self.assertEqual(2, sum(x.get("action") == "run" for x in values))
        self.assertFalse(any("SECRET" in x for x in emitted))

    def test_duplicate_missing_malformed_unknown_and_out_of_order_never_complete(self):
        valid = self.valid()
        for bad in (valid + [self.row(self.P, "pass", "TestSame")],
                    valid[:3] + [self.row(self.P, "run", "TestSame")] + valid[3:],
                    [x for x in valid if x != self.row(self.P, "pass", "TestSame")],
                    [x for x in valid if x != self.row(self.Q, "run", "TestSame")],
                    valid + [b"raw SECRET"],
                    valid + [self.row(self.P, "unknown")],
                    valid[:-1], [self.row(self.P, "pass", "TestSame")],
                    valid + [self.row(self.Q, "start")]):
            with self.subTest(case=len(bad)):
                complete, emitted = self.prove(bad)
                self.assertFalse(complete)
                self.assertFalse(any("SECRET" in x for x in emitted))

    def test_build_failure_conflicts_with_same_package_pass(self):
        fail = {"Action": "build-fail", "ImportPath": self.P}
        good = self.valid()
        for rows in ([fail] + good, good + [fail],
                     [self.row(self.P, "start"), fail, self.row(self.P, "pass")]):
            complete, _ = self.prove(rows)
            self.assertFalse(complete)
        complete, emitted = self.prove([self.row(self.P, "start"), fail, self.row(self.P, "fail")])
        self.assertTrue(complete)
        self.assertFalse(any('"action":"pass"' in x for x in emitted))
        self.assertTrue(any('"action":"build-fail"' in x for x in emitted))

    def test_package_failure_and_no_tests_do_not_become_pass(self):
        rows = [self.row(self.P, "start"), self.row(self.P, "run", "TestBroken"),
                self.row(self.P, "fail", "TestBroken"), self.row(self.P, "fail"),
                self.row(self.Q, "start"), self.row(self.Q, "skip")]
        complete, emitted = self.prove(rows)
        self.assertTrue(complete)
        self.assertTrue(any('"action":"fail"' in x and '"test":"TestBroken"' in x for x in emitted))
        self.assertFalse(any('"action":"pass"' in x for x in emitted))

    def test_fail_only_diagnostic_classes_never_expose_raw_payload(self):
        rows = [self.row(self.P, "start"), self.row(self.P, "run", "TestBroken"),
                {"Action": "output", "Package": self.P, "Test": "TestBroken", "Output": "panic: SECRET payload"},
                self.row(self.P, "fail", "TestBroken"), self.row(self.P, "fail"),
                self.row(self.Q, "start"), self.row(self.Q, "run", "TestPass"),
                {"Action": "output", "Package": self.Q, "Test": "TestPass", "Output": "permission denied SECRET expected"},
                self.row(self.Q, "pass", "TestPass"), self.row(self.Q, "pass")]
        complete, emitted = self.prove(rows)
        self.assertTrue(complete)
        self.assertTrue(any(x.startswith("go-unit-test-diagnostic ") and '"classes":["panic","test-failed"]' in x for x in emitted))
        self.assertFalse(any("SECRET" in x or '"classes":["permission"]' in x for x in emitted))
        self.assertFalse(any(x.startswith("go-unit-test-diagnostic ") and '"test":"TestPass"' in x for x in emitted))

    def test_bounded_overflow_drains_and_never_completes(self):
        with patch.object(shards, "MAX_EVIDENCE_LINE", 64):
            complete, emitted = self.prove([b"x" * 1000, self.row(self.P, "start")])
        self.assertFalse(complete)
        self.assertFalse(any("xxx" in x for x in emitted))
        with patch.object(shards, "MAX_EVIDENCE_TESTS", 1):
            complete, _ = self.prove(self.valid())
        self.assertFalse(complete)

    def test_raw_stderr_cannot_forge_lifecycle_or_leak_payload(self):
        from unittest.mock import MagicMock
        proc = MagicMock(); proc.__enter__.return_value = proc
        proc.stdout = io.BytesIO(b"".join(json.dumps(x).encode() + b"\n" for x in self.valid()))
        forged = [self.row(self.P, "run", "TestForged"), self.row(self.P, "pass", "TestForged")]
        proc.stderr = io.BytesIO(b"".join(json.dumps(x).encode() + b"\n" for x in forged) + b"undefined: SECRET\n")
        proc.wait.return_value = 1
        with patch.object(shards.subprocess, "Popen", return_value=proc) as spawn, patch("builtins.print") as printed:
            self.assertEqual(1, shards.run_package_tests(["./...", "-count=1"]))
        self.assertEqual(subprocess.PIPE, spawn.call_args.kwargs["stderr"])
        text = "\n".join(x.args[0] for x in printed.call_args_list)
        self.assertNotIn("TestForged", text); self.assertNotIn("SECRET", text)
        self.assertIn('"classes":["compile","toolchain-stderr"]', text)
        self.assertIn("go-unit-test-out:END complete=true exit=1", text)

    def test_single_process_preserves_go_exit_and_arguments(self):
        from unittest.mock import MagicMock
        for code in (0, 1, 7, -15):
            proc = MagicMock()
            proc.__enter__.return_value = proc
            proc.stdout = io.BytesIO(b"".join(json.dumps(x).encode() + b"\n" for x in self.valid()))
            proc.stderr = io.BytesIO(b"")
            proc.wait.return_value = code
            with patch.object(shards.subprocess, "Popen", return_value=proc) as spawn, patch("builtins.print") as printed:
                rc = shards.run_package_tests(["-p", "1", "./internal/a", "-count=1"])
            self.assertEqual(code if code >= 0 else 128-code, rc)
            spawn.assert_called_once_with(["go", "test", "-json", "-p", "1", "./internal/a", "-count=1"],
                                          cwd=shards.ROOT, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            self.assertIn(f"go-unit-test-out:END complete=true exit={code}", [x.args[0] for x in printed.call_args_list])


if __name__ == "__main__":
    unittest.main()
