//go:build crashpoint

// Package crashpoint holds the process at a named point, for tests that kill
// a real process there (SIGKILL) and check what a restart recovers. Only a
// binary built with the crashpoint tag has it: go test -tags crashpoint. In
// that build it does nothing unless NANITE_TEST_CRASHPOINT names the point;
// in any other build Hit does nothing at all (off.go).
package crashpoint

import (
	"fmt"
	"os"
	"time"
)

// Enabled reports whether this build has crash points.
const Enabled = true

var at = os.Getenv(Env)

// Hit holds the process forever at point name when Env names it, after
// writing "nanite: crashpoint <name>" to stderr for the test to wait on.
func Hit(name string) {
	if at == "" || at != name {
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "nanite: crashpoint %s\n", name)
	for {
		time.Sleep(time.Hour)
	}
}
