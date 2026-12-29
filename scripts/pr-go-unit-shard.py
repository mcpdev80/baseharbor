#!/usr/bin/env python3
"""Fail-closed PR unit-test shards: full Go coverage or targeted CLI coverage."""
import argparse
import hashlib
import json
import re
import subprocess
import sys
import threading
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
CLI_PACKAGE = "./cmd/baha"
CLI_SHARDS = 4
TEST_NAME = re.compile(r"^(?:Test|Example|Fuzz)[A-Za-z0-9_]*$")
REQUIRED_CLIENT_TESTS = {
    "TestClientCommandsTwoHomesSameDeploymentPrecedence",
    "TestClientCommandsDenialOverTwoHomes",
    "TestClientCommandsServerLossOverTwoHomes",
    "TestClientCommandsStaleConsentOverTwoHomes",
    "TestClientCommandsErrorParityOverTwoHomes",
    "TestMCPAppAdoptExplicitAttachmentAcrossClients",
    "TestMCPAppAdoptAttachmentChecksTheOwningAuthority",
    "TestHTTPExplicitRepositoryAttachmentUsesAuthorizedApplicationIdentity",
    "TestExplicitRepositoryAttachmentReadsCurrentCoreRevision",
    "TestExplicitRepositoryAttachmentRejectsAmbiguousCoreRegistry",
    "TestUnifiedEnvironmentWizardRoutes",
    "TestUnifiedCLIRoutesPreserveLegacyAuthority",
    "TestLocalCoreBootstrapRejectsRemoteAndRedirectedState",
    "TestFirstRunStackDiscoveryReadsOnlyBuiltins",
    "TestCLIAppUpAuthenticationErrorParity",
    "TestCLIAppUpDoesNotStartLoginInAutomation",
    "TestStampedDevelopmentRuntimeImageIdentity",
    "TestRuntimeImageResolutionDiagnosticNoUnverifiedPull",
    "TestInspectPlainReconciledDefaultCapabilitiesOnce",
    "TestOperatorAuthHeadlessTenantInitConfigurationPath",
    "TestCLIHelpGoldenMatchesEveryExecutableHelpInvocation",
    "TestMachineDocumentationTracksRegistryAndCommandTree",
    "TestHTTPActualCoreExecutorStartsAndAdvertisesCanonicalOperations",
    "TestWorkspaceCanonicalSourceModelRoutes",
    "TestCompletionEnvironmentValues",
    "TestMCPEnvironmentDestroyRequiresExactPlanAndDeletionConsent",
    "TestCLIManPageMatchesHelp",
    # Trusted candidate runtime-image handoff contracts (0429-050): the
    # receipt must bind source, binary, image identity and engine context,
    # accept both OCI digest forms and never fall back to a registry pull.
    "TestCandidateRuntimeImageUsesVerifiedLocalReceiptWithoutPull",
    "TestCandidateRuntimeImageWithoutReceiptFailsClosedWithoutPull",
    "TestCandidateRuntimeImageWithMismatchedReceiptDoesNotPull",
    "TestCandidateRuntimeImageWithWrongSourceReceiptDoesNotPull",
    "TestCandidateRuntimeImageDoesNotUseLegacyOptInWithoutReceipt",
    "TestCandidateRuntimeReceiptAcceptsPodmanImageIDWithoutPrefix",
    "TestCandidateRuntimeReceiptRejectsOtherContext",
    "TestCandidateRuntimeReceiptRejectsBinaryHashMismatch",
    "TestDevelopmentRuntimeImagePreservesExactCandidateSelection",
    "TestCandidateRuntimeImageInBrokerCallsPullResolved",
}


def run(args):
    return subprocess.run(args, cwd=ROOT, text=True, capture_output=True, check=False)


def discover_cli_tests():
    result = run(["go", "test", CLI_PACKAGE, "-list", "."])
    if result.returncode:
        raise RuntimeError("CLI test discovery failed: " + result.stdout + result.stderr)
    names = [line.strip() for line in result.stdout.splitlines()
             if TEST_NAME.fullmatch(line.strip())]
    if not names or len(names) != len(set(names)):
        raise RuntimeError("CLI test discovery is empty or has duplicate names")
    if (ROOT / "cmd/baha/client_commands_behaviors_test.go").is_file():
        missing = REQUIRED_CLIENT_TESTS - set(names)
        if missing:
            raise RuntimeError("required CLI contract tests missing: " + ", ".join(sorted(missing)))
    return sorted(names)


# These seven regressions share one production owner-loan fixture contract.
# Go tests in the same source file must retain their original package-run
# ordering: splitting isolated/proven/unmarked cells across independent test
# processes changes their shared test bootstrap and hides/provokes failures.
OWNER_LOAN_FILE = "deployment_owner_loan_regression_test.go"


def owner_loan_cohort():
    source = ROOT / "cmd/baha" / OWNER_LOAN_FILE
    if not source.is_file():
        raise RuntimeError("required owner-loan regression source missing")
    names = set(re.findall(r"^func (Test[A-Za-z0-9_]+)\(", source.read_text(), re.M))
    if len(names) < 7:
        raise RuntimeError("owner-loan regression cohort incomplete")
    return names


def shard_key(name, cohort):
    return OWNER_LOAN_FILE if name in cohort else name


def selected_tests(all_names, shard):
    if not re.fullmatch(r"cli-[0-3]", shard):
        raise ValueError("unknown CLI shard")
    index = int(shard[-1])
    cohort = owner_loan_cohort()
    if not cohort <= set(all_names):
        raise RuntimeError("owner-loan cohort not fully discovered in Go test inventory")
    return [name for name in all_names
            if int.from_bytes(hashlib.sha256(shard_key(name, cohort).encode()).digest()[:8], "big") % CLI_SHARDS == index]


def cli(shard):
    names = discover_cli_tests()
    selected = selected_tests(names, shard)
    if not selected:
        raise RuntimeError("empty CLI test shard (fail closed)")
    regex = "^(" + "|".join(re.escape(x) for x in selected) + ")$"
    result = run(["go", "test", CLI_PACKAGE, "-count=1", "-json", "-run", regex])
    events = []
    try:
        events = [json.loads(line) for line in result.stdout.splitlines() if line.strip()]
    except ValueError as exc:
        raise RuntimeError("invalid Go JSON test output") from exc
    failed = sorted({event.get("Test", "(package)") for event in events
                     if event.get("Action") == "fail"})
    if result.returncode or failed:
        details = []
        for name in failed:
            related = [event.get("Output", "") for event in events
                       if event.get("Action") == "output" and
                       (event.get("Test") == name or
                        (name == "(package)" and not event.get("Test")))]
            details.append(name + ":\n" + "".join(related)[-12000:])
        raise RuntimeError("CLI shard failed: " + ", ".join(failed) +
                           "\n" + "\n".join(details) +
                           "\nExit: " + str(result.returncode) +
                           "\nstderr: " + result.stderr[-3000:])
    executed = {event["Test"] for event in events
                if event.get("Action") == "run" and event.get("Test") in selected}
    passed = {event["Test"] for event in events
              if event.get("Action") == "pass" and event.get("Test") in selected}
    skipped = {event["Test"] for event in events
               if event.get("Action") == "skip" and event.get("Test") in selected}
    missing = set(selected) - executed
    incomplete = executed - passed - skipped
    required = REQUIRED_CLIENT_TESTS & set(selected)
    if missing or incomplete or required - passed or not passed:
        raise RuntimeError("CLI shard incomplete: missing=" + str(sorted(missing)) +
                           " incomplete=" + str(sorted(incomplete)) +
                           " required-not-passed=" + str(sorted(required-passed)))
    print(f"PASS {shard}: {len(passed)} passed / {len(skipped)} intentionally skipped "
          f"/ {len(selected)} discovered; CLI inventory total={len(names)}")
    _emit_per_test_out(selected, executed, passed, skipped)


def _emit_per_test_out(selected, executed, passed, skipped):
    """Publish a per-test executed/pass/skip ledger on stdout for the shard job.

    The fail-closed selection, execution and pass/skip semantics above are the
    contract; this block only makes that contract visible per test in the job
    log so one test (e.g. TestGuidedExecExit2Passthrough) is directly
    verifiable without a fail-closed indirection. The block is delimited and
    token-free so CI log scraping is trivial and no secret can leak through.
    """
    ordered = sorted(set(selected) | set(executed) | set(passed) | set(skipped))
    if not ordered:
        return
    print("shard-test-out:BEGIN", flush=True)
    for name in ordered:
        if name in passed:
            verdict = "pass"
        elif name in skipped:
            verdict = "skip"
        else:
            verdict = "missing"
        print(f"shard-test-out {name} {verdict}")
    print("shard-test-out:END", flush=True)



# Package runs already execute once with -count=1. This is observation only:
# no test discovery, filter, package selection or additional Go invocation.
# Keep test output/stderr out of the evidence log (a test can log credentials).
# A complete ledger is useful evidence; it never replaces Go's exit status.
PACKAGE_NAME = re.compile(r"^[A-Za-z0-9._/-]{1,256}$")
MAX_EVIDENCE_LINE = 1024 * 1024
MAX_EVIDENCE_TESTS = 20000
MAX_EVIDENCE_PACKAGES = 4000

# Fixed diagnostic classes, never raw compiler text, test payloads or subtest
# labels. These are hints about a FAILED event only, not success evidence.
DIAGNOSTIC_CLASSES = {
    "panic": ("panic:", "fatal error:"),
    "data-race": ("warning: data race",),
    "timeout": ("test timed out", "context deadline exceeded", "deadline exceeded"),
    "permission": ("permission denied",),
    "not-found": ("no such file or directory",),
    "connection": ("connection refused", "connection reset",),
    "compile": ("undefined:", "cannot use ", "syntax error", "too many arguments", "not enough arguments"),
    "dependency": ("no required module provides package", "missing go.sum entry", "import cycle not allowed"),
}


def emit_package_evidence(stream, *, emit=None):
    """Stream bounded, package-qualified top-level Go JSON lifecycle events."""
    emit = print if emit is None else emit
    tests, packages, builds = {}, {}, set()
    active, failed, passed_tests, seen_tests = {}, set(), set(), set()
    diagnostics = {}
    valid = True

    def event(package, action, test=None):
        value = {"package": package, "action": action}
        if test is not None:
            value["test"] = test
        emit("go-unit-test-out " + json.dumps(value, separators=(",", ":"), sort_keys=True), flush=True)
        if action in ("fail", "build-fail"):
            classes = set(diagnostics.get((package, test), ()))
            classes.add("build-failed" if action == "build-fail" else "test-failed" if test is not None else "package-failed")
            emit("go-unit-test-diagnostic " + json.dumps({**value, "classes": sorted(classes)}, separators=(",", ":"), sort_keys=True), flush=True)

    while True:
        line = stream.readline(MAX_EVIDENCE_LINE + 1)
        if not line:
            break
        if len(line) > MAX_EVIDENCE_LINE or not line.endswith(b"\n"):
            valid = False
            while line and not line.endswith(b"\n"):
                line = stream.readline(MAX_EVIDENCE_LINE + 1)
            continue
        try:
            row = json.loads(line)
        except (ValueError, UnicodeError):
            valid = False
            continue
        if not isinstance(row, dict):
            valid = False
            continue
        action = row.get("Action")
        if action in ("output", "build-output"):
            # Collect only fixed classes for already bounded exact identities.
            # No output text or arbitrary dynamic subtest name is retained.
            package = row.get("Package") if action == "output" else row.get("ImportPath")
            test = row.get("Test")
            if isinstance(package, str) and PACKAGE_NAME.fullmatch(package):
                if isinstance(test, str) and "/" in test:
                    test = test.split("/", 1)[0]
                known = ((package, test) in tests if isinstance(test, str) else test is None and package in packages)
                if (known or action == "build-output" and test is None and len(diagnostics) < MAX_EVIDENCE_PACKAGES + MAX_EVIDENCE_TESTS):
                    output = row.get("Output")
                    if isinstance(output, str):
                        text = output.lower()
                        matches = {kind for kind, terms in DIAGNOSTIC_CLASSES.items() if any(term in text for term in terms)}
                        if matches:
                            diagnostics.setdefault((package, test), set()).update(matches)
            continue
        if action in ("pause", "cont"):
            continue
        if action == "build-fail":
            # Build events use ImportPath rather than Package; never echo
            # arbitrary compiler output or an unverified path.
            package = row.get("ImportPath")
            if (not isinstance(package, str) or not PACKAGE_NAME.fullmatch(package)
                    or package in builds or len(builds) >= MAX_EVIDENCE_PACKAGES):
                valid = False
                continue
            if packages.get(package) == "pass" or package in passed_tests:
                valid = False
            builds.add(package)
            event(package, "build-fail")
            continue
        if action not in ("start", "run", "pass", "fail", "skip"):
            valid = False
            continue
        package = row.get("Package")
        if not isinstance(package, str) or not PACKAGE_NAME.fullmatch(package):
            valid = False
            continue
        test = row.get("Test")
        if test is not None:
            # Only top-level Go declarations are reported. Subtest names may
            # contain arbitrary test inputs; do not emit or store them.
            if isinstance(test, str) and "/" in test:
                continue
            if (not isinstance(test, str) or len(test) > 256 or not TEST_NAME.fullmatch(test)
                    or action not in ("run", "pass", "fail", "skip")):
                valid = False
                continue
            if packages.get(package) != "start":
                valid = False
                continue
            key = (package, test)
            previous = tests.get(key)
            if action == "run":
                if previous is not None or len(tests) >= MAX_EVIDENCE_TESTS:
                    valid = False
                    continue
            elif previous != "run":
                valid = False
                continue
            tests[key] = action
            if action == "run":
                active[package] = active.get(package, 0) + 1
                seen_tests.add(package)
            else:
                active[package] -= 1
                if action == "fail":
                    failed.add(package)
                if action == "pass":
                    passed_tests.add(package)
                    if package in builds:
                        valid = False
            event(package, action, test)
        else:
            previous = packages.get(package)
            if action == "start":
                if previous is not None or len(packages) >= MAX_EVIDENCE_PACKAGES:
                    valid = False
                    continue
            elif action not in ("pass", "fail", "skip") or previous != "start":
                valid = False
                continue
            if active.get(package, 0) or (action == "pass" and (package in failed or package in builds)) or (action == "skip" and package in seen_tests):
                valid = False
            packages[package] = action
            event(package, action)
    # A missing terminal event, invalid stream, duplicate or bounded overflow
    # never yields a complete ledger. Package skips (no tests) stay skips.
    return (valid and bool(packages) and all(v != "start" for v in packages.values())
            and all(v != "run" for v in tests.values())
            and all(package in packages and packages[package] != "start" for package, _ in tests))


def stderr_diagnostic_classes(stream):
    """Drain raw Go stderr separately; it can never supply lifecycle evidence."""
    classes = set()
    seen = False
    while True:
        line = stream.readline(MAX_EVIDENCE_LINE + 1)
        if not line:
            break
        seen = True
        text = line.decode("utf-8", "replace").lower()
        classes.update(kind for kind, terms in DIAGNOSTIC_CLASSES.items() if any(term in text for term in terms))
    if seen:
        classes.add("toolchain-stderr")
    return classes


def run_package_tests(go_args):
    """Run the exact existing Go arguments once; observe only safe event IDs."""
    print("go-unit-test-out:BEGIN", flush=True)
    with subprocess.Popen(["go", "test", "-json", *go_args], cwd=ROOT,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE) as proc:
        # Keep Go-generated JSON stdout authoritative. The raw stderr
        # channel is drained concurrently and cannot forge a test event.
        stderr_classes = set()
        def drain_stderr():
            stderr_classes.update(stderr_diagnostic_classes(proc.stderr))
        reader = threading.Thread(target=drain_stderr, daemon=True)
        reader.start()
        complete = emit_package_evidence(proc.stdout)
        rc = proc.wait()
        reader.join()
    if rc and stderr_classes:
        print("go-unit-test-diagnostic " + json.dumps({"scope": "toolchain", "classes": sorted(stderr_classes)},
                                                     separators=(",", ":"), sort_keys=True), flush=True)
    # A complete lifecycle ledger is not acceptance, and Go's exit still
    # controls the existing job. An incomplete ledger is explicitly unusable.
    print(f"go-unit-test-out:END complete={'true' if complete else 'false'} exit={rc}", flush=True)
    return rc if rc >= 0 else 128 - rc


def packages():
    result = run(["go", "list", "./..."])
    if result.returncode:
        raise RuntimeError("Go package discovery failed: " + result.stdout + result.stderr)
    packages = [line.strip() for line in result.stdout.splitlines() if line.strip()]
    if not packages or len(packages) != len(set(packages)):
        raise RuntimeError("Go package inventory empty or duplicated")
    cli_package = next((p for p in packages if p.endswith("/cmd/baha")), None)
    if not cli_package:
        raise RuntimeError("CLI package missing from go list ./...")
    others = [p for p in packages if p != cli_package]
    if not others:
        raise RuntimeError("non-CLI package inventory empty")
    print(f"Running every non-CLI Go package ({len(others)}), no test filters", flush=True)
    if run_package_tests(["-count=1", *others]):
        raise RuntimeError("non-CLI Go unit package tests failed")
    print("PASS all non-CLI Go package tests")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--mode", choices=["cli-0", "cli-1", "cli-2", "cli-3", "packages", "package-evidence"], required=True)
    parser.add_argument("go_args", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    if args.mode == "package-evidence":
        if not args.go_args or args.go_args[0] != "--" or len(args.go_args) < 3:
            parser.error("package-evidence requires explicit Go arguments after --")
        return run_package_tests(args.go_args[1:])
    if args.go_args:
        parser.error("unexpected Go arguments")
    if args.mode == "packages":
        packages()
    else:
        cli(args.mode)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (RuntimeError, ValueError) as error:
        sys.exit(str(error))
