"""Focused regression contracts for required same-PR gate declarations."""
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location(
    "dispatch", Path(__file__).with_name("pr-candidate-gate-dispatch.py"))
dispatch = importlib.util.module_from_spec(spec)
spec.loader.exec_module(dispatch)

advisor_spec = importlib.util.spec_from_file_location(
    "candidate_advisory", Path(__file__).with_name("pr-candidate-advisory.py"))
candidate_advisory = importlib.util.module_from_spec(advisor_spec)
advisor_spec.loader.exec_module(candidate_advisory)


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

    def test_same_pr_adds_missing_wiring_without_losing_existing_routes(self):
        previous = descriptor()
        proposed = descriptor()
        proposed["paths"].append("internal/other/")
        proposed["checks"].append({"kind": "go_test", "target": "./internal/example", "name": "TestNew"})
        rows = dispatch.required_gates(self.load(previous), self.load(proposed), [dispatch.MANIFEST], [])
        self.assertEqual([proposed], rows)
        proposed["paths"] = ["internal/other/"]
        with self.assertRaisesRegex(ValueError, "removed or changed"):
            dispatch.required_gates(self.load(previous), self.load(proposed), [dispatch.MANIFEST], [])

    def test_same_pr_repairs_exact_moved_test_but_rejects_replacement(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            def git(*args):
                return subprocess.check_output(["git", "-C", str(root), *args], text=True,
                                               stderr=subprocess.DEVNULL).strip()
            git("init", "-q")
            git("config", "user.name", "Fixture")
            git("config", "user.email", "fixture@localhost")
            old = root / "internal/example/example_test.go"
            new = root / "internal/other/example_test.go"
            old.parent.mkdir(parents=True)
            new.parent.mkdir(parents=True)
            content = "package fixture\nimport \"testing\"\nfunc TestExact(t *testing.T) {}\n"
            old.write_text(content)
            git("add", ".")
            git("commit", "-qm", "base")
            base = git("rev-parse", "HEAD")
            old.rename(new)
            git("add", "-A")
            git("commit", "-qm", "relocate unchanged")
            moved = git("rev-parse", "HEAD")
            previous = descriptor()
            proposed = descriptor()
            proposed["paths"].append("internal/other/")
            proposed["checks"][0]["target"] = "./internal/other"
            def plan(head):
                return dispatch.required_gates(self.load(previous), self.load(proposed),
                                               [dispatch.MANIFEST], [], base_sha=base,
                                               root=root, integration_sha=head)
            self.assertEqual([proposed], plan(moved))
            with self.assertRaisesRegex(ValueError, "removed or changed"):
                plan(base)
            new.write_text(content.replace("{}", "{ t.Skip() }"))
            git("add", ".")
            git("commit", "-qm", "modify moved test")
            with self.assertRaisesRegex(ValueError, "removed or changed"):
                plan(git("rev-parse", "HEAD"))

    def test_legacy_candidate_poller_excludes_only_trusted_executor_ids(self):
        workflow = (Path(__file__).resolve().parent.parent /
                    ".github/workflows/ci.yml").read_text()
        filter_line = next(line.strip() for line in workflow.splitlines()
                           if "jq -c '[.[] | select(" in line)
        expression = filter_line.split("jq -c '", 1)[1].split("'", 1)[0]
        targets = ["candidate_same_pr_gate_contract",
                   "candidate_docker_runtime_smoke",
                   "candidate_podman_runtime_smoke",
                   "candidate_docker_data_capabilities",
                   "candidate_podman_lifecycle_gate",
                   "candidate_podman_data_capabilities",
                   "candidate_future_check",
                   "pr_runtime_selected", "pr_native_selected"]
        result = subprocess.run(["jq", "-c", expression], input=json.dumps(targets),
                                text=True, capture_output=True, check=False)
        self.assertEqual(0, result.returncode, result.stderr)
        legacy = json.loads(result.stdout)
        self.assertEqual(["candidate_future_check"],
                         legacy)

        # Both trusted route IDs still reach their existing direct normal
        # aggregators; removing them from polling does not drop selected work.
        runtime_gate = "atomic/docker/data-capabilities"
        runtime_rows = dispatch.required_gates(
            {}, self.load(), [], [runtime_gate], base_selected=[runtime_gate])
        self.assertEqual("pr_runtime_selected", runtime_rows[0]["checks"][0]["target"])
        native_gate = "native/podman/installation-destroy"
        with patch.object(dispatch, "load_base_coverage",
                          return_value=[{"id": native_gate, "native": True}]):
            native_rows = dispatch.required_gates(
                {}, self.load(), [], [native_gate], base_sha="a" * 40)
        self.assertEqual("pr_native_selected", native_rows[0]["checks"][0]["target"])

        selected_final = dispatch.workflow_job_block(workflow, "pr_selected_final")
        direct_needs = next(line for line in selected_final.splitlines()
                            if line.strip().startswith("needs:"))
        self.assertIn("pr_runtime_selected", direct_needs)
        self.assertIn("pr_native_selected", direct_needs)
        self.assertIn('python3 "$RUNNER_TEMP/pr-required-final.py" --plan pr-plan.json',
                      selected_final)

        poller = dispatch.workflow_job_block(workflow, "pr_candidate_workflows")
        validation = re.search(
            r"jq -e '([^']+)' <<< \"\$REQUIRED_JOBS\"", poller)
        self.assertIsNotNone(validation)
        rejected = subprocess.run(
            ["jq", "-e", validation.group(1)],
            input=json.dumps(["candidate_same_pr_gate_contract", "pr_future_executor"]),
            text=True, capture_output=True, check=False)
        self.assertNotEqual(0, rejected.returncode,
                            "unexpected non-candidate IDs must fail closed in the poller")

    def test_trusted_base_gate_absent_from_candidate_manifest_stays_required(self):
        trusted = {"id": "atomic/docker/data-capabilities", "runtime": "workflow_job",
                   "paths": ["internal/data/", "cmd/baha/"],
                   "checks": [{"kind": "workflow_job", "target": "candidate_atomic_docker_data_cap"}]}
        # No candidate-only declaration for the trusted base gate: it is required through
        # the trusted base plan/native path, not a candidate addition. The verified base
        # plan's selection is authoritative and checkout-depth independent; the base_sha
        # pins every catalog cross-check to the real base commit, never the candidate
        # working tree. Befund 2 (r4): the gate is not erased and not left to an
        # unverifiable claim — it reaches its concrete native executor routing row (the
        # trusted base workflow's runtime-stage job that pr-required-final verifies),
        # and the exact retained set names it as native-routed.
        candidate = self.load()  # empty candidate-only manifest
        selected = dispatch.required_gates(
            {}, candidate, ["cmd/baha/app_broker.go"], [trusted["id"]],
            base_sha="96f18baafd6cf25705a6c6c13324ca5de06324a9",
            base_selected=[trusted["id"]])
        self.assertEqual([{"id": trusted["id"], "runtime": "workflow_job", "paths": [],
                           "checks": [{"kind": "workflow_job",
                                       "target": "pr_runtime_selected"}]}], selected)
        self.assertEqual({trusted["id"]}, dispatch.required_gates.native_retained)
        # A candidate copy of the trusted gate must repeat the base declaration
        # verbatim: the removed row and the altered copy both fail closed, so trust
        # can never be bought with a rewritten declaration (Befund 1's strictness).
        with self.assertRaisesRegex(ValueError, "removed or changed"):
            dispatch.required_gates({trusted["id"]: trusted}, candidate, [], [],
                                    base_sha="96f18baafd6cf25705a6c6c13324ca5de06324a9",
                                    base_selected=[trusted["id"]])
        altered = {**trusted, "paths": ["cmd/baha/"]}
        with self.assertRaisesRegex(ValueError, "removed or changed"):
            dispatch.required_gates({trusted["id"]: trusted}, self.load(altered), [],
                                    [],
                                    base_sha="96f18baafd6cf25705a6c6c13324ca5de06324a9",
                                    base_selected=[trusted["id"]])

    def test_candidate_coverage_row_does_not_grant_trusted_base_exemption(self):
        # Regression for the r1 finding: a genuine candidate-only selected gate that is
        # NOT a trusted base obligation (not present in the trusted base catalog) must
        # still fail closed when it has no typed candidate declaration. The trusted-base
        # selection comes from the trusted base plan/native path, so the candidate
        # working tree cannot lift such a gate out of the missing-declaration fail via a
        # self-authored coverage row. required_gates is driven with the gate in `selected`,
        # no candidate declaration, and the gate is absent from the base catalog, so it
        # must raise the missing executable declaration.
        candidate = self.load()  # empty candidate-only manifest
        with self.assertRaisesRegex(ValueError, "missing executable"):
            dispatch.required_gates({}, candidate, ["cmd/baha/app_broker.go"],
                                    ["atomic/docker/candidate-only-bypass"])

    def test_candidate_cannot_self_authorize_catalog_row_to_skip_selected_gate(self):
        # Regression for the r2 finding: the candidate working tree must not be able to
        # lift a selected candidate-only gate out of the missing-declaration fail via a
        # self-authored ``scope == "pr"`` coverage row.  The reader pins every catalog
        # read to the verified base SHA (``git show`` via ``load_base_coverage``) and a
        # coverage row alone is never a trust witness: trust comes only from the
        # verified plan selection and the catalog's native-path obligations.
        candidate = self.load()  # empty candidate-only manifest
        base_sha = "96f18baafd6cf25705a6c6c13324ca5de06324a9"
        gate = "atomic/docker/candidate-only-bypass"
        with self.assertRaisesRegex(ValueError, "missing executable"):
            dispatch.required_gates(
                {}, candidate, ["cmd/baha/app_broker.go"], [gate], base_sha=base_sha)
        # A self-authored row carried even by a VERIFIED, SHA-pinned read grants
        # nothing: the unselected catalog coverage ID stays fail-closed (the r3 bypass).
        rows = [{"id": gate, "scope": "pr"}]
        with patch.object(dispatch, "load_base_coverage", return_value=rows):
            with self.assertRaisesRegex(ValueError, "missing executable"):
                dispatch.required_gates(
                    {}, candidate, ["cmd/baha/app_broker.go"], [gate],
                    base_sha=base_sha, base_selected=[])
            # The same row cannot piggyback next to a genuinely trusted selection.
            with self.assertRaisesRegex(ValueError, "missing executable"):
                dispatch.required_gates(
                    {}, candidate, ["cmd/baha/app_broker.go"],
                    [gate, "atomic/docker/data-capabilities"], base_sha=base_sha,
                    base_selected=["atomic/docker/data-capabilities"])

    def test_candidate_coverage_row_does_not_suppress_trusted_base_gate(self):
        # Befund 1 (r4): trusted-base membership is STRICT and candidate-immune.  The
        # verified base plan's selection is authoritative; the base_sha-pinned catalog
        # adds only its ``native_checks`` obligations.  Coverage rows of any scope
        # grant nothing on their own, and a self-authored candidate working tree can
        # never feed the decision: the reader's git show is SHA-pinned and resolves
        # nothing in a foreign root, so an unverifiable read adds no trust at all.
        candidate = self.load()  # empty candidate-only manifest, base gate absent here
        base_sha = "96f18baafd6cf25705a6c6c13324ca5de06324a9"
        gate = "atomic/docker/data-capabilities"
        suppression = "atomic/docker/candidate-suppression-attempt"
        native_row = {"id": gate, "runtime": "workflow_job", "paths": [],
                      "checks": [{"kind": "workflow_job",
                                  "target": "pr_runtime_selected"}]}
        # Precondition (reader-independent): a pr-scoped coverage row is trusted only
        # together with the verified plan selection; presence alone grants nothing.
        self.assertEqual({gate}, dispatch.trusted_base_gates(
            base_coverage=[{"id": gate, "scope": "pr"}], base_selected=[gate]))
        self.assertEqual(set(), dispatch.trusted_base_gates(
            base_coverage=[{"id": gate, "scope": "pr"}], base_selected=set()))
        # The plan-selected, undeclared gate reaches a CONCRETE native executor
        # routing row — the routing needs no catalog object, so it holds in every
        # checkout depth (Befund 2: asserted routing, never isinstance-only).
        with tempfile.TemporaryDirectory(prefix="trusted-base-root-") as temporary:
            root = Path(temporary)
            (root / "scripts").mkdir()
            tampered_rows = [{"id": gate, "scope": "pr"},
                             {"id": suppression, "scope": "pr"}]
            (root / "scripts" / "pr-gate-coverage.json").write_text(
                json.dumps({"schema": "baseharbor.pr-gate-coverage/v1",
                            "gates": tampered_rows}))
            # The SHA-pinned reader resolves nothing in this foreign, tampered root:
            # candidate coverage rows never reach the trust decision.
            self.assertEqual([], dispatch.load_base_coverage(base_sha, root=root))
            # A verified reader that DID return the tampered rows: the plan-selected
            # gate keeps its native routing, while the self-authored suppression row
            # the verified plan never selects fails closed next to it — a coverage
            # row alone is no witness.
            with patch.object(dispatch, "load_base_coverage",
                              return_value=tampered_rows) as reader:
                routed = dispatch.required_gates(
                    {}, candidate, ["cmd/baha/app_broker.go"], [gate],
                    base_sha=base_sha, base_selected=[gate], root=root)
                self.assertEqual([native_row], routed)
                self.assertEqual({gate}, dispatch.required_gates.native_retained)
                with self.assertRaisesRegex(ValueError, "missing executable"):
                    dispatch.required_gates(
                        {}, candidate, ["cmd/baha/app_broker.go"],
                        [gate, suppression], base_sha=base_sha,
                        base_selected=[gate], root=root)
                # The reader is genuinely driven with the verified base SHA + root.
                reader.assert_called_with(base_sha, root=root)
            # The shipped reader through this tampered root resolves no base object:
            # the unresolvable read grants no catalog witness, and the verified plan
            # selection alone keeps the gate required with its concrete native routing
            # — never an erasure, never trust in candidate-side data.
            routed = dispatch.required_gates(
                {}, candidate, ["cmd/baha/app_broker.go"], [gate],
                base_sha=base_sha, base_selected=[gate], root=root)
            self.assertEqual([native_row], routed)
            self.assertEqual({gate}, dispatch.required_gates.native_retained)
            # An unselected catalog ID cannot piggyback on that verified reader path.
            with self.assertRaisesRegex(ValueError, "missing executable"):
                dispatch.required_gates(
                    {}, candidate, ["cmd/baha/app_broker.go"], [suppression],
                    base_sha=base_sha, base_selected=[], root=root)
        # Exact membership semantics, independent of any reader: the verified plan
        # selection is authoritative; a catalog coverage row alone grants nothing.
        self.assertEqual({gate}, dispatch.trusted_base_gates(
            base_coverage=[{"id": gate, "scope": "pr"}], base_selected=[gate]))
        self.assertEqual(set(), dispatch.trusted_base_gates(
            base_coverage=[{"id": gate, "scope": "pr"}], base_selected=set()))
        self.assertEqual({gate}, dispatch.trusted_base_gates(
            base_coverage=[], base_selected=[gate]))
        # A native-path obligation is trusted even where the PR selection does not
        # carry it; a plain release-only coverage row grants nothing on its own.
        native_only = {"id": "native/podman/installation-destroy", "native": True}
        self.assertEqual({native_only["id"]}, dispatch.trusted_base_gates(
            base_coverage=[native_only], base_selected=set()))
        self.assertEqual(set(), dispatch.trusted_base_gates(
            base_coverage=[{"id": gate, "scope": "release-only"}],
            base_selected=set()))
        # r5 retention: a candidate copy of a base-selected ID never subtracts its
        # native retention — the verified plan selection is candidate-immune, so the
        # gate stays trusted even where the candidate re-declares that same ID.
        self.assertEqual({gate}, dispatch.trusted_base_gates(
            candidate_gates={gate}, base_coverage=[], base_selected=[gate]))
        # A candidate-only ID (never base-selected) still subtracts from an empty set.
        self.assertEqual(set(), dispatch.trusted_base_gates(
            candidate_gates={"atomic/other/added"}, base_coverage=[], base_selected=[]))
        # A candidate copy never enlarges trust: it may add nothing new and never
        # removes a trusted-base-selected ID — the r5 additive-only contract.
        self.assertEqual({native_only["id"]}, dispatch.trusted_base_gates(
            candidate_gates={native_only["id"]}, base_coverage=[native_only],
            base_selected=[]))
        # A trusted gate's declaration may never be diverted: an altered candidate
        # copy of a base row fails the verbatim rule instead of stealing the routing.
        base_row = {"id": gate, "runtime": "workflow_job", "paths": ["internal/data/"],
                    "checks": [{"kind": "workflow_job",
                                "target": "candidate_atomic_docker_data_cap"}]}
        altered = {**base_row, "paths": ["cmd/baha/"]}
        with self.assertRaisesRegex(ValueError, "removed or changed"):
            dispatch.required_gates(
                {gate: base_row}, self.load(altered), [], [],
                base_sha=base_sha, base_selected=[gate])
        # Routing rows never duplicate: a selected gate reaches exactly one routing.
        # The r6 fix forces the NATIVE executor witness for a trusted-base-selected
        # gate even when the candidate manifest copies it verbatim (the pre-fix loop
        # returned the candidate copy's target verbatim, so a candidate_* target
        # could steal the native routing). The candidate copy is additive only and
        # never diverts a trusted gate; asserted as an exact native row union.
        declared = self.load(base_row)
        with patch.object(dispatch, "validate_trusted_runtime_candidate_routes"):
            both = dispatch.required_gates(
                {gate: base_row}, declared, [], [gate],
                base_sha=base_sha, base_selected=[gate])
        native_expected = {"id": gate, "runtime": "workflow_job", "paths": [],
                           "checks": [{"kind": "workflow_job",
                                       "target": "pr_runtime_selected"}]}
        self.assertEqual([native_expected], both)
        self.assertEqual({gate}, {row["id"] for row in both})
        self.assertEqual(set(), dispatch.required_gates.native_retained)

    def test_trusted_base_gate_keeps_native_routing_when_the_base_read_is_partial(self):
        # Befund 2 (r4): routing is asserted as concrete executor rows.  A trusted
        # gate reaches its native executor job through the verified inputs, whatever
        # the catalog read yields: with a reachable read it routes from the catalog
        # witness; with an empty (unresolvable) read the verified plan selection is
        # the witness and the native routing still holds.  A selected gate with
        # neither a declaration nor any witness fails closed instead of vanishing.
        candidate = self.load()
        base_sha = "96f18baafd6cf25705a6c6c13324ca5de06324a9"
        gate = "atomic/docker/data-capabilities"
        native_row = {"id": gate, "runtime": "workflow_job", "paths": [],
                      "checks": [{"kind": "workflow_job",
                                  "target": "pr_runtime_selected"}]}
        with patch.object(dispatch, "load_base_coverage",
                          return_value=[{"id": gate, "scope": "pr"}]) as reader:
            routed = dispatch.required_gates(
                {}, candidate, ["cmd/baha/app_broker.go"], [gate],
                base_sha=base_sha, base_selected=[gate])
            for call in reader.call_args_list:
                self.assertEqual((base_sha,), call.args)
                self.assertEqual({"root": None}, call.kwargs)
        self.assertEqual([native_row], routed)
        self.assertEqual({gate}, dispatch.required_gates.native_retained)
        # An empty verified read keeps the plan selection authoritative: the retained
        # gate still reaches its native executor routing, asserted as a concrete row.
        with patch.object(dispatch, "load_base_coverage", return_value=[]):
            routed = dispatch.required_gates(
                {}, candidate, ["cmd/baha/app_broker.go"], [gate],
                base_sha=base_sha, base_selected=[gate])
        self.assertEqual([native_row], routed)
        # A native-path obligation routes through its own native job, trusted even
        # where the PR plan selection does not carry it (the reader is patched to the
        # verified shape so the routing holds in every checkout environment).
        native_id = "native/podman/installation-destroy"
        with patch.object(dispatch, "load_base_coverage",
                          return_value=[{"id": native_id, "native": True}]):
            rows = dispatch.required_gates(
                {}, candidate, ["cmd/baha/app_broker.go"], [native_id],
                base_sha=base_sha, base_selected=[])
        self.assertEqual([{"id": native_id, "runtime": "workflow_job", "paths": [],
                           "checks": [{"kind": "workflow_job",
                                       "target": "pr_native_selected"}]}], rows)
        self.assertEqual({native_id}, dispatch.required_gates.native_retained)
        # A selected gate with neither a declaration nor any witness fails closed:
        # nothing vanishes silently between the two routings.
        with self.assertRaisesRegex(ValueError, "missing executable"):
            dispatch.required_gates(
                {}, candidate, ["cmd/baha/app_broker.go"], ["ci/unwitnessed-gate"],
                base_sha=base_sha, base_selected=[])

    def test_r5_candidate_manifest_line_never_withdraws_native_retention(self):
        # Befund (r5 retention contract): a candidate-manifest line for a base-selected
        # ID must NOT remove that ID\x27s native required/executor routing — the fix
        # contract is additive-only.  This is an isolated trusted_base_gates() test of
        # the exact subtraction bug, not an isinstance/[] bare assertion.
        gate = "atomic/retained/native-cap"
        base_selected = [gate]
        # A candidate re-declaration of a base-selected ID keeps it trusted.
        self.assertEqual(
            {gate},
            dispatch.trusted_base_gates(
                candidate_gates={gate}, base_coverage=[], base_selected=base_selected),
        )
        # And required_gates() keeps the retained set exact even when the candidate
        # manifest carries that very ID (the r4 regression asserted the subtraction).
        base_row = {"id": gate, "runtime": "workflow_job", "paths": [],
                    "checks": [{"kind": "workflow_job",
                                "target": "pr_native_selected"}]}
        candidate = {gate: dict(base_row)}
        routed = dispatch.required_gates({}, candidate,
                                         ["scripts/pr-candidate-gate-checks.json"],
                                         [gate], base_sha="", base_selected=base_selected)
        # Exact routing rows (not isinstance): the gate still reaches a native
        # executor witness. The r6 fix forces the NATIVE route for every
        # trusted-base-selected ID regardless of the candidate copy: this
        # plan-selected gate is not a native_path obligation, so it routes to
        # pr_runtime_selected (the r5 comment's "native-path obligation" wording was
        # describing the pre-fix copy's own target, now corrected by the r6 fix).
        self.assertEqual([gate], [row["id"] for row in routed])
        self.assertEqual("pr_runtime_selected", routed[0]["checks"][0]["target"])
        self.assertEqual({gate}, {row["id"] for row in routed})
        # The trusted base plan keeps the gate required: no vanish between routings.
        # With a catalog unreadable (empty read) the verified plan selection alone
        # keeps the gate required AND executed — the r5 retention in shallow CI.
        base_selected2 = "atomic/retained/native-cap2"
        with patch.object(dispatch, "load_base_coverage", return_value=[]):
            rows = dispatch.required_gates({}, {},
                                           ["scripts/pr-candidate-gate-checks.json"],
                                           [base_selected2], base_sha="deadbeef",
                                           base_selected=[base_selected2])
        self.assertEqual({base_selected2}, {row["id"] for row in rows})
        self.assertIn(rows[0]["checks"][0]["target"],
                      {"pr_native_selected", "pr_runtime_selected"})

    def test_r6_diverted_candidate_route_never_beats_native_routing(self):
        # Befund (r6 contract, dispatch.py:205-209): the NATIVE route wins ALWAYS for
        # trusted-base-selected IDs. A candidate manifest line that copies a
        # base-selected ID with its own valid candidate_* workflow job target is
        # additive only — it must be forced back onto the native executor witness,
        # never return the diverted target. This is the missing regression the r5
        # verdict left out: the r5 test set its candidate row back to
        # pr_native_selected, so it never exercised a *diverted* candidate route.
        # Pre-fix this is red (the diverted target wins); the isolated repro
        # .evidence/w503/scripts/r5-bug-repro.py proves exactly that.
        gate = "atomic/docker/retained-capability"
        diverted = {"id": gate, "runtime": "workflow_job", "paths": ["internal/data/"],
                    "checks": [{"kind": "workflow_job",
                                "target": "candidate_atomic_docker_data_cap"}]}
        candidate = {gate: dict(diverted)}
        routed = dispatch.required_gates({}, candidate,
                                         ["scripts/pr-candidate-gate-checks.json"],
                                         [gate], base_sha="", base_selected=[gate])
        # Exact routing row, concrete (not isinstance/[]): the diverted candidate
        # target is forced onto the native executor witness, never returned —
        # this plan-selected gate is not a native_path obligation, so it routes to
        # pr_runtime_selected. The point is the candidate_* target is never returned.
        self.assertNotEqual("candidate_atomic_docker_data_cap",
                            routed[0]["checks"][0]["target"])
        self.assertEqual("pr_runtime_selected", routed[0]["checks"][0]["target"])
        self.assertEqual([gate], [row["id"] for row in routed])
        # With the candidate re-declaration present, native_retained subtracts it
        # (it is routed via the forced native row above, not the empty-set path);
        # the r5 undeclared case still names it native-routed.
        self.assertEqual(set(), dispatch.required_gates.native_retained)
        # And a native_path obligation copies its own pr_native_selected witness.
        native_gate = "atomic/docker/retained-native-capability"
        native_row = {"id": native_gate, "runtime": "workflow_job", "paths": [
            "internal/data/"], "checks": [{"kind": "workflow_job",
            "target": "candidate_native_diverted"}]}
        with patch.object(dispatch, "load_base_coverage",
                          return_value=[{"id": native_gate, "native": True}]):
            routed2 = dispatch.required_gates(
                {}, {native_gate: dict(native_row)},
                ["scripts/pr-candidate-gate-checks.json"], [native_gate],
                base_sha="deadbeef", base_selected=[native_gate])
        self.assertEqual("pr_native_selected", routed2[0]["checks"][0]["target"])

    def test_real_candidate_only_gate_still_selects_from_valid_declaration(self):
        row = {"id": "atomic/podman/new-capability", "runtime": "workflow_job",
               "paths": ["internal/data/"],
               "checks": [{"kind": "workflow_job", "target": "candidate_atomic_podman_data_cap"}]}
        candidate = self.load(row)
        selected = dispatch.required_gates({}, candidate, ["internal/data/x.go"], ["atomic/podman/new-capability"])
        self.assertEqual([row], selected)

    def test_new_gate_declaration_is_executed_on_manifest_change(self):
        row = {"id": "new-runtime-regression", "runtime": "workflow_job",
               "paths": ["cmd/baha/remote.go"],
               "checks": [{"kind": "workflow_job",
                           "target": "candidate_remote_consent_docker"}]}
        candidate = self.load(row)
        selected = dispatch.required_gates({}, candidate, [dispatch.MANIFEST], [])
        self.assertEqual([row], selected)
        self.assertEqual("candidate_remote_consent_docker",
                         selected[0]["checks"][0]["target"])

    def test_trusted_broker_gate_runs_on_bootstrap_and_its_exact_source_paths(self):
        path = Path(__file__).resolve().parent / "pr-candidate-gate-checks.json"
        rows = json.loads(path.read_text())["gates"]
        dispatch.load_manifest(path.read_text())
        candidate_route_ids = set(dispatch.TRUSTED_RUNTIME_CANDIDATE_ROUTES)
        manifest = self.load(*[
            row for row in rows if row["id"] not in candidate_route_ids])
        row = manifest["cli/broker-build-identity-focused"]
        names = {check["name"] for check in row["checks"]}
        self.assertEqual({
            "TestVerifyRuntimeBrokerBuildIdentity",
            "TestRuntimeBrokerBuildIdentityMismatchReportsTrueRuntimeVersion",
        }, names)
        bootstrap = dispatch.required_gates({}, manifest, [dispatch.MANIFEST], [])
        self.assertIn(row, bootstrap)
        changed = dispatch.required_gates(
            manifest, manifest, ["cmd/baha/app_broker.go"], [])
        self.assertEqual([row], changed)

    def test_remote_consent_jobs_execute_setup_contract(self):
        root = Path(__file__).resolve().parent.parent
        workflow = (root / ".github/workflows/ci.yml").read_text()
        runtime_setup_path = root / "scripts/ci-pr-remote-consent-runtime.sh"
        runtime_setup = runtime_setup_path.read_text()
        core_runtime_setup = (root / "scripts/ci-core-rootless-runtime.sh").read_text()
        syntax = subprocess.run(
            ["bash", "-n", str(runtime_setup_path)], cwd=root,
            text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=False)
        self.assertEqual(0, syntax.returncode, syntax.stdout)
        for contract in (
            "set -euo pipefail",
            'case "$runtime" in docker|podman)',
            'test "${BASEHARBOR_TEST_RUNTIME:-}" = "$runtime"',
            "source scripts/ci-core-rootless-runtime.sh",
            '"${XDG_RUNTIME_DIR:?rootless setup did not export XDG_RUNTIME_DIR}"',
            '"${DBUS_SESSION_BUS_ADDRESS:?rootless setup did not export DBUS_SESSION_BUS_ADDRESS}"',
            '"${DOCKER_HOST:?rootless setup did not export DOCKER_HOST}"',
            "unset DOCKER_CONTEXT",
            "go build -trimpath -o",
            '"$runtime" pull docker.io/library/alpine:3.23',
            '"$runtime" image inspect docker.io/library/alpine:3.23',
            r"^docker\.io/library/alpine@sha256:[0-9a-f]{64}$",
            'BASEHARBOR_TEST_CONNECTOR_BIN=$binary',
            'BASEHARBOR_CONNECTOR_RUNTIME_IMAGE=$image',
        ):
            self.assertIn(contract, runtime_setup)
        self.assertIn('export DOCKER_HOST="unix:///var/run/docker.sock"', core_runtime_setup)
        self.assertIn('printf \'DOCKER_HOST=%s\\nDOCKER_CONTEXT=\\n\' "$DOCKER_HOST"',
                      core_runtime_setup)
        manifest = dispatch.load_manifest(
            (root / "scripts/pr-candidate-gate-checks.json").read_text())
        self.assertIn("scripts/ci-core-rootless-runtime.sh",
                      manifest["ci/remote-consent-runtime-setup-contract"]["paths"])
        for runtime in ("docker", "podman"):
            target = f"candidate_remote_consent_{runtime}"
            match = re.search(
                rf"(?ms)^  {re.escape(target)}:\n(.*?)(?=^  [a-z][a-z0-9_]*:\n|\Z)",
                workflow)
            self.assertIsNotNone(match, f"missing fixed workflow job {target}")
            job = match.group(1)
            self.assertIn(f"Candidate gate · {target}", job)
            self.assertIn("needs: pr_candidate_advisory", job)
            self.assertIn(f"'{target}'", job)
            self.assertIn("workflow_jobs || '[]'", job)
            self.assertIn("ref: ${{ github.sha }}", job)
            self.assertIn("repository: mcpdev80/baseharbor-node-connector", job)
            self.assertIn("ref: 365094890c091fbf627c9d71c94e44751018e6e9", job)
            self.assertIn("name: Run candidate gate", job)
            self.assertIn("TestRemoteApplyCandidateConsentConnectorRuntime", job)
            self.assertIn('"run", "pass"', job)
            self.assertIn('"skip" in actions', job)
            self.assertIn("if: always()", job)
            self.assertIn(f"bash scripts/ci-runtime-reset.sh {runtime}", job)
            self.assertIn(f"BASEHARBOR_TEST_RUNTIME: {runtime}", job)
            self.assertIn(f"BASEHARBOR_CONNECTOR_RUNTIME_KIND: {runtime}", job)
            self.assertIn(f"run: bash scripts/ci-pr-remote-consent-runtime.sh {runtime}", job)
            self.assertIn("BASEHARBOR_REMOTE_APPLY_CONSENT_ACCEPTANCE: \"true\"", job)
        self.assertIn("@sha256:", runtime_setup)
        self.assertIn("remote-consent-created-quadlet-dir", runtime_setup)
        self.assertIn('rmdir "$XDG_RUNTIME_DIR/containers/systemd"', workflow)

    def test_remote_consent_setup_executes_with_pinned_inputs(self):
        root = Path(__file__).resolve().parent.parent
        helper = root / "scripts/ci-pr-remote-consent-runtime.sh"
        core_setup = root / "scripts/ci-core-rootless-runtime.sh"
        image_cache = root / "scripts/ci-public-image-cache.py"
        digest = "docker.io/library/alpine@sha256:" + "a" * 64
        with tempfile.TemporaryDirectory(prefix="remote-consent-setup-") as temporary:
            base = Path(temporary)
            tools = base / "tools"
            tools.mkdir()
            scripts = base / "scripts"
            scripts.mkdir()
            (scripts / "ci-pr-remote-consent-runtime.sh").write_text(helper.read_text())
            (scripts / "ci-core-rootless-runtime.sh").write_text(core_setup.read_text())
            (scripts / "ci-public-image-cache.py").write_text(image_cache.read_text())
            call_log = base / "calls.log"
            fake_tool = (
                "#!/bin/bash\n"
                "set -euo pipefail\n"
                "tool=${0##*/}\n"
                "printf '%s %s XDG=%s DBUS=%s DOCKER_HOST=%s DOCKER_CONTEXT=%s\\n' "
                '"$tool" "$*" "${XDG_RUNTIME_DIR-}" "${DBUS_SESSION_BUS_ADDRESS-}" '
                '"${DOCKER_HOST-}" "${DOCKER_CONTEXT-<unset>}" >> "$CALL_LOG"\n'
                'case "$tool" in\n'
                "  id)\n"
                '    if [[ "${1-}" == -u ]]; then echo "$MOCK_UID"; else echo runner; fi\n'
                "    ;;\n"
                "  getent) echo 'systemd-journal:x:999:runner' ;;\n"
                "  python3)\n"
                '    if [[ "${1-}" == *ci-public-image-cache.py ]]; then\n'
                '      while (($#)); do if [[ "$1" == --endpoint-file ]]; then shift; printf "http://127.0.0.1:12345\\n" > "$1"; break; fi; shift; done\n'
                "    else cat >/dev/null; fi\n"
                "    ;;\n"
                "  go)\n"
                '    while (($#)); do if [[ "$1" == -o ]]; then shift; : > "$1"; exit 0; fi; shift; done\n'
                "    echo 'go invocation lacked output path' >&2; exit 2\n"
                "    ;;\n"
                "  docker|podman) : ;;\n"
                "  sudo|apt-get|loginctl|sysctl|dockerd-rootless-setuptool.sh) : ;;\n"
                "  *) echo \"unexpected command: $tool\" >&2; exit 127 ;;\n"
                "esac\n")
            for executable in ("id", "getent", "python3", "go", "docker", "podman",
                               "sudo", "apt-get", "loginctl", "sysctl",
                               "dockerd-rootless-setuptool.sh"):
                path = tools / executable
                path.write_text(fake_tool)
                path.chmod(0o755)
            runtime_tool = (
                "#!/bin/bash\n"
                "set -euo pipefail\n"
                'printf "%s %s XDG=%s DBUS=%s DOCKER_HOST=%s DOCKER_CONTEXT=%s\\n" '
                '"${0##*/}" "$*" "${XDG_RUNTIME_DIR-}" "${DBUS_SESSION_BUS_ADDRESS-}" '
                '"${DOCKER_HOST-}" "${DOCKER_CONTEXT-<unset>}" >> "$CALL_LOG"\n'
                'if [[ "${1-}" == pull && "${2-}" == docker.io/library/alpine:3.23 ]]; then exit 0; fi\n'
                'if [[ "${1-}" == image && "${2-}" == inspect ]]; then\n'
                f"  echo '{digest}'; exit 0;\n"
                "fi\n"
                'if [[ "${1-}" == context && "${2-}" == use && "${3-}" == default ]]; then exit 0; fi\n'
                'if [[ "${1-}" == info ]]; then echo true; exit 0; fi\n'
                'echo "unexpected runtime arguments: ${0##*/} $*" >&2; exit 2\n')
            for executable in ("docker", "podman"):
                (tools / executable).write_text(runtime_tool)
                (tools / executable).chmod(0o755)
            (tools / "dockerd-rootless-setuptool.sh").write_text(
                "#!/bin/bash\nexit 0\n")
            (tools / "dockerd-rootless-setuptool.sh").chmod(0o755)

            for runtime in ("docker", "podman"):
                run_root = base / runtime
                workspace = run_root / "workspace"
                (workspace / "candidate-consent-connector").mkdir(parents=True)
                runner_temp = run_root / "runner-temp"
                runner_temp.mkdir(parents=True)
                github_env = run_root / "github-env"
                summary = run_root / "summary"
                home = run_root / "home"
                home.mkdir()
                mock_uid = 50000 + os.getpid() % 10000
                while Path(f"/run/user/{mock_uid}/containers/systemd").exists():
                    mock_uid += 1
                environment = os.environ.copy()
                environment.update({
                    "PATH": str(tools) + os.pathsep + environment["PATH"],
                    "BASEHARBOR_TEST_RUNTIME": runtime,
                    "GITHUB_WORKSPACE": str(workspace),
                    "RUNNER_TEMP": str(runner_temp),
                    "GITHUB_ENV": str(github_env),
                    "GITHUB_STEP_SUMMARY": str(summary),
                    "CALL_LOG": str(call_log),
                    "HOME": str(home),
                    "MOCK_UID": str(mock_uid),
                })
                for name in ("XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "DOCKER_HOST"):
                    environment.pop(name, None)
                environment["DOCKER_CONTEXT"] = "unexpected-context"
                result = subprocess.run(
                    ["/bin/bash", str(scripts / "ci-pr-remote-consent-runtime.sh"), runtime], cwd=base, env=environment,
                    text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                    check=False, timeout=30)
                self.assertEqual(0, result.returncode, result.stdout)
                self.assertTrue((runner_temp / "baseharbor-node-connector").is_file())
                exported = github_env.read_text()
                self.assertIn(f"BASEHARBOR_TEST_CONNECTOR_BIN={runner_temp}/baseharbor-node-connector", exported)
                self.assertIn(f"BASEHARBOR_CONNECTOR_RUNTIME_IMAGE={digest}", exported)
                self.assertIn(digest, summary.read_text())
                expected_host = (f"unix:///run/user/{mock_uid}/docker.sock" if runtime == "docker"
                                 else "unix:///var/run/docker.sock")
                calls = call_log.read_text()
                self.assertIn(f" DOCKER_HOST={expected_host} DOCKER_CONTEXT=<unset>", calls)
                self.assertIn(f" XDG=/run/user/{mock_uid} DBUS=unix:path=/run/user/{mock_uid}/bus", calls)
                self.assertRegex(calls, rf"(?m)^{runtime} pull docker.io/library/alpine:3\.23 XDG=/run/user/{mock_uid} DBUS=unix:path=/run/user/{mock_uid}/bus DOCKER_HOST={re.escape(expected_host)} DOCKER_CONTEXT=<unset>$")
                marker = runner_temp / "remote-consent-created-quadlet-dir"
                self.assertEqual(runtime == "podman", marker.exists())
            calls = call_log.read_text()
            self.assertEqual(2, calls.count("go build -trimpath -o"))
            self.assertEqual(4, calls.count("docker.io/library/alpine:3.23"))
            self.assertEqual(2, calls.count("image inspect docker.io/library/alpine:3.23"))

    def test_native_candidate_sources_route_to_existing_runtime_gate(self):
        root = Path(__file__).resolve().parent.parent
        manifest_text = (root / "scripts/pr-candidate-gate-checks.json").read_text()
        manifest_rows = json.loads(manifest_text)["gates"]
        dispatch.load_manifest(manifest_text)
        route_rows = [
            {"id": "atomic/docker/data-capabilities", "runtime": "workflow_job",
             "paths": ["cmd/baha/app_workload.go",
                       "cmd/baha/app_workload_runtime_identity_fallback_test.go",
                       "internal/machinehttp/source_transfer_test.go"],
             "checks": [{"kind": "workflow_job",
                         "target": "candidate_docker_data_capabilities"}]},
            {"id": "atomic/podman/data-capabilities", "runtime": "workflow_job",
             "paths": ["internal/cli/cli.go", "internal/cli/help_surface_test.go",
                       "internal/machinehttp/source_transfer_test.go"],
             "checks": [{"kind": "workflow_job",
                         "target": "candidate_podman_data_capabilities"}]},
            {"id": "atomic/podman/lifecycle", "runtime": "workflow_job",
             "paths": ["internal/runtimeresourceapi/handler.go"],
             "checks": [{"kind": "workflow_job",
                         "target": "candidate_podman_lifecycle_gate"}]},
        ]
        candidate_route_ids = set(dispatch.TRUSTED_RUNTIME_CANDIDATE_ROUTES)
        base_manifest = self.load(*[
            row for row in manifest_rows if row["id"] not in candidate_route_ids])

        # Keep the checked-in candidate declarations as-is. The fixture still
        # covers routes not yet declared in the manifest, while asserting that
        # any declarations already present match the fixed route exactly.
        def fixture_manifest(overrides=None):
            rows_by_id = {row["id"]: row for row in manifest_rows}
            overrides = overrides or {}
            for route_row in route_rows:
                gate_id = route_row["id"]
                candidate_row = overrides.get(gate_id, route_row)
                if gate_id in rows_by_id:
                    if gate_id not in overrides:
                        self.assertEqual(route_row, rows_by_id[gate_id])
                    else:
                        rows_by_id[gate_id] = candidate_row
                else:
                    rows_by_id[gate_id] = candidate_row
            return self.load(*rows_by_id.values())

        manifest = fixture_manifest()
        trusted_coverage = [{"id": row["id"], "scope": "pr"} for row in route_rows]
        cases = [
            ("#1874", "atomic/podman/data-capabilities",
             ["internal/cli/cli.go", "internal/cli/help_surface_test.go"],
             ["candidate_podman_data_capabilities"], "podman", "data-capabilities"),
            ("#1877", "atomic/docker/data-capabilities",
             ["cmd/baha/app_workload.go",
              "cmd/baha/app_workload_runtime_identity_fallback_test.go"],
             ["candidate_docker_data_capabilities"], "docker", "data-capabilities"),
            ("#1879", "atomic/docker/data-capabilities",
             ["internal/machinehttp/source_transfer_test.go"],
             ["candidate_docker_data_capabilities",
              "candidate_podman_data_capabilities"], "docker", "data-capabilities"),
            ("#1879", "atomic/podman/data-capabilities",
             ["internal/machinehttp/source_transfer_test.go"],
             ["candidate_docker_data_capabilities",
              "candidate_podman_data_capabilities"], "podman", "data-capabilities"),
        ]
        workflow = (root / ".github/workflows/ci.yml").read_text()
        base_sha = "a" * 40
        target_gates = {
            "candidate_docker_data_capabilities": "atomic/docker/data-capabilities",
            "candidate_podman_data_capabilities": "atomic/podman/data-capabilities",
            "candidate_podman_lifecycle_gate": "atomic/podman/lifecycle",
        }
        with patch.object(dispatch, "load_base_coverage", return_value=trusted_coverage), \
                patch.object(dispatch, "load_base_workflow", return_value=workflow), \
                patch.object(dispatch, "load_base_file",
                             side_effect=lambda _sha, path, root=None:
                             (Path(__file__).resolve().parent.parent / path).read_bytes()):
            # Phase one: the workflow/dispatcher revision does not change the
            # manifest, so the trusted old dispatcher can only select the existing
            # same-PR contract job through the changed CI paths.
            first_phase = dispatch.required_gates(
                base_manifest, base_manifest,
                [".github/workflows/ci.yml", "scripts/pr-candidate-gate-dispatch.py",
                 "scripts/test_pr_candidate_advisory.py"], [],
                base_sha=base_sha, root=root)
            self.assertEqual({"ci/same-pr-gate-contract"},
                             {row["id"] for row in first_phase})

            # Phase two: adding only the three executor declarations performs the
            # same-PR contract/bootstrap, never all three native runtime jobs.
            manifest_bootstrap = dispatch.required_gates(
                base_manifest, manifest, [dispatch.MANIFEST], [],
                base_sha=base_sha, root=root)
            self.assertEqual({"ci/same-pr-gate-contract"},
                             {row["id"] for row in manifest_bootstrap})
            verified_route = dispatch.required_gates(
                base_manifest, manifest,
                [dispatch.MANIFEST, "internal/cli/cli.go"],
                ["atomic/podman/data-capabilities"], base_sha=base_sha,
                base_selected=[], root=root)
            self.assertEqual({"ci/same-pr-gate-contract",
                              "atomic/podman/data-capabilities"},
                             {row["id"] for row in verified_route})
            self.assertIn("candidate_podman_data_capabilities",
                          {check["target"] for row in verified_route
                           for check in row["checks"]})

            # Candidate-authored paths and targets cannot redefine a declared
            # route, even before its product path selects execution.
            wrong_paths = dict(route_rows[0], paths=["README.md"])
            with self.assertRaisesRegex(ValueError, "does not match trusted executor"):
                dispatch.required_gates(
                    base_manifest, fixture_manifest({wrong_paths["id"]: wrong_paths}),
                    [dispatch.MANIFEST], [], base_sha=base_sha, root=root)
            missing_job = workflow.replace(
                dispatch.workflow_job_block(
                    workflow, "candidate_podman_data_capabilities"), "")
            with patch.object(dispatch, "load_base_workflow", return_value=missing_job):
                with self.assertRaisesRegex(ValueError, "absent or differs from trusted Base"):
                    dispatch.required_gates(
                        base_manifest, manifest, [dispatch.MANIFEST], [],
                        base_sha=base_sha, root=root)
            with tempfile.TemporaryDirectory(prefix="candidate-workflow-drift-") as temporary:
                candidate_root = Path(temporary)
                workflow_path = candidate_root / ".github/workflows/ci.yml"
                workflow_path.parent.mkdir(parents=True)
                workflow_path.write_text(missing_job)
                trusted_root = Path(__file__).resolve().parent.parent
                for path in dispatch.TRUSTED_RUNTIME_EXECUTABLES:
                    destination = candidate_root / path
                    destination.parent.mkdir(parents=True, exist_ok=True)
                    destination.write_bytes((trusted_root / path).read_bytes())
                with patch.object(dispatch, "load_base_workflow", return_value=workflow):
                    dispatch.required_gates(
                        base_manifest, manifest, [dispatch.MANIFEST], [],
                        base_sha=base_sha, root=candidate_root)
                    with self.assertRaisesRegex(ValueError, "selected candidate runtime executor"):
                        dispatch.required_gates(
                            base_manifest, manifest, ["internal/cli/cli.go"],
                            ["atomic/podman/data-capabilities"],
                            base_sha=base_sha, root=candidate_root)

            # Manifest declaration alone must not lock changed helper bytes or
            # prerequisite blocks. The same edits fail once that fixed route runs.
            trusted_root = Path(__file__).resolve().parent.parent
            with tempfile.TemporaryDirectory(prefix="candidate-unselected-runtime-") as temporary:
                candidate_root = Path(temporary)
                workflow_path = candidate_root / ".github/workflows/ci.yml"
                workflow_path.parent.mkdir(parents=True)
                workflow_path.write_text(workflow)
                for path in dispatch.TRUSTED_RUNTIME_EXECUTABLES:
                    destination = candidate_root / path
                    destination.parent.mkdir(parents=True, exist_ok=True)
                    destination.write_bytes((trusted_root / path).read_bytes())
                helper = candidate_root / "scripts/ci-runtime-reset.sh"
                helper.write_bytes(helper.read_bytes() + b"\n# unselected helper change\n")
                with patch.object(dispatch, "load_base_coverage", return_value=trusted_coverage), \
                        patch.object(dispatch, "load_base_workflow", return_value=workflow), \
                        patch.object(dispatch, "load_base_file",
                                     side_effect=lambda _sha, path, root=None:
                                     (trusted_root / path).read_bytes()):
                    self.assertEqual({"ci/same-pr-gate-contract"}, {
                        row["id"] for row in dispatch.required_gates(
                            base_manifest, manifest, [dispatch.MANIFEST], [],
                            base_sha=base_sha, root=candidate_root)})
                    with self.assertRaisesRegex(
                            ValueError, "candidate runtime executable differs"):
                        dispatch.required_gates(
                            base_manifest, manifest, ["internal/cli/cli.go"],
                            ["atomic/podman/data-capabilities"],
                            base_sha=base_sha, root=candidate_root)

            # Bind exact artifact/pin-producing job definitions and the runner
            # isolation contract only when the fixed route is selected.
            prerequisite_mutations = {
                "pr_candidate": ('          out="$RUNNER_TEMP/pr-exact-candidate"',
                                 '          out="$RUNNER_TEMP/other-candidate"'),
                "pr_demo_pin": ('          git clone --filter=blob:none --no-checkout',
                                '          git clone --filter=tree:0 --no-checkout'),
                "pr_runner_interface": (
                    "          python3 -m unittest discover -s scripts -p test_pr_runner_isolation.py -v",
                    "          python3 -m unittest discover -s scripts -p test_pr_planner.py -v"),
            }
            for job_name, (before, after) in prerequisite_mutations.items():
                with self.subTest(mutated_prerequisite=job_name), \
                        tempfile.TemporaryDirectory(prefix="candidate-prerequisite-drift-") as temporary:
                    candidate_root = Path(temporary)
                    workflow_path = candidate_root / ".github/workflows/ci.yml"
                    workflow_path.parent.mkdir(parents=True)
                    job = dispatch.workflow_job_block(workflow, job_name)
                    self.assertIn(before, job)
                    mutated_job = job.replace(before, after, 1)
                    workflow_path.write_text(workflow.replace(job, mutated_job, 1))
                    for path in dispatch.TRUSTED_RUNTIME_EXECUTABLES:
                        destination = candidate_root / path
                        destination.parent.mkdir(parents=True, exist_ok=True)
                        destination.write_bytes((trusted_root / path).read_bytes())
                    with patch.object(dispatch, "load_base_coverage", return_value=trusted_coverage), \
                            patch.object(dispatch, "load_base_workflow", return_value=workflow), \
                            patch.object(dispatch, "load_base_file",
                                         side_effect=lambda _sha, path, root=None:
                                         (trusted_root / path).read_bytes()):
                        self.assertEqual({"ci/same-pr-gate-contract"}, {
                            row["id"] for row in dispatch.required_gates(
                                base_manifest, manifest, [dispatch.MANIFEST], [],
                                base_sha=base_sha, root=candidate_root)})
                        with self.assertRaisesRegex(
                                ValueError, "selected candidate route"):
                            dispatch.required_gates(
                                base_manifest, manifest, ["internal/cli/cli.go"],
                                ["atomic/podman/data-capabilities"],
                                base_sha=base_sha, root=candidate_root)

        for pr, gate, paths, targets, runtime, native_gate in cases:
            with self.subTest(pr=pr, gate=gate):
                with patch.object(dispatch, "load_base_coverage", return_value=trusted_coverage), \
                        patch.object(dispatch, "load_base_workflow", return_value=workflow), \
                        patch.object(dispatch, "load_base_file",
                                     side_effect=lambda _sha, path, root=None:
                                     (Path(__file__).resolve().parent.parent / path).read_bytes()):
                    # Once the mappings are in trusted Base, only the matching real
                    # source paths select their existing executable wrapper.
                    routed = dispatch.required_gates(
                        manifest, manifest, paths, [], base_sha=base_sha, root=root)
                    self.assertEqual(set(targets), {row["checks"][0]["target"] for row in routed})
                    # A verified normal runtime-plan selection retains the existing
                    # native executor route; it cannot be diverted through candidate.
                    selected = dispatch.required_gates(
                        manifest, manifest, paths,
                        [target_gates[target] for target in targets], base_sha=base_sha,
                        base_selected=[target_gates[target] for target in targets], root=root)
                    self.assertEqual({"pr_runtime_selected"},
                                     {row["checks"][0]["target"] for row in selected})
        for target, runtime, native_gate in (
                ("candidate_docker_data_capabilities", "docker", "data-capabilities"),
                ("candidate_podman_data_capabilities", "podman", "data-capabilities"),
                ("candidate_podman_lifecycle_gate", "podman", "lifecycle")):
            match = re.search(
                rf"(?ms)^  {re.escape(target)}:\n(.*?)(?=^  [a-z][a-z0-9_]*:\n|\Z)",
                workflow)
            self.assertIsNotNone(match, target)
            job = match.group(1)
            self.assertIn("uses: ./.github/workflows/pre-release-runtime-suite.yml", job)
            self.assertIn("ref: ${{ github.sha }}", job)
            self.assertIn(f"runtime: {runtime}", job)
            self.assertIn(f"gate: {native_gate}", job)
            self.assertIn("candidate_artifact: pr-exact-candidate-", job)

        # #1901's known product paths remain unclassified and cannot activate any
        # runtime wrapper by themselves.
        with patch.object(dispatch, "load_base_coverage", return_value=trusted_coverage), \
                patch.object(dispatch, "load_base_workflow", return_value=workflow), \
                patch.object(dispatch, "load_base_file",
                             side_effect=lambda _sha, path, root=None:
                             (Path(__file__).resolve().parent.parent / path).read_bytes()):
            self.assertEqual([], dispatch.required_gates(
                manifest, manifest,
                ["internal/application/backup_metadata.go",
                 "internal/application/recovery_metadata.go",
                 "internal/capability/registry.go"], [],
                base_sha=base_sha, root=root))
        self.assertEqual([], dispatch.required_gates(
            base_manifest, base_manifest, ["README.md"], []))

    def test_native_candidate_route_bootstraps_only_bound_prerequisites(self):
        workflow = (Path(__file__).resolve().parent.parent /
                    ".github/workflows/ci.yml").read_text()

        def job_block(name):
            match = re.search(
                rf"(?ms)^  {re.escape(name)}:\n(.*?)(?=^  [a-z][a-z0-9_]*:\n|\Z)",
                workflow)
            self.assertIsNotNone(match, f"missing workflow job {name}")
            return match.group(1)

        advisory = job_block("pr_candidate_advisory")
        self.assertIn("native_route_required:", advisory)
        native_route_output = next(
            line for line in advisory.splitlines() if "native_route_required:" in line)
        self.assertIn("candidate_docker_data_capabilities", native_route_output)
        self.assertIn("candidate_podman_data_capabilities", native_route_output)
        self.assertIn("candidate_podman_lifecycle_gate", native_route_output)
        self.assertNotIn("candidate_same_pr_gate_contract", native_route_output)

        for name in ("pr_runner_interface", "pr_candidate", "pr_demo_pin"):
            with self.subTest(job=name):
                job = job_block(name)
                self.assertIn("needs: [pr_plan, pr_candidate_advisory]", job)
                self.assertIn("if: always()", job)
                self.assertIn("needs.pr_plan.result == 'success'", job)
                self.assertIn("needs.pr_plan.outputs.runtime_required == 'true'", job)
                self.assertIn("needs.pr_candidate_advisory.result == 'success'", job)
                self.assertIn(
                    "needs.pr_candidate_advisory.outputs.native_route_required == 'true'",
                    job)
                self.assertNotIn("candidate_advisory_required", job)

        candidate = job_block("pr_candidate")
        self.assertIn("github.event.pull_request.user.id == github.event.repository.owner.id",
                      candidate)
        self.assertIn("github.event.pull_request.head.repo.id == github.event.repository.id",
                      candidate)

        for name, target in (
                ("candidate_docker_data_capabilities",
                 "candidate_docker_data_capabilities"),
                ("candidate_podman_lifecycle_gate",
                 "candidate_podman_lifecycle_gate"),
                ("candidate_podman_data_capabilities",
                 "candidate_podman_data_capabilities")):
            with self.subTest(candidate_gate=name):
                job = job_block(name)
                for prerequisite in ("pr_plan", "pr_candidate", "pr_demo_pin",
                                     "pr_runner_interface", "pr_candidate_advisory"):
                    self.assertIn(f"needs.{prerequisite}.result == 'success'", job)
                self.assertIn(f"'{target}'", job)
                self.assertIn("demo_ref: ${{ needs.pr_demo_pin.outputs.demo_ref }}", job)
                self.assertIn("ref: ${{ github.sha }}", job)
                self.assertIn("candidate_artifact: pr-exact-candidate-", job)
                self.assertNotIn("pr_consumer_pins", job)

        suite = (Path(__file__).resolve().parent.parent /
                 ".github/workflows/pre-release-runtime-suite.yml").read_text()
        self.assertIn("steps.runtime_gate.outcome", suite)
        self.assertIn("steps.integration_gate.outcome", suite)
        self.assertIn('test "$INTEGRATION_GATE_OUTCOME" = success', suite)
        self.assertLess(suite.index("id: integration_gate"),
                        suite.index("name: Require candidate gate execution"))
        self.assertIn("test \"$RUNTIME_GATE_OUTCOME\" = success", suite)
        self.assertIn("test -z \"$REUSED_RUN\"", suite)

    @staticmethod
    def _candidate_finalizer_script():
        workflow = (Path(__file__).resolve().parent.parent /
                    ".github/workflows/ci.yml").read_text()
        match = re.search(
            r"(?ms)^  pr_candidate_workflows:\n(.*?)(?=^  [a-z][a-z0-9_]*:\n|\Z)",
            workflow)
        assert match is not None
        finalizer = match.group(1)
        assert "        run: |\n" in finalizer
        script = finalizer.split("        run: |\n", 1)[1]
        script = "\n".join(
            line[10:] if line.startswith(" " * 10) else line
            for line in script.splitlines())
        return script.replace("sleep 10", ":")

    def test_candidate_workflow_finalizer_is_fail_closed_for_exact_head(self):
        workflow = (Path(__file__).resolve().parent.parent /
                    ".github/workflows/ci.yml").read_text()
        match = re.search(
            r"(?ms)^  pr_candidate_workflows:\n(.*?)(?=^  [a-z][a-z0-9_]*:\n|\Z)",
            workflow)
        self.assertIsNotNone(match)
        finalizer = match.group(1)
        self.assertIn("timeout-minutes: 30", finalizer)
        self.assertIn("EXPECTED_HEAD: ${{ github.event.pull_request.head.sha }}", finalizer)
        self.assertIn('select(.name == ("Candidate gate · " + $id)', finalizer)
        self.assertIn('startswith("Candidate gate · " + $id + " / ")', finalizer)
        self.assertIn('select(.name == "Run candidate gate" or', finalizer)
        self.assertIn('.name == "Run runtime gate")', finalizer)
        self.assertIn("for _ in $(seq 1 150)", finalizer)
        self.assertIn("if length > 1 then \"failure\"", finalizer)
        self.assertIn(".[0].head_sha == $head", finalizer)
        self.assertIn(".[0].conclusion == \"success\"", finalizer)
        self.assertIn("length == 1 and .[0].conclusion == \"success\"", finalizer)
        self.assertIn("exit 1", finalizer)
        self.assertIn("if: needs.pr_candidate_advisory.outputs.legacy_workflow_jobs != '[]'", finalizer)
        self.assertIn("REQUIRED_JOBS: ${{ needs.pr_candidate_advisory.outputs.legacy_workflow_jobs }}", finalizer)
        self.assertIn('if [[ "$LEGACY_CANDIDATE_WORKFLOWS" == \'[]\' ]]; then', workflow)
        self.assertIn("transient_fetch_retried=false", finalizer)
        self.assertIn("grep -Fq 'HTTP 502'", finalizer)
        self.assertIn("Candidate-job result response is unavailable or malformed; failing closed.",
                      finalizer)
        self.assertIn('test "$CANDIDATE_WORKFLOW_RESULT" = skipped', workflow)
        self.assertIn("needs.candidate_docker_data_capabilities.result", workflow)
        self.assertIn("needs.candidate_podman_lifecycle_gate.result", workflow)
        self.assertIn("needs.candidate_podman_data_capabilities.result", workflow)
        self.assertIn('test "$DOCKER_DATA_CAPABILITIES_RESULT" = success', workflow)
        self.assertIn('test "$DOCKER_DATA_CAPABILITIES_RESULT" = skipped', workflow)
        self.assertIn('test "$PODMAN_LIFECYCLE_RESULT" = success', workflow)
        self.assertIn('test "$PODMAN_LIFECYCLE_RESULT" = skipped', workflow)
        self.assertIn('test "$PODMAN_DATA_CAPABILITIES_RESULT" = success', workflow)
        self.assertIn('test "$PODMAN_DATA_CAPABILITIES_RESULT" = skipped', workflow)

    def test_candidate_workflow_finalizer_retries_one_transient_fetch(self):
        script = self._candidate_finalizer_script()

        with tempfile.TemporaryDirectory(prefix="candidate-results-retry-") as temporary:
            root = Path(temporary)
            fake_bin = root / "bin"
            fake_bin.mkdir()
            fake_gh = fake_bin / "gh"
            fake_gh.write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                "count=0\n"
                "[[ ! -f \"$GH_CALL_COUNT\" ]] || count=\"$(cat \"$GH_CALL_COUNT\")\"\n"
                "count=$((count + 1))\n"
                "printf '%s' \"$count\" > \"$GH_CALL_COUNT\"\n"
                "case \"$GH_MODE\" in\n"
                "  once) if [[ \"$count\" -eq 1 ]]; then echo 'gh: Server Error (HTTP 502)' >&2; exit 1; fi ;;\n"
                "  always) echo 'gh: Server Error (HTTP 502)' >&2; exit 1 ;;\n"
                "  other_status) echo 'gh: Server Error (HTTP 503)' >&2; exit 1 ;;\n"
                "  malformed) echo null; exit 0 ;;\n"
                "esac\n"
                "printf '%s\\n' '{\"jobs\":[{\"name\":\"Candidate gate · candidate_one\",\"run_attempt\":1,\"status\":\"completed\",\"head_sha\":\"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\",\"conclusion\":\"success\",\"steps\":[{\"name\":\"Run runtime gate\",\"conclusion\":\"success\"}]}]}'\n")
            fake_gh.chmod(0o700)
            for mode, expected_code, expected_calls in (
                    ("once", 0, "2"), ("always", 1, "2"),
                    ("other_status", 1, "1"), ("malformed", 1, "1")):
                with self.subTest(fetch_mode=mode):
                    count_file = root / f"calls-{mode}"
                    env = os.environ | {
                        "PATH": str(fake_bin) + os.pathsep + os.environ.get("PATH", ""),
                        "GH_MODE": mode,
                        "GH_CALL_COUNT": str(count_file),
                        "GITHUB_REPOSITORY": "mcpdev80/baseharbor",
                        "GITHUB_RUN_ID": "123",
                        "RUNNER_TEMP": str(root),
                        "EXPECTED_HEAD": "a" * 40,
                        "REQUIRED_JOBS": '["candidate_one"]',
                    }
                    result = subprocess.run(
                        ["bash", "-euo", "pipefail", "-c", script],
                        env=env, text=True, stdout=subprocess.PIPE,
                        stderr=subprocess.STDOUT, check=False)
                    self.assertEqual(expected_code, result.returncode, result.stdout)
                    self.assertEqual(expected_calls, count_file.read_text())

    def test_candidate_workflow_finalizer_classifies_each_result_outcome(self):
        script = self._candidate_finalizer_script()
        head = "a" * 40
        gate_step = [{"name": "Run candidate gate", "conclusion": "success"}]

        def job(name="candidate_one", conclusion="success", step_head=head,
                steps=gate_step, attempt=1):
            return {"name": "Candidate gate · " + name, "run_attempt": attempt,
                    "status": "completed", "head_sha": step_head,
                    "conclusion": conclusion, "steps": steps}

        cases = {
            "exact_success": ({"jobs": [job()]}, 0, ""),
            "step_still_updating": ({"jobs": [job(steps=[
                {"name": "Run candidate gate", "status": "in_progress", "conclusion": None}])]},
                1, "Missing required candidate job result"),
            "absent_timeout": ({"jobs": []}, 1, "Missing required candidate job result"),
            "skipped": ({"jobs": [job(conclusion="skipped", steps=[
                {"name": "Run candidate gate", "conclusion": "skipped"}])]},
                1, "failed, was skipped, or was duplicated"),
            "failed": ({"jobs": [job(conclusion="failure", steps=[
                {"name": "Run candidate gate", "conclusion": "failure"}])]},
                1, "failed, was skipped, or was duplicated"),
            "duplicate": ({"jobs": [job(), job(attempt=1)]},
                          1, "failed, was skipped, or was duplicated"),
            "wrong_head": ({"jobs": [job(step_head="b" * 40)]},
                           1, "failed, was skipped, or was duplicated"),
            "missing_step_outcome": ({"jobs": [job(steps=[])]},
                                     1, "failed, was skipped, or was duplicated"),
            "non_success_step_outcome": ({"jobs": [job(steps=[
                {"name": "Run candidate gate", "conclusion": "failure"}])]},
                1, "failed, was skipped, or was duplicated"),
        }

        with tempfile.TemporaryDirectory(prefix="candidate-results-classify-") as temporary:
            root = Path(temporary)
            fake_bin = root / "bin"
            fake_bin.mkdir()
            fake_gh = fake_bin / "gh"
            fake_gh.write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                "cat \"$GH_RESULT_FIXTURE\"\n")
            fake_gh.chmod(0o700)
            for outcome, (payload, expected_code, expected_fragment) in cases.items():
                with self.subTest(outcome=outcome):
                    fixture = root / f"{outcome}.json"
                    fixture.write_text(json.dumps(payload))
                    env = os.environ | {
                        "PATH": str(fake_bin) + os.pathsep + os.environ.get("PATH", ""),
                        "GH_RESULT_FIXTURE": str(fixture),
                        "GITHUB_REPOSITORY": "mcpdev80/baseharbor",
                        "GITHUB_RUN_ID": "123",
                        "RUNNER_TEMP": str(root),
                        "EXPECTED_HEAD": head,
                        "REQUIRED_JOBS": '["candidate_one"]',
                    }
                    result = subprocess.run(
                        ["bash", "-euo", "pipefail", "-c", script],
                        env=env, text=True, stdout=subprocess.PIPE,
                        stderr=subprocess.STDOUT, check=False, timeout=60)
                    self.assertEqual(expected_code, result.returncode, result.stdout)
                    if expected_fragment:
                        self.assertIn(expected_fragment, result.stdout)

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

    def test_stage_deferred_gates_exclude_only_fixed_deferrable_identities(self):
        # 0429-002 regression: a candidate whose only selected gate is the
        # cross-repository static gate must not be failed closed for a missing
        # in-PR executable declaration. That gate is deferred by the trusted
        # stage boundary and fulfilled by the trusted pre-release/develop
        # acceptance executor, so the advisory must not demand an in-PR row for
        # it. The subtraction is limited to the FIXED identities declared by
        # pr-stage-boundary: a candidate-forgeable gate stays required.
        deferred = candidate_advisory._stage_deferred_gates(
            ["integration/static/public-contracts"])
        self.assertEqual({"integration/static/public-contracts"}, deferred)
        # A forged, candidate-invented gate is not a fixed deferrable identity
        # and therefore remains in the advisory's required set.
        self.assertEqual(set(), candidate_advisory._stage_deferred_gates(
            ["new-regression"]))
        self.assertEqual({"integration/static/public-contracts"},
                         candidate_advisory._stage_deferred_gates(
                             ["integration/static/public-contracts",
                              "new-regression"]))
        self.assertEqual(set(), candidate_advisory._stage_deferred_gates([]))

    def test_required_gates_still_fails_closed_for_a_forged_selected_gate(self):
        # The deferral subtraction must never weaken the fail-closed contract:
        # a candidate that selects a gate absent from its manifest and absent
        # from the trusted base still fails closed, even when a legitimate
        # deferred gate is present in the same candidate selection.
        candidate = self.load()  # empty candidate-only manifest
        with self.assertRaisesRegex(ValueError, "missing executable"):
            dispatch.required_gates({}, candidate, ["internal/example/x.go"],
                                    ["integration/static/public-contracts",
                                     "new-regression"])


if __name__ == "__main__":
    unittest.main()
