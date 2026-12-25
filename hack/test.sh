#!/usr/bin/env bash
# Run all Go tests (with the race detector)
set -euo pipefail
cd "$(dirname "$0")/.."
go test -race ./...
