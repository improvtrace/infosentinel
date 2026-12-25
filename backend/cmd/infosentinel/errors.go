// Domain error constructors (kept in one place so the wording stays consistent).
// Exit signals (SIGINT/SIGTERM) are awaited and handled centrally by the kratos app.
package main

import (
	"fmt"

	"github.com/tomasgdl/infosentinel/backend/internal/artifact"
)

func errSubscriptionNotFound(name string) error {
	return fmt.Errorf("subscription %q not found", name)
}

func errSubscriptionRunning(name string) error {
	return fmt.Errorf("subscription %q is already running", name)
}

// errSubscriptionsBusy is the reason a config write is rejected: a hot reload would replace
// the runner, running tasks would be invisible to the new runner, and the concurrency guard
// would stop working.
func errSubscriptionsBusy() error {
	return fmt.Errorf("a subscription is running, wait for it to finish before saving the config")
}

func errTargetNotFound(name string) error {
	return fmt.Errorf("push target %q not found", name)
}

// testSpaceName returns the name of the artifact space used for test delivery (in-app message mode):
// the first configured space; it returns an empty string when no space is configured (the pusher
// then reports a clear error).
func testSpaceName(spaces *artifact.Spaces) string {
	names := spaces.Names()
	if len(names) == 0 {
		return ""
	}
	return names[0]
}
