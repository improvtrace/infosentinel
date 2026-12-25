//go:build tools

// tools.go pulls in the wire code generation tool as a dependency:
// together with the upgraded golang.org/x/tools in this module's go.mod, the wire CLI runs on Go 1.26
// (the x/tools v0.17.0 bundled with wire v0.6.0 is incompatible with Go 1.26).
// Usage: make wire (which runs bash hack/wire.sh → go run github.com/google/wire/cmd/wire)
package tools

import (
	_ "github.com/google/wire/cmd/wire"
)
