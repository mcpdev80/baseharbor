#!/bin/bash
set -euo pipefail

# Install Caddy binary for PKI rotation tests (card 0430-017).
# Downloads the latest stable release from official Caddy releases.

# Query GitHub API for the latest release
LATEST_RELEASE=$(curl -sL "https://api.github.com/repos/caddyserver/caddy/releases/latest" | python3 -c "import json, sys; print(json.load(sys.stdin).get('tag_name', 'v2.8.4').lstrip('v'))")
CADDY_VERSION="${LATEST_RELEASE:-2.8.4}"

CADDY_ASSET="caddy_${CADDY_VERSION}_linux_amd64.tar.gz"
CADDY_URL="https://github.com/caddyserver/caddy/releases/download/v${CADDY_VERSION}/${CADDY_ASSET}"
CADDY_PATH="${RUNNER_TEMP:-/tmp}/caddy"

if [ -x "$CADDY_PATH" ]; then
  echo "Caddy already installed at $CADDY_PATH"
  exit 0
fi

echo "Downloading Caddy v${CADDY_VERSION}..."
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

curl --fail --silent --show-error --location "$CADDY_URL" -o "$tmp/$CADDY_ASSET"
tar -xzf "$tmp/$CADDY_ASSET" -C "$tmp" caddy
install -D -m 0755 "$tmp/caddy" "$CADDY_PATH"

echo "Verifying Caddy installation..."
"$CADDY_PATH" version

echo "Caddy installed successfully at $CADDY_PATH"
