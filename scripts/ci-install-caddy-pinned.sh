#!/bin/bash
set -euo pipefail

# Install Caddy 2.11.4 binary for gateway adapt tests (card 0430-020).
# This pinned version is required for TestRenderedGatewayCaddyfileAdaptsWithPinnedCaddy
# to verify the rendered Caddyfile against the actual production Caddy version.

CADDY_VERSION="2.11.4"
CADDY_ASSET="caddy_${CADDY_VERSION}_linux_amd64.tar.gz"
CADDY_URL="https://github.com/caddyserver/caddy/releases/download/v${CADDY_VERSION}/${CADDY_ASSET}"
CADDY_PATH="${RUNNER_TEMP:-/tmp}/caddy-${CADDY_VERSION}"

if [ -x "$CADDY_PATH" ]; then
  echo "Caddy ${CADDY_VERSION} already installed at $CADDY_PATH"
  exit 0
fi

echo "Downloading Caddy v${CADDY_VERSION}..."
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

curl --fail --silent --show-error --location "$CADDY_URL" -o "$tmp/$CADDY_ASSET"
tar -xzf "$tmp/$CADDY_ASSET" -C "$tmp" caddy
install -D -m 0755 "$tmp/caddy" "$CADDY_PATH"

echo "Verifying Caddy installation..."
"$CADDY_PATH" version | grep -q "$CADDY_VERSION" || {
  echo "ERROR: Expected Caddy version ${CADDY_VERSION}, but got:"
  "$CADDY_PATH" version
  exit 1
}

echo "Caddy ${CADDY_VERSION} installed successfully at $CADDY_PATH"