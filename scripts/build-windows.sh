#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

if [[ $# -ge 1 && -n "$1" ]]; then
  echo "$1" > VERSION
fi

VERSION="$(tr -d '[:space:]' < VERSION)"
BUILD_DATE="$(date -u +"%Y-%m-%d %H:%M UTC")"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || true)"

LDFLAGS="-s -w -H=windowsgui -X 'geosort/internal/version.Version=${VERSION}' -X 'geosort/internal/version.BuildDate=${BUILD_DATE}'"
if [[ -n "${COMMIT}" ]]; then
  LDFLAGS="${LDFLAGS} -X 'geosort/internal/version.Commit=${COMMIT}'"
fi

mkdir -p dist

echo "Running tests for GeoSort v${VERSION}..."
go test ./...

AMD64_OUT="dist/geosort-v${VERSION}-windows-amd64.exe"
ARM64_OUT="dist/geosort-v${VERSION}-windows-arm64.exe"

echo "Building ${AMD64_OUT}..."
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags="${LDFLAGS}" -o "${AMD64_OUT}" .
cp "${AMD64_OUT}" dist/geosort.exe

echo "Building ${ARM64_OUT}..."
CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build -ldflags="${LDFLAGS}" -o "${ARM64_OUT}" .
cp "${ARM64_OUT}" dist/geosort-arm64.exe

echo "Built GeoSort v${VERSION} (${BUILD_DATE}):"
ls -lh "${AMD64_OUT}" "${ARM64_OUT}" dist/geosort.exe dist/geosort-arm64.exe
