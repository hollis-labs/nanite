//go:build !crashpoint

package crashpoint

// Enabled reports whether this build has crash points: release and default
// builds do not, so Env has no effect on them.
const Enabled = false

// Hit does nothing: this build has no crash points.
func Hit(string) {}

// Fail returns nil: this build has no crash points.
func Fail(string) error { return nil }
