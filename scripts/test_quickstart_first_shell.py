"""First-shell Quickstart regressions for card 0429-035 (release v0.4.29).

Two confirmed v0.4.28.1 onboarding stops are pinned here. The installer verifies
the executable it just placed by full path, but the next documented command used
the bare `baha`, which a first shell may not resolve; and the sample scaffold
command named no parent directory, so it failed with "project location is
ambiguous" outside a matching empty directory.

The installer assertions execute the real `scripts/install.sh` against a local
stub release (no network, no Go build) in a controlled PATH, covering the default
bin directory, a custom directory containing spaces, and an older `baha` shadowing
the fresh install. The Darwin installer assertions stub `uname` so the installer
selects the arm64 and amd64 Darwin archives and rejects a tampered checksum,
covering card 0429-023. The documentation assertions keep the published EN/DE
sequence on the corrected commands.
"""
import hashlib
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
INSTALLER = ROOT / 'scripts' / 'install.sh'
QUICKSTART_EN = ROOT / 'docs' / 'tutorials' / 'getting-started.md'
QUICKSTART_DE = ROOT / 'docs' / 'de' / 'tutorials' / 'getting-started.md'
README = ROOT / 'README.md'

# The line the installer must print so the bare command resolves in this shell.
EXPORT_LINE = re.compile(r'^  export PATH="(?P<dir>[^"]+):\$PATH"$', re.MULTILINE)

# Darwin arm64/amd64 selection (card 0429-023). The installer must accept the
# Darwin OS now that release archives ship for both architectures, pick the
# matching archive for the host arch, and still reject a tampered checksum.
_UNAME_SCRIPT = (
    '#!/usr/bin/env bash\n'
    'case "$1" in\n'
    '  -s) printf \'darwin\';;\n'
    '  -m)\n'
    '    case "$(printf \'%s\' "${BASEHARBOR_TEST_ARCH:-arm64}")" in\n'
    '      arm64|aarch64) printf \'arm64\';;\n'
    '      amd64|x86_64) printf \'amd64\';;\n'
    '      *) printf \'x86_64\';;\n'
    '    esac\n'
    '    ;;\n'
    'esac\n'
)


class InstallerFirstShell(unittest.TestCase):
    """Run the published installer and inspect what a first shell is told."""

    def setUp(self):
        if shutil.which('curl') is None or shutil.which('tar') is None:
            self.skipTest('installer prerequisites unavailable')
        self._temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self._temporary.cleanup)
        self.root = Path(self._temporary.name)
        self.release = self.root / 'release'
        self.release.mkdir()
        self._build_stub_release()
        self._stub_curl()

    def _build_stub_release(self):
        payload = self.release / 'payload'
        payload.mkdir()
        binary = payload / 'baha'
        # Echo the directory it lives in, so a test can prove which binary ran.
        binary.write_text('#!/usr/bin/env bash\n'
                          'if [ "$1" = "system" ] && [ "$2" = "version" ]; then\n'
                          '  printf \'baha stub from %s\\n\' "$(dirname "$0")"\n'
                          'fi\n')
        binary.chmod(0o755)
        # Build archive for the current platform so tests work on Linux and macOS.
        import platform
        system = platform.system().lower()
        machine = platform.machine().lower()
        if system == 'darwin':
            arch = 'arm64' if machine in ('arm64', 'aarch64') else 'amd64'
            archive = self.release / f'baseharbor_darwin_{arch}.tar.gz'
            archive_name = f'baseharbor_darwin_{arch}.tar.gz'
        else:
            arch = 'amd64' if machine in ('amd64', 'x86_64') else 'arm64'
            archive = self.release / f'baseharbor_linux_{arch}.tar.gz'
            archive_name = f'baseharbor_linux_{arch}.tar.gz'
        subprocess.run(['tar', '-czf', str(archive), '-C', str(payload), 'baha'],
                       check=True)
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        (self.release / 'checksums.txt').write_text(f'{digest}  {archive_name}\n')

    def _stub_curl(self):
        # Serve the local stub release for the installer download flags only.
        stub = self.root / 'bin'
        stub.mkdir()
        curl = stub / 'curl'
        curl.write_text('#!/usr/bin/env bash\n'
                        'dest=""\nprev=""\n'
                        'for arg in "$@"; do\n'
                        '  if [ "$prev" = "-o" ]; then dest="$arg"; fi\n'
                        '  prev="$arg"\n'
                        'done\n'
                        '[ -n "$dest" ] || exit 2\n'
                        f'cp "{self.release}/$(basename "$dest")" "$dest"\n')
        curl.chmod(0o755)
        self.stub_bin = stub

    def _run_installer(self, *, home, path, install_dir=None):
        # Keep the core tools reachable: the scenario controls where `baha`
        # resolves, not whether the installer's own prerequisites exist.
        environment = {'HOME': str(home),
                       'PATH': f'{path}:/usr/bin:/bin',
                       'LANG': 'C.UTF-8'}
        if install_dir is not None:
            environment['BASEHARBOR_INSTALL_DIR'] = str(install_dir)
        result = subprocess.run(['bash', str(INSTALLER), 'v0.0.0-test'],
                                cwd=self.root, env=environment, text=True,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        self.assertEqual(0, result.returncode, result.stdout)
        return result.stdout

    def test_default_directory_is_not_on_path_and_gets_an_actionable_line(self):
        home = self.root / 'home-default'
        install_dir = home / '.local' / 'bin'
        output = self._run_installer(home=home, path=self.stub_bin,
                                     install_dir=install_dir)
        # The installer still verifies the binary it placed, by full path.
        self.assertIn(f'Installed BaseHarbor to {install_dir / "baha"}', output)
        self.assertIn(f'baha stub from {install_dir}', output)
        # It reports the concrete gap instead of editing shell startup files.
        self.assertIn(f'{install_dir} is not on your PATH yet', output)
        self.assertIn('startup file', output)
        match = EXPORT_LINE.search(output)
        self.assertIsNotNone(match, output)
        self.assertEqual(str(install_dir), match.group('dir'))

    def test_printed_line_makes_the_next_documented_command_resolve(self):
        home = self.root / 'home-resolve'
        install_dir = home / '.local' / 'bin'
        output = self._run_installer(home=home, path=self.stub_bin,
                                     install_dir=install_dir)
        line = EXPORT_LINE.search(output).group(0).strip()
        shell = {'HOME': str(home), 'PATH': f'{self.stub_bin}:/usr/bin:/bin'}
        resolved = subprocess.run(['bash', '-c', f'{line}\ncommand -v baha'],
                                  env=shell, text=True,
                                  stdout=subprocess.PIPE).stdout.strip()
        self.assertEqual(str(install_dir / 'baha'), resolved)
        version = subprocess.run(['bash', '-c', f'{line}\nbaha system version'],
                                 env=shell, text=True,
                                 stdout=subprocess.PIPE).stdout
        self.assertIn(f'baha stub from {install_dir}', version)

    def test_older_baha_earlier_in_path_is_not_selected(self):
        older = self.root / 'older'
        older.mkdir()
        shadow = older / 'baha'
        shadow.write_text('#!/usr/bin/env bash\nprintf "OLDER baha\\n"\n')
        shadow.chmod(0o755)
        home = self.root / 'home-shadow'
        install_dir = home / '.local' / 'bin'
        output = self._run_installer(home=home,
                                     path=f'{older}:{self.stub_bin}',
                                     install_dir=install_dir)
        # Verification ran the freshly installed binary, never the older one.
        self.assertIn(f'baha stub from {install_dir}', output)
        self.assertNotIn('OLDER baha', output)
        # The gap is still reported, because a bare `baha` would hit the older one.
        self.assertIn(f'{install_dir} is not on your PATH yet', output)

    def test_custom_install_directory_containing_spaces(self):
        install_dir = self.root / 'Custom Tools' / 'bin'
        home = self.root / 'home-spaces'
        output = self._run_installer(home=home, path=self.stub_bin,
                                     install_dir=install_dir)
        self.assertIn(f'Installed BaseHarbor to {install_dir / "baha"}', output)
        self.assertIn(f'{install_dir} is not on your PATH yet', output)
        match = EXPORT_LINE.search(output)
        self.assertIsNotNone(match, output)
        self.assertEqual(str(install_dir), match.group('dir'))
        # The printed line keeps the spaced directory as one argument.
        line = match.group(0).strip()
        resolved = subprocess.run(['bash', '-c', f'{line}\ncommand -v baha'],
                                  env={'HOME': str(home),
                                       'PATH': f'{self.stub_bin}:/usr/bin:/bin'},
                                  text=True, stdout=subprocess.PIPE).stdout.strip()
        self.assertEqual(str(install_dir / 'baha'), resolved)

    def test_stub_release_is_served_for_the_installer_download(self):
        # Guards the fixture itself: a broken stub would silently pass nothing.
        home = self.root / 'home-fixture'
        output = self._run_installer(home=home, path=self.stub_bin,
                                     install_dir=home / '.local' / 'bin')
        # Detect the expected platform dynamically for cross-platform CI.
        import platform
        system = platform.system().lower()
        machine = platform.machine().lower()
        if system == 'darwin':
            arch = 'arm64' if machine in ('arm64', 'aarch64') else 'amd64'
            expected = f'Downloading BaseHarbor v0.0.0-test for darwin/{arch}...'
        else:
            arch = 'amd64' if machine in ('amd64', 'x86_64') else 'arm64'
            expected = f'Downloading BaseHarbor v0.0.0-test for linux/{arch}...'
        self.assertIn(expected, output)

    def test_directory_already_on_path_gets_no_gap_report(self):
        home = self.root / 'home-ready'
        install_dir = home / '.local' / 'bin'
        install_dir.mkdir(parents=True)
        output = self._run_installer(home=home,
                                     path=f'{install_dir}:{self.stub_bin}')
        self.assertIn(f'Installed BaseHarbor to {install_dir / "baha"}', output)
        self.assertNotIn('is not on your PATH yet', output)
        self.assertIn('Run "baha system version" to continue.', output)


class PublishedQuickstartSequence(unittest.TestCase):
    """Keep the published sequence on the corrected, first-shell-runnable commands."""

    def _assert_quickstart(self, path, expected):
        text = path.read_text(encoding='utf-8')
        for fragment in expected:
            with self.subTest(fragment=fragment):
                self.assertIn(fragment, text)

    def test_english_quickstart_names_an_explicit_destination(self):
        self._assert_quickstart(QUICKSTART_EN, [
            'baha app setup new orders-api --directory "$HOME/src/examples" --stack go --http --sql',
            'cd "$HOME/src/examples/orders-api"',
            'export PATH="$HOME/.local/bin:$PATH"',
            'baha system version',
            'baha app open --print',
            'url="$(baha app open --print)"',
            'curl -sS "${url%/}/healthz"',
            'baha access login -e dev',
            'baha access whoami -e dev',
        ])
        # The ambiguous form that failed in the first shell must not return.
        self.assertNotIn('baha app setup new orders-api --stack go --http --sql\n',
                         QUICKSTART_EN.read_text(encoding='utf-8'))

    def test_german_quickstart_mirrors_the_corrected_commands(self):
        self._assert_quickstart(QUICKSTART_DE, [
            'baha app setup new orders-api --directory "$HOME/src/examples" --stack go --http --sql',
            'cd "$HOME/src/examples/orders-api"',
            'export PATH="$HOME/.local/bin:$PATH"',
            'baha system version',
            'baha app open --print',
            'url="$(baha app open --print)"',
            'curl -sS "${url%/}/healthz"',
            'baha access login -e dev',
            'baha access whoami -e dev',
        ])

    def test_readme_install_sequence_resolves_the_verified_binary(self):
        text = README.read_text(encoding='utf-8')
        installer_line = ('curl -fsSL https://raw.githubusercontent.com/'
                          'mcpdev80/baseharbor/main/scripts/install.sh | bash')
        self.assertIn(installer_line, text)
        # The export must precede the bare version check in the same block that
        # runs the installer, so the first shell resolves the fresh binary.
        blocks = re.findall(r'```bash\n(?P<body>.*?)```', text, re.DOTALL)
        install_blocks = [body for body in blocks if installer_line in body]
        self.assertEqual(1, len(install_blocks), blocks)
        body = install_blocks[0]
        self.assertIn('export PATH="$HOME/.local/bin:$PATH"', body)
        self.assertIn('baha system version', body)
        self.assertLess(body.index('export PATH='), body.index('baha system version'))


class DarwinInstaller(unittest.TestCase):
    """Cover Darwin archive selection and checksum verification for 0429-023."""

    def setUp(self):
        if (shutil.which('tar') is None
                or (shutil.which('sha256sum') is None and shutil.which('shasum') is None)):
            self.skipTest('installer prerequisites unavailable: tar and a checksum tool are required')
        self._temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self._temporary.cleanup)
        self.root = Path(self._temporary.name)
        self.release = self.root / 'release'
        self.release.mkdir()
        self._build_stub_darwin_release()
        self._stub_curl()

    def _build_stub_darwin_release(self, arch='arm64'):
        # Build both Darwin architectures so any host arch can be served.
        for darwin_arch in ('arm64', 'amd64'):
            self._make_darwin_archive(darwin_arch)

    def _make_darwin_archive(self, arch):
        payload = self.release / 'payload'
        payload.mkdir(exist_ok=True)
        binary = payload / 'baha'
        binary.write_text(
            "#!/usr/bin/env bash\n"
            'if [ "$1" = "system" ] && [ "$2" = "version" ]; then\n'
            "  printf 'baha stub from %s\\n' \"$(dirname \"$0\")\"\n"
            'fi\n')
        binary.chmod(0o755)
        archive = self.release / f'baseharbor_darwin_{arch}.tar.gz'
        subprocess.run(['tar', '-czf', str(archive), '-C', str(payload), 'baha'],
                       check=True)
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        with (self.release / 'checksums.txt').open('a') as handle:
            handle.write(f'{digest}  baseharbor_darwin_{arch}.tar.gz\n')
        self.arch = arch

    def _stub_curl(self):
        stub = self.root / 'bin'
        stub.mkdir()
        curl = stub / 'curl'
        curl.write_text('#!/usr/bin/env bash\n'
                        'dest=""\n'
                        'prev=""\n'
                        'for arg in "$@"; do\n'
                        '  if [ "$prev" = "-o" ]; then dest="$arg"; fi\n'
                        '  prev="$arg"\n'
                        'done\n'
                        '[ -n "$dest" ] || exit 2\n'
                        f'cp "{self.release}/$(basename "$dest")" "$dest"\n')
        curl.chmod(0o755)
        self.stub_bin = stub

    def _run_installer(self, arch):
        # The installer resolves `uname` on PATH, so the stub must sit ahead of
        # the real one; the curl stub still serves the Darwin archive.
        bin_dir = self.root / 'bin'
        uname = bin_dir / 'uname'
        uname.write_text(_UNAME_SCRIPT)
        uname.chmod(0o755)
        home = self.root / f'home-darwin-{arch}'
        install_dir = home / '.local' / 'bin'
        environment = {'HOME': str(home),
                       'PATH': f'{bin_dir}:/usr/bin:/bin',
                       'LANG': 'C.UTF-8',
                       'BASEHARBOR_TEST_ARCH': arch}
        result = subprocess.run(['bash', str(INSTALLER), 'v0.0.0-test'],
                                cwd=self.root, env=environment, text=True,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        return result.returncode, result.stdout

    def test_darwin_arm64_selects_and_verifies_the_archive(self):
        code, output = self._run_installer('arm64')
        self.assertEqual(0, code, output)
        self.assertIn('Downloading BaseHarbor v0.0.0-test for darwin/arm64...',
                     output)
        self.assertIn('Installed BaseHarbor to', output)
        self.assertIn('baha stub from', output)

    def test_darwin_amd64_selects_and_verifies_the_archive(self):
        code, output = self._run_installer('amd64')
        self.assertEqual(0, code, output)
        self.assertIn('Downloading BaseHarbor v0.0.0-test for darwin/amd64...',
                     output)

    def test_rejects_a_tampered_darwin_checksum(self):
        # Corrupt the recorded checksum and confirm the installer refuses the
        # downloaded archive instead of installing the unverified bytes.
        (self.release / 'checksums.txt').write_text(
            '0' * 64 + '  baseharbor_darwin_amd64.tar.gz\n')
        bin_dir = self.root / 'bin'
        (bin_dir / 'uname').write_text(_UNAME_SCRIPT)
        (bin_dir / 'uname').chmod(0o755)
        environment = {'HOME': str(self.root / 'home-darwin-amd64'),
                       'PATH': f'{bin_dir}:/usr/bin:/bin',
                       'LANG': 'C.UTF-8',
                       'BASEHARBOR_TEST_ARCH': 'amd64'}
        result = subprocess.run(['bash', str(INSTALLER), 'v0.0.0-test'],
                                cwd=self.root, env=environment, text=True,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        self.assertNotEqual(0, result.returncode, result.stdout)
        self.assertIn('checksum verification failed', result.stdout)

    def _run_installer_without_sha256sum(self, arch, hide=('sha256sum',)):
        # Run the installer on a macOS-like shell that hides the named checksum
        # tools while keeping the other tools the installer needs reachable.
        bin_dir = self.root / 'bin'
        (bin_dir / 'uname').write_text(_UNAME_SCRIPT)
        (bin_dir / 'uname').chmod(0o755)
        home = self.root / f'home-darwin-{"-".join(hide)}-{arch}'
        environment = {'HOME': str(home),
                       'PATH': self._minimal_path(bin_dir, hide=hide),
                       'LANG': 'C.UTF-8',
                       'BASEHARBOR_TEST_ARCH': arch}
        result = subprocess.run(['bash', str(INSTALLER), 'v0.0.0-test'],
                                cwd=self.root, env=environment, text=True,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        return result.returncode, result.stdout

    def test_falls_back_to_shasum_when_sha256sum_is_absent(self):
        # A macOS-like shell has no sha256sum on PATH, only shasum. The
        # installer must verify the Darwin archive via shasum -a 256.
        code, output = self._run_installer_without_sha256sum('amd64',
                                                             hide=('sha256sum',))
        self.assertEqual(0, code, output)
        self.assertIn('Downloading BaseHarbor v0.0.0-test for darwin/amd64...',
                     output)
        self.assertIn('Installed BaseHarbor to', output)
        self.assertIn('baha stub from', output)

    def _minimal_path(self, bin_dir, hide=('sha256sum', 'shasum')):
        # A PATH that keeps the stub bin and symlinks a complete tool set the
        # installer needs, minus any hidden checksum binary. The installer sees a
        # macOS-like shell with exactly the checksum tool(s) left unhidden, so
        # hiding only sha256sum proves the shasum fallback and hiding both proves
        # the no-tool failure without pulling in the host's /usr/bin tools.
        link_root = self.root / 'lib'
        link_root.mkdir()
        # The installer runs a small POSIX tool set (bash, tar, gzip, awk, sed,
        # dirname, mktemp, install, cp, basename, rm, mkdir, tr) plus the
        # checksum tools. Link the whole standard set, minus any hidden binary,
        # so the installer sees a macOS-like shell with exactly the checksum
        # tool(s) left unhidden. Hiding only sha256sum proves the shasum
        # fallback; hiding both proves the no-tool failure.
        need = ('bash', 'tar', 'gzip', 'uname', 'dirname', 'awk', 'mktemp',
                'install', 'cp', 'basename', 'rm', 'mkdir', 'sed', 'cat',
                'tr', 'shasum')
        for name in need:
            if name in hide:
                continue
            real = shutil.which(name)
            if real is None:
                continue
            link = link_root / name
            link.symlink_to(real)
        return f'{bin_dir}:{link_root}'

    def test_fails_only_when_neither_checksum_tool_exists(self):
        # When both sha256sum and shasum are missing, the installer must fail
        # before installing any bytes, even though curl, tar and uname exist.
        bin_dir = self.root / 'bin'
        (bin_dir / 'uname').write_text(_UNAME_SCRIPT)
        (bin_dir / 'uname').chmod(0o755)
        home = self.root / 'home-darwin-no-tool'
        environment = {'HOME': str(home),
                       'PATH': self._minimal_path(bin_dir,
                                                  hide=('sha256sum', 'shasum')),
                       'LANG': 'C.UTF-8',
                       'BASEHARBOR_TEST_ARCH': 'amd64'}
        result = subprocess.run(['bash', str(INSTALLER), 'v0.0.0-test'],
                                cwd=self.root, env=environment, text=True,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        # Both tools are missing, so the installer refuses before installing.
        self.assertNotEqual(0, result.returncode, result.stdout)
        self.assertNotIn('Installed BaseHarbor to', result.stdout)
        self.assertIn('checksum tool', result.stdout)

    def test_older_baha_in_path_is_not_used_for_darwin_verification(self):
        older = self.root / 'darwin-older'
        older.mkdir()
        shadow = older / 'baha'
        shadow.write_text('#!/usr/bin/env bash\nprintf "OLDER baha\\n"\n')
        shadow.chmod(0o755)
        bin_dir = self.root / 'bin'
        uname = bin_dir / 'uname'
        uname.write_text(_UNAME_SCRIPT)
        uname.chmod(0o755)
        home = self.root / 'home-darwin-shadow'
        environment = {'HOME': str(home),
                       'PATH': f'{older}:{bin_dir}:/usr/bin:/bin',
                       'LANG': 'C.UTF-8',
                       'BASEHARBOR_TEST_ARCH': 'arm64'}
        result = subprocess.run(['bash', str(INSTALLER), 'v0.0.0-test'],
                                cwd=self.root, env=environment, text=True,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        self.assertEqual(0, result.returncode, result.stdout)
        self.assertNotIn('OLDER baha', result.stdout)
        self.assertIn('baha stub from', result.stdout)


if __name__ == '__main__':
    unittest.main()