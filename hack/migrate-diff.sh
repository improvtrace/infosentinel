#!/usr/bin/env bash
# Generate an ent versioned migration file: after a schema change, append <UTC timestamp>_<NAME>.sql to the migration directory
# and update atlas.sum. The implementation lives in backend/cmd/migrate-diff (replayed on an in-memory database, never touching a real one).
#
# Usage: hack/migrate-diff.sh add_tags   (invoked through make migrate-diff NAME=add_tags)
set -euo pipefail
cd "$(dirname "$0")/.."

name="${1:-changes}"
echo "==> ent migrate diff (name=$name)"
go run ./backend/cmd/migrate-diff -name "$name"
