#!/bin/bash
# scripts/release.sh — cross-compile mm for darwin/linux × arm64/amd64,
# compute checksums, sign macOS binaries, stage for desk.meta-me.uk deploy.
#
# Usage: scripts/release.sh vX.Y.Z

set -euo pipefail

VERSION="${1:-}"
if [ -z "$VERSION" ]; then
  echo "Usage: $0 vX.Y.Z" >&2
  exit 1
fi

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

COMMIT=$(git rev-parse --short HEAD)
DATE=$(date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS="-s -w -X 'mm-cli/internal/version.Version=$VERSION' -X 'mm-cli/internal/version.Commit=$COMMIT' -X 'mm-cli/internal/version.BuildDate=$DATE'"

rm -rf dist-go
mkdir -p dist-go
# cgo would otherwise ask for this Mac's own macOS version.
export MACOSX_DEPLOYMENT_TARGET=12.0

# Explicit target list — windows is amd64-only and needs a .exe suffix, so a
# plain os×arch nested loop doesn't fit. (Windows host-management commands are
# stubbed in internal/host/*_windows.go; the rest of the CLI is fully supported.)
for TARGET in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64 windows/amd64; do
  OS="${TARGET%/*}"; ARCH="${TARGET#*/}"
  EXT=""; [ "$OS" = windows ] && EXT=".exe"
  OUT="dist-go/mm-$OS-$ARCH$EXT"
  echo "build $OS/$ARCH"
  # macOS needs cgo for the keychain (internal/google). Both architectures build on a Mac.
  CGO=0; [ "$OS" = darwin ] && [ "$(uname -s)" = Darwin ] && CGO=1
  GOOS=$OS GOARCH=$ARCH CGO_ENABLED=$CGO go build -trimpath -ldflags="$LDFLAGS" \
    -o "$OUT" ./cmd/mm
  shasum -a 256 "$OUT" | awk '{print $1}' > "$OUT.sha256"
done

# Sign macOS binaries with the stable self-signed cert. No-op if the cert
# isn't present (e.g. building on Linux); a warning is printed.
if [ "$(uname -s)" = "Darwin" ]; then
  for ARCH in arm64 amd64; do
    "$ROOT/scripts/sign-darwin.sh" "dist-go/mm-darwin-$ARCH" || true
  done

  # Build, package, and zip the mm-tray menu-bar app for the host architecture
  HOST_ARCH=$(go env GOARCH)
  echo "build tray app for darwin/$HOST_ARCH"
  TRAY_DIR="dist-go/MetaMe Tray.app"
  rm -rf "$TRAY_DIR"
  mkdir -p "$TRAY_DIR/Contents/MacOS" "$TRAY_DIR/Contents/Resources"
  cp cmd/mm-tray/assets/app.icns "$TRAY_DIR/Contents/Resources/app.icns"

  # Compile for current macOS architecture (needs CGO for systray)
  CGO_ENABLED=1 GOOS=darwin GOARCH=$HOST_ARCH go build -trimpath -ldflags="$LDFLAGS" \
    -o "$TRAY_DIR/Contents/MacOS/mm-tray" ./cmd/mm-tray

  # Create Info.plist with LSUIElement so it's a menu bar only app
  cat <<EOF > "$TRAY_DIR/Contents/Info.plist"
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.1.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleExecutable</key>
    <string>mm-tray</string>
    <key>CFBundleIconFile</key>
    <string>app</string>
    <key>CFBundleIdentifier</key>
    <string>uk.meta-me.tray</string>
    <key>CFBundleName</key>
    <string>MetaMe Tray</string>
    <key>CFBundlePackageType</key>
    <string>APPL</string>
    <key>CFBundleShortVersionString</key>
    <string>${VERSION#v}</string>
    <key>LSUIElement</key>
    <string>1</string>
    <key>NSHighResolutionCapable</key>
    <true/>
</dict>
</plist>
EOF

  # Sign the executable in the app bundle
  MM_SIGN_IDENTIFIER="uk.meta-me.tray" "$ROOT/scripts/sign-darwin.sh" "$TRAY_DIR/Contents/MacOS/mm-tray" || true

  # Zip the app bundle so it can be distributed easily via download
  echo "zipping tray app to dist-go/MetaMe-Tray-darwin-$HOST_ARCH.zip"
  (cd dist-go && zip -q -r "MetaMe-Tray-darwin-$HOST_ARCH.zip" "MetaMe Tray.app")
  rm -rf "$TRAY_DIR"
fi

# Single SHA256SUMS file the installer can verify against — every published asset, not the
# per-file .sha256 sidecars.
#
# The tray zip must be in here. It used to be built, staged and served while this globbed
# only mm-*, so the one asset that ships as a signed .app was the one asset nobody could
# check. mm-tray's updater refuses to unpack anything absent from this file, which turned a
# silent gap into a hard failure the first time the tray tried to update itself.
(cd dist-go && shasum -a 256 $(ls mm-* MetaMe-Tray-*.zip 2>/dev/null | grep -v '\.sha256$') > SHA256SUMS)

# Tag the commit this release was built from. Eight releases (v0.1.1…v0.2.5)
# had to be backfilled on 2026-09-08 by reading the version stamp back out of
# the published binaries, because nothing here ever recorded the mapping — so
# `git log v0.2.3..v0.2.4` was impossible. Not pushed from a build script;
# `git push origin $VERSION` is left to the caller.
if git rev-parse -q --verify "refs/tags/$VERSION" >/dev/null; then
  echo "tag $VERSION already exists at $(git rev-parse --short "$VERSION^{commit}")"
else
  git tag -a "$VERSION" -m "mm $VERSION — released $DATE" "$COMMIT"
  echo "tagged $VERSION -> $COMMIT   (push it: git push origin $VERSION)"
fi

echo ""
echo "Built $(ls dist-go/mm-* | wc -l | tr -d ' ') binaries in dist-go/:"
ls -la dist-go/ | grep -E '^-' | awk '{printf "  %s  %s\n", $5, $NF}'

# Stage for the hub deploy.
DEST="$HOME/Documents/dev/meta-me.uk/static/dist/mm/$VERSION"
if [ -d "$HOME/Documents/dev/meta-me.uk/static/dist" ]; then
  mkdir -p "$DEST"
  cp dist-go/mm-* dist-go/SHA256SUMS "$DEST/"
  if [ -f dist-go/MetaMe-Tray-* ]; then
    cp dist-go/MetaMe-Tray-* "$DEST/"
  fi
  echo "$VERSION" > "$HOME/Documents/dev/meta-me.uk/static/dist/mm/latest"
  # Stage the installer alongside the binaries. Without this the served copy at
  # meta-me.uk/install.sh drifts from this repo — which is exactly how it ended
  # up as a stale root-requiring script while this one installed to ~/.mm/bin.
  cp "$ROOT/scripts/install.sh" "$HOME/Documents/dev/meta-me.uk/static/install.sh"
  echo ""
  echo "Staged at $DEST"
  echo "Staged installer at meta-me.uk/static/install.sh"
  echo "Next: commit + push the static dir in meta-me.uk, then 'npm run deploy' there"
  echo "      and 'git push origin $VERSION' here"
else
  echo ""
  echo "(meta-me.uk static dir not found at \$HOME — staging skipped)"
fi
