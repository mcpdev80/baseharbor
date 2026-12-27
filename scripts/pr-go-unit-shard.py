#!/usr/bin/env python3
"""Fail-closed PR unit-test shards: full Go coverage or targeted CLI coverage."""
import argparse
import hashlib
import json
import re
import subprocess
import sys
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
    completed = subprocess.run(["go", "test", "-count=1", *others], cwd=ROOT, check=False)
    if completed.returncode:
        raise RuntimeError("non-CLI Go unit package tests failed")
    print("PASS all non-CLI Go package tests")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--mode", choices=["cli-0", "cli-1", "cli-2", "cli-3", "packages"], required=True)
    mode = parser.parse_args().mode
    if mode == "packages":
        packages()
    else:
        cli(mode)


if __name__ == "__main__":
    try:
        main()
    except (RuntimeError, ValueError) as error:
        sys.exit(str(error))
