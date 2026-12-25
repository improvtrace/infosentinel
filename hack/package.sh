#!/usr/bin/env bash
# One-step packaging: build the frontend + backend → assemble the package (artifacts/dist/infosentinel-<version>-<os>-<arch>.tar.gz)
#
# Package contents:
#   bin/infosentinel            the binary
#   config/config.example.yaml  config template (bootstrap section; runtime paths are decided by config.yaml)
#   scripts/install.sh          one-step install (defaults to /usr/local/infosentinel, override with PREFIX)
#   scripts/uninstall.sh        one-step uninstall
#   scripts/infosentinel.service systemd unit template
#   README.md
set -euo pipefail
cd "$(dirname "$0")/.."

echo "==> Frontend build"
( cd frontend && npm ci --no-audit --no-fund && npm run build )

echo "==> Backend build"
VERSION=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m | sed 's/aarch64/arm64/; s/x86_64/amd64/')
NAME="infosentinel-${VERSION}-${OS}-${ARCH}"
STAGE="artifacts/dist/${NAME}"

rm -rf "$STAGE" "${STAGE}.tar.gz"
mkdir -p "$STAGE/bin" "$STAGE/config" "$STAGE/scripts"

echo "==> 编译(版本=${VERSION})"
LDFLAGS="-s -w -X main.version=${VERSION}"
GOOS=${GOOS:-$OS} GOARCH=${GOARCH:-$ARCH} go build -ldflags "${LDFLAGS}" \
  -o "$STAGE/bin/infosentinel" ./backend/cmd/infosentinel

cp config.example.yaml "$STAGE/config/config.example.yaml"
cp hack/deploy/install.sh "$STAGE/scripts/install.sh"
cp hack/deploy/uninstall.sh "$STAGE/scripts/uninstall.sh"
cp hack/deploy/infosentinel.service "$STAGE/scripts/infosentinel.service"
cp README.md "$STAGE/"

chmod +x "$STAGE/scripts/"*.sh "$STAGE/bin/infosentinel"

echo "==> 归档"
mkdir -p artifacts/dist
tar -czf "artifacts/dist/${NAME}.tar.gz" -C artifacts/dist "${NAME}"
rm -rf "$STAGE"

echo "==> 打包完成: artifacts/dist/${NAME}.tar.gz"
