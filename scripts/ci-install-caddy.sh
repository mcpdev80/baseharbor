#!/bin/bash
set -euo pipefail

# Install Caddy binary for PKI rotation tests (card 0430-017).
# Downloads a pinned version from official Caddy releases and places it in the expected location.

CADDY_VERSION="2.8.9"
CADDY_URL="https://github.com/caddyserver/caddy/releases/download/v${CADDY_VERSION}/caddy_${CADDY_VERSION}_linux_amd64"
CADDY_PATH="${RUNNER_TEMP:-/tmp}/caddy"

if [ -x "$CADDY_PATH" ]; then
  echo "Caddy already installed at $CADDY_PATH"
  exit 0
fi

echo "Downloading Caddy ${CADDY_VERSION}..."
curl -sSL "$CADDY_URL" -o "$CADDY_PATH"
chmod +x "$CADDY_PATH"

echo "Verifying Caddy installation..."
"$CADDY_PATH" version

echo "Caddy installed successfully at $CADDY_PATH"