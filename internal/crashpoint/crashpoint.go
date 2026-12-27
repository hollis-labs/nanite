// Package crashpoint holds the process at a named point, for tests that kill
// a real process there (SIGKILL) and check what a restart recovers. It does
// nothing unless NANITE_TEST_CRASHPOINT names the point.
package crashpoint

import (
	"fmt"
	"os"
	"time"
)

// Env names the point to hold at.
const Env = "NANITE_TEST_CRASHPOINT"

// The points.
const (
	// FoldProjecting is inside the projection of a message that stores
	// pending input: its transcript record is fsynced, its index transaction
	// (which inserts the message and clears the input) not committed.
	FoldProjecting = "fold-projecting"
)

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
