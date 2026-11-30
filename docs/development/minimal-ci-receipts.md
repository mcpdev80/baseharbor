# Minimal CI receipts

Ready PRs execute the required affected checks against their target branch. Pre-Release qualifies a release candidate and may reuse successful gates from the same release PR when their inputs still match. Release verifies that qualification and publishes its artifacts.

## When checks run

Ordinary branch pushes do not start CI. Draft PRs check changed Go formatting, module metadata and changed CI routing as applicable. Marking a PR ready runs the selected checks; later pushes to a ready PR rerun the affected checks. Bundle local commits before pushing. A merge into `develop` writes the receipt without a duplicate Source & Quality run. Explicit validation branches and manual validation remain available.

Hosted CI discovers ordinary Go tests by affected package. For changes that need a native gate, include a precise route in the same PR. Invalid source identities, diffs, paths or catalog configuration block the check.

## Commit record

After an authorized merge into `develop`, `receipt-post-run.yml` writes one canonical JSON file to `baseharbor-plan`:

```json
{"commit":"<full merge commit SHA>","pull_request":123}
```

The path is `evidence/receipts/commits/<merge-commit-sha>.json`. The two fields are the complete record: no run IDs, attempts, job lists, PASS payload, manifest, approval or copied test output. The historical directory name does not introduce an evidence dependency. A receipt records the merge; it is not another check or release authorization.

## Publication

Only trusted default-branch code receives the Planning write credential. The writer authenticates the merged PR and its actual commit in `develop`, then publishes by a normal fast-forward push. It never queries CI runs, jobs or gate artifacts. Credentials must not appear in output.

Identical retries are harmless. A conflicting record or failed push fails publication; concurrent Planning changes are preserved. A missed merge event can be recovered using the existing workflow's `pr_number` dispatch input on `main`. Recovery uses the same writer and never rechecks CI.

## Test and release boundaries

Normal checks remain mandatory in the development process. The final CI result uses the current workflow's job results; it must reject failing or missing required work and must not turn a skipped required check into success. Source identity, immutable consumer pins, runtime isolation, real test execution and cleanup remain required.

Required checks follow the configured rulesets for the target branch. Release qualification, promotion, tagging and publication follow the authorized release scope.

Older pilot receipts remain historical data.
