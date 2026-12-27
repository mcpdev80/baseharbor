#!/usr/bin/env bash
set -euo pipefail

REPOSITORY="${BASEHARBOR_REPOSITORY:-mcpdev80/baseharbor}"
VERSION="${1:-${BASEHARBOR_VERSION:-latest}}"
INSTALL_DIR="${BASEHARBOR_INSTALL_DIR:-${HOME:-}/.local/bin}"
INSTALL_DIR="${INSTALL_DIR%/}"
MAN_DIR="${BASEHARBOR_MAN_DIR:-$(dirname -- "$INSTALL_DIR")/share/man/man1}"

fail() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

need() {
  command -v "$1" >/dev/null 2>&1 || fail "$1 is required"
}

need curl
need tar
need uname
# sha256sum is the standard checksum tool on Linux; macOS ships only shasum.
# Fall back to it and only fail when neither is available.
if command -v sha256sum >/dev/null 2>&1; then
  checksum_tool="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
  checksum_tool="shasum"
else
  fail "a sha256 checksum tool is required (install sha256sum, or use shasum -a 256 on macOS)"
fi

[ -n "${HOME:-}" ] || fail "HOME is required unless BASEHARBOR_INSTALL_DIR is set"

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$os" in
  linux) ;;
  darwin) ;;
  *) fail "unsupported operating system: $os (BaseHarbor releases currently support Linux and Darwin only)" ;;
esac

arch="$(uname -m)"
case "$arch" in
  x86_64|amd64) arch="amd64" ;;
  aarch64|arm64) arch="arm64" ;;
  *) fail "unsupported architecture: $arch" ;;
esac

archive="baseharbor_${os}_${arch}.tar.gz"
if [ "$VERSION" = "latest" ]; then
  base_url="https://github.com/${REPOSITORY}/releases/latest/download"
else
  case "$VERSION" in
    v*) ;;
    *) VERSION="v${VERSION}" ;;
  esac
  base_url="https://github.com/${REPOSITORY}/releases/download/${VERSION}"
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

printf 'Downloading BaseHarbor %s for %s/%s...\n' "$VERSION" "$os" "$arch"
curl -fsSL --retry 3 --proto '=https' --tlsv1.2 -o "$tmp/$archive" "$base_url/$archive"
curl -fsSL --retry 3 --proto '=https' --tlsv1.2 -o "$tmp/checksums.txt" "$base_url/checksums.txt"

expected="$(awk -v name="$archive" '$2 == name {print $1}' "$tmp/checksums.txt")"
[ -n "$expected" ] || fail "release checksum for $archive was not found"
if [ "$checksum_tool" = "shasum" ]; then
  actual="$(shasum -a 256 "$tmp/$archive" | awk '{print $1}')"
else
  actual="$(sha256sum "$tmp/$archive" | awk '{print $1}')"
fi
[ "$actual" = "$expected" ] || fail "checksum verification failed for $archive"

mkdir -p "$tmp/extract"
tar -xzf "$tmp/$archive" -C "$tmp/extract"
[ -x "$tmp/extract/baha" ] || fail "release archive does not contain an executable baha binary"

mkdir -p "$INSTALL_DIR"
install -m 0755 "$tmp/extract/baha" "$INSTALL_DIR/baha"

if [ -f "$tmp/extract/baha.1" ]; then
  install -d -- "$MAN_DIR"
  install -m 0644 -- "$tmp/extract/baha.1" "$MAN_DIR/baha.1"
  printf 'Installed the manual to %s\n' "$MAN_DIR/baha.1"
fi

printf 'Installed BaseHarbor to %s\n' "$INSTALL_DIR/baha"
# Verify the binary that was just installed by its full path. A bare "baha" would
# resolve an older executable earlier in PATH instead of this installation.
"$INSTALL_DIR/baha" system version

# The next documented command uses the bare name, so it needs this directory on
# PATH. Report the concrete step instead of changing shell startup files.
case ":$PATH:" in
  *":$INSTALL_DIR:"*) resolved="$(command -v baha 2>/dev/null || true)" ;;
  *) resolved="" ;;
esac
if [ -n "$resolved" ] && [ "$resolved" = "$INSTALL_DIR/baha" ]; then
  printf 'Run "baha system version" to continue.\n'
else
  printf 'Note: %s is not on your PATH yet.\n' "$INSTALL_DIR"
  printf 'Add it to this shell to continue with the bare command:\n'
  printf '  export PATH="%s:$PATH"\n' "$INSTALL_DIR"
  printf 'Add the same line to your shell startup file to keep it across sessions.\n'
fi
printf 'To uninstall later: run "baha platform destroy" first, then remove %s\n' "$INSTALL_DIR/baha"
