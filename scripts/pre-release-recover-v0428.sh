#!/usr/bin/env bash
# Recover only the v0.4.28 binding omitted by the original qualification.
set -euo pipefail

tag=${1:?release tag required}
promotion=${2:?promotion PR required}
target=${3:?promotion target required}
tree_commit=${4:?release integration or tag commit required}
demo=${5:?Demo source required}

repo=mcpdev80/baseharbor
run=49486185667
candidate=1e50fd9e560758daa01632b22583ebf7b77e130c
integration=673bb114b0774e217f8491621f5eac2277fe0258
base=cddc81b34fe13d8befdde4c487b365a0309ba428
original_promotion=807ca5e05016c1ebee1841796a9e40ce15f31d2d
original_head=daf69e9b81b15ab10fc5cfb07e0b93d4a0a79726
qualified_tree=df006c51ae1f8b647413a09c13d233f6113e656c
archives=58fd7ac212a9c46cd2bacfa1e815f93fe288dfdb81f909540047e7b29be4d280
runtime=bc6d12eca5bccd10ac9ef91874812c549db185aa2ec7298c7ab37e9104d9603e
index=sha256:c22f1c0c11e73af81bdb2e2f87549763dfaed42910413d8a629cc7af305f0e0f

[[ "$tag" == v0.4.28 && "$promotion" == 2044 && "$target" == main &&
   "$demo" == 1dbe4f036a9fa15d9d67ae4c4b80aff75f450fa4 &&
   "$tree_commit" =~ ^[0-9a-f]{40}$ ]]
if ! git cat-file -e "$candidate^{commit}" 2>/dev/null; then
  git fetch --no-tags https://github.com/mcpdev80/baseharbor.git "$candidate"
fi
test "$(git rev-parse "$candidate^{tree}")" = "$qualified_tree"
test "$(git show "$tree_commit:docs/releases/$tag.demo-ref")" = "$demo"
test "$(git rev-parse "$tree_commit^")" = "$original_promotion"

# Compare the entire tree so renames, additions and deletions outside recovery fail.
changed="$(git diff --no-renames --name-only "$candidate" "$tree_commit" --)"
test "$changed" = "$(printf '%s\n' .github/workflows/ci.yml .github/workflows/release.yml \
  scripts/pre-release-recover-v0428.sh scripts/test_frozen_candidate_promotion.py scripts/test_pr_required_final.py)"

# A workflow run can omit its PR association after the branch is deleted.
# Verify the historic run and closed promotion using their fixed identifiers.
gh api "repos/$repo/actions/runs/$run" |
  jq -e --arg repo "$repo" --arg candidate "$candidate" '
    .run_attempt == 1 and .event == "pull_request" and .status == "completed"
    and .conclusion == "success" and .workflow_id == 352609139 and .path == ".github/workflows/ci.yml"
    and .head_sha == $candidate and .head_branch == "release/v0.4.28"
    and .head_repository.full_name == $repo
    and (.pull_requests | all(.number == 2044 and .head.ref == "release/v0.4.28"
      and .head.repo.id == 1360667669 and .base.repo.id == 1360667669
      and .base.ref == "main"))
  ' >/dev/null
gh api "repos/$repo/pulls/$promotion" |
  jq -e --arg merge "$original_promotion" --arg head "$original_head" --arg base "$base" '
    .number == 2044 and .merged == true and .merge_commit_sha == $merge
    and .head.sha == $head and .head.ref == "release/v0.4.28" and .head.repo.id == 1360667669
    and .base.sha == $base and .base.ref == "main" and .base.repo.id == 1360667669
  ' >/dev/null
echo 'Verified the original qualification run and merged promotion.'
gh api "repos/$repo/git/commits/$integration" |
  jq -e --arg tree "$qualified_tree" --arg base "$base" --arg candidate "$candidate" '
    .tree.sha == $tree and [.parents[].sha] == [$base, $candidate]
  ' >/dev/null
gh api --paginate "repos/$repo/actions/runs/$run/attempts/1/jobs?per_page=100" |
  jq -es '
    [.[].jobs[]] as $jobs
    | all($jobs[]; .status == "completed" and (.conclusion == "success" or .conclusion == "skipped"))
    and all([152341571776,152342787788,152347820675,152361500976,152361555110][];
      . as $id | ([$jobs[] | select(.id == $id and .conclusion == "success")] | length) == 1)
    and ([$jobs[] | select(.id == 152361556603 and .conclusion == "skipped")] | length) == 1
  ' >/dev/null

echo 'Verified the original integration commit and qualification jobs.'
out="$(mktemp -d)"
trap 'rm -rf "$out"' EXIT
for kind in archives runtime runtime-index runtime-attestation; do
  gh run download "$run" -R "$repo" --name "release-$kind-$tag" --dir "$out/$kind"
done
printf '%s  %s\n' "$archives" "$out/archives/checksums.txt" \
  "$runtime" "$out/runtime/release-runtime.oci.tar" \
  "${index#sha256:}" "$out/runtime-index/qualified-oci-index.json" | sha256sum --strict -c -
(cd "$out/archives" && sha256sum --strict -c checksums.txt)
python3 scripts/verify-release-buildkit-provenance.py "$out/runtime/release-runtime.oci.tar" "$candidate" |
  jq -e --arg index "$index" '.index_digest == $index' >/dev/null
gh attestation verify "$out/runtime-index/qualified-oci-index.json" --repo "$repo" \
  --bundle "$out/runtime-attestation/runtime-index-attestation.jsonl" \
  --signer-workflow "$repo/.github/workflows/pre-release.yml" \
  --source-ref "refs/pull/$promotion/merge" --source-digest "$integration" --format json |
  jq -e 'length == 1' >/dev/null

printf 'run_id=%s\narchives=%s\nruntime=%s\nruntime_index=%s\nintegration=%s\npromotion_pr=%s\ncandidate=%s\n' \
  "$run" "$archives" "$runtime" "$index" "$integration" "$promotion" "$candidate" >> "${GITHUB_OUTPUT:?output path required}"
