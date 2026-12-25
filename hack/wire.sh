#!/usr/bin/env bash
# Generate the wire dependency-injection code (cmd/infosentinel/wire.go → wire_gen.go)
#
# The wire CLI is pulled in as a module dependency through hack/tools/tools.go (instead of a direct @latest install):
# the golang.org/x/tools v0.17.0 pinned by wire v0.6.0 is incompatible with Go 1.26,
# and this module has already upgraded x/tools, so go run resolves it straight from the current module.
set -euo pipefail
cd "$(dirname "$0")/.."

echo "==> wire gen"
go run github.com/google/wire/cmd/wire gen ./backend/cmd/infosentinel
echo "==> done: backend/cmd/infosentinel/wire_gen.go"
