#!/bin/sh
# Cross-compile Pi-Hub release binaries into dist/ with checksums.
# Requires Go 1.22+ on PATH. No CGO: fully static binaries.
set -eu
cd "$(dirname "$0")/.."

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
LDFLAGS="-s -w -X main.version=$VERSION"
mkdir -p dist
export CGO_ENABLED=0

build() {
  # build <goos> <goarch> <goarm> <pkg> <out>
  echo "building $5 ($1/$2${3:+ GOARM=$3})"
  if [ -n "$3" ]; then
    GOOS="$1" GOARCH="$2" GOARM="$3" go build -trimpath -ldflags "$LDFLAGS" -o "dist/$5" "$4"
  else
    GOOS="$1" GOARCH="$2" go build -trimpath -ldflags "$LDFLAGS" -o "dist/$5" "$4"
  fi
}

# PC server
build windows amd64 "" ./cmd/pc-server pc-server-windows-amd64.exe
build windows arm64 "" ./cmd/pc-server pc-server-windows-arm64.exe
build linux   amd64 "" ./cmd/pc-server pc-server-linux-amd64
build linux   arm64 "" ./cmd/pc-server pc-server-linux-arm64

# Pi agent
build linux arm64 "" ./cmd/pi-agent pi-agent-linux-arm64
build linux arm   7  ./cmd/pi-agent pi-agent-linux-armv7
build linux amd64 "" ./cmd/pi-agent pi-agent-linux-amd64

cp README.md dist/ 2>/dev/null || true
cp scripts/install-agent.sh dist/ 2>/dev/null || true

cd dist
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum pc-server-* pi-agent-* > SHA256SUMS.txt
elif command -v shasum >/dev/null 2>&1; then
  shasum -a 256 pc-server-* pi-agent-* > SHA256SUMS.txt
fi
echo "Done. Binaries in dist/ (version $VERSION):"
ls -lh
