"""Frozen candidate promotion contract: tests use only temporary Git repositories."""
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest


def handoff():
    spec = importlib.util.spec_from_file_location(
        "release_handoff", Path(__file__).with_name("release-handoff.py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class PromotionRepository(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.git("init", "-q")
        self.git("config", "user.name", "Fixture")
        self.git("config", "user.email", "fixture@example.invalid")
        self.put("internal/product.go", "frozen product\n")
        self.put(".github/workflows/pre-release.yml", "frozen checks\n")
        self.put("scripts/release-requirements.json", "frozen requirements\n")
        self.put("docs/releases/v0.4.26.demo-ref", "frozen pin\n")
        self.base = self.commit()
        self.git("branch", "develop", self.base)
        self.git("branch", "candidate", self.base)
        self.git("branch", "main", self.base)
        self.guard = handoff()

    def git(self, *args):
        return subprocess.check_output(
            ["git", *args], cwd=self.root, stderr=subprocess.DEVNULL,
            text=True).strip()

    def put(self, path, value):
        target = self.root / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(value)

    def commit(self):
        self.git("add", "-A")
        self.git("commit", "-qm", "fixture")
        return self.git("rev-parse", "HEAD")

class FrozenPromotion(PromotionRepository):
    def test_develop_ahead_cannot_leak_into_frozen_promotion(self):
        self.git("checkout", "-q", "develop")
        self.put("internal/new_feature.go", "not approved\n")
        newer_develop = self.commit()
        self.git("checkout", "-q", "candidate")
        self.put("docs/releases/v0.4.26.md", "reviewed metadata\n")
        published = self.commit()
        self.assertEqual(self.git("rev-parse", "develop"), newer_develop)
        self.assertEqual(self.guard.validate_handoff(
            self.root, self.base, published, "v0.4.26"),
            ["docs/releases/v0.4.26.md"])
        with self.assertRaisesRegex(ValueError, "execution inputs"):
            self.guard.validate_handoff(
                self.root, self.base, newer_develop, "v0.4.26")

    def test_candidate_fix_requires_new_reviewed_candidate_and_forward_port(self):
        self.git("checkout", "-q", "candidate")
        self.put("internal/product.go", "approved candidate fix\n")
        fixed = self.commit()
        # The old immutable approval cannot authorize new product bytes.
        with self.assertRaisesRegex(ValueError, "execution inputs"):
            self.guard.validate_handoff(self.root, self.base, fixed, "v0.4.26")
        # A newly approved exact fix has no unreviewed publication delta.
        self.assertEqual(self.guard.validate_handoff(
            self.root, fixed, fixed, "v0.4.26"), [])
        # Forward-port is a separate integration; it must not change the frozen SHA.
        self.git("checkout", "-q", "develop")
        self.git("cherry-pick", fixed)
        self.assertEqual(self.git("show", "HEAD:internal/product.go"),
                         "approved candidate fix")
        self.assertEqual(self.git("rev-parse", "candidate"), fixed)

    def test_different_main_squash_sha_preserves_approved_tree(self):
        self.git("checkout", "-q", "main")
        self.git("commit", "--allow-empty", "-qm", "independent main ancestry")
        self.put("CHANGELOG.md", "release metadata\n")
        squash = self.commit()
        self.assertNotEqual(squash, self.base)
        self.assertEqual(self.guard.validate_handoff(
            self.root, self.base, squash, "v0.4.26"), ["CHANGELOG.md"])

    def test_metadata_only_is_allowed_but_unreviewed_deltas_fail_closed(self):
        for path in ("CHANGELOG.md", "docs/roadmap.md",
                     "docs/releases/index.md", "docs/releases/v0.4.26.md",
                     "docs/internal/release-audits/v0.4.26.md"):
            with self.subTest(allowed=path):
                self.git("checkout", "-q", "candidate")
                self.git("reset", "--hard", self.base)
                self.git("clean", "-fdq")
                self.put(path, "publication metadata\n")
                self.guard.validate_handoff(
                    self.root, self.base, self.commit(), "v0.4.26")
        for path in ("internal/product.go", ".github/workflows/pre-release.yml",
                     ".github/workflows/release.yml",
                     "scripts/release-requirements.json",
                     "docs/releases/v0.4.26.demo-ref",
                     "mkdocs.yml", "docs/unreviewed.md"):
            with self.subTest(forbidden=path):
                self.git("checkout", "-q", "candidate")
                self.git("reset", "--hard", self.base)
                self.git("clean", "-fdq")
                self.put(path, "unreviewed delta\n")
                with self.assertRaisesRegex(ValueError, "execution inputs"):
                    self.guard.validate_handoff(
                        self.root, self.base, self.commit(), "v0.4.26")

    def test_invalid_candidate_and_publication_sha_are_rejected(self):
        with self.assertRaisesRegex(ValueError, "exact commit SHAs"):
            self.guard.validate_handoff(
                self.root, "candidate", self.base, "v0.4.26")
        with self.assertRaisesRegex(ValueError, "exact commit SHAs"):
            self.guard.validate_handoff(
                self.root, self.base, "main", "v0.4.26")


class Release0428Recovery(PromotionRepository):
    recovery_paths = (
        '.github/workflows/ci.yml', '.github/workflows/release.yml',
        'scripts/pre-release-recover-v0428.sh', 'scripts/test_frozen_candidate_promotion.py',
        'scripts/test_pr_required_final.py',
    )

    def setUp(self):
        super().setUp()
        self.put('docs/releases/v0.4.28.demo-ref',
                 '1dbe4f036a9fa15d9d67ae4c4b80aff75f450fa4\n')
        self.original = self.commit()
        self.put('.github/workflows/ci.yml', 'original recovery workflow\n')
        self.original_promotion = self.commit()
        self.workflow = Path(__file__).with_name('pre-release-recover-v0428.sh').read_text()
        self.workflow = self.workflow.replace(
            '807ca5e05016c1ebee1841796a9e40ce15f31d2d', self.original_promotion)
        self.workflow = self.workflow.replace(
            '1e50fd9e560758daa01632b22583ebf7b77e130c', self.original).replace(
                'df006c51ae1f8b647413a09c13d233f6113e656c',
                self.git('rev-parse', f'{self.original}^{{tree}}'))
        for path in self.recovery_paths:
            self.put(path, 'reviewed recovery change\n')
        self.recovered = self.commit()

    def recover(self, sha, tag='v0.4.28', pr='2044', target='main',
                demo='1dbe4f036a9fa15d9d67ae4c4b80aff75f450fa4'):
        # Stop at the first network call after checking the actual Git objects.
        prefix = self.workflow.split('gh api "repos/$repo/actions/runs/$run"', 1)[0]
        return subprocess.run(['bash', '-c', prefix, 'recovery', tag, pr, target, sha, demo],
                              cwd=self.root, capture_output=True, text=True)

    def test_exact_delta_allows_only_the_recovery_files(self):
        self.assertEqual(self.recover(self.recovered).returncode, 0)
        for path in ('internal/product.go', '.github/workflows/pre-release.yml',
                     'docs/releases/v0.4.28.demo-ref'):
            with self.subTest(path=path):
                self.git('reset', '--hard', self.recovered)
                self.git('reset', '--soft', self.original_promotion)
                self.put(path, 'new unqualified execution input\n')
                self.assertNotEqual(self.recover(self.commit()).returncode, 0)
        self.assertNotEqual(self.recover(self.original).returncode, 0)
        self.git('reset', '--hard', self.recovered)
        self.put('.github/workflows/ci.yml', 'allowed path on the wrong base\n')
        self.assertNotEqual(self.recover(self.commit()).returncode, 0)

    def test_recovery_rejects_another_promotion_or_consumer(self):
        for inputs in ({'tag': 'v0.4.29'}, {'pr': '2045'}, {'target': 'develop'},
                       {'demo': 'a' * 40}):
            with self.subTest(inputs=inputs):
                self.assertNotEqual(self.recover(self.recovered, **inputs).returncode, 0)

    def test_run_identity_survives_mutable_pull_request_associations(self):
        filter_expression = self.workflow.split(
            """--arg candidate "$candidate" '""", 1)[1].split("' >/dev/null", 1)[0]
        repo = 'mcpdev80/baseharbor'
        metadata = {
            'run_attempt': 1, 'event': 'pull_request', 'status': 'completed',
            'conclusion': 'success', 'workflow_id': 352609139, 'path': '.github/workflows/ci.yml',
            'head_sha': self.original, 'head_branch': 'release/v0.4.28',
            'head_repository': {'full_name': repo},
            'pull_requests': [{
                'number': 2044,
                'head': {'ref': 'release/v0.4.28', 'repo': {'id': 1360667669},
                         'sha': self.recovered},
                'base': {'ref': 'main', 'repo': {'id': 1360667669}, 'sha': 'b' * 40},
            }],
        }

        def valid(data):
            return subprocess.run(['jq', '-e', '--arg', 'repo', repo,
                                   '--arg', 'candidate', self.original, filter_expression],
                                  input=json.dumps(data), text=True, capture_output=True).returncode == 0

        self.assertTrue(valid(metadata))
        self.assertTrue(valid({**metadata, 'pull_requests': []}))
        newer_pr = {**metadata['pull_requests'][0], 'number': 2072}
        self.assertTrue(valid({**metadata, 'pull_requests': [newer_pr]}))
        for changed in ({'head_sha': self.recovered}, {'run_attempt': 2}, {'conclusion': 'failure'}):
            with self.subTest(changed=changed):
                self.assertFalse(valid({**metadata, **changed}))


if __name__ == "__main__":
    unittest.main()
