#!/bin/bash
# Build mm from this checkout, sign it, and install it at ~/.local/bin/mm.
#
# Signed because the keychain gives `mm google` its saved access only to a
# program with mm's signature. A plain `go build` would lose it. The version
# stays "dev", so nothing updates over it.
set -euo pipefail
cd "$(dirname "$0")/.."
# cgo would otherwise ask for this Mac's own macOS version.
export MACOSX_DEPLOYMENT_TARGET=12.0
DEST="${1:-$HOME/.local/bin/mm}"
TMP="$(mktemp "$(dirname "$DEST")/.mm.XXXXXX")"
trap 'rm -f "$TMP"' EXIT
CGO_ENABLED=1 go build -trimpath -o "$TMP" ./cmd/mm
scripts/sign-darwin.sh "$TMP"
chmod 755 "$TMP"
mv "$TMP" "$DEST"   # a new file: macOS kills a signed program edited in place
echo "installed $DEST ($("$DEST" --version))"
