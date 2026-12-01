// Package hookengine runs hooks for Nanite: Claude Code's hooks, as the
// harness hooks contract (github.com/hollis-labs/libs/harness/core/interception/hooks)
// describes them.
//
// The contract is the vocabulary (eleven events, the JSON a hook gets and
// gives back, allow / deny / ask, a failure mode with no default, managed >
// user > project layering). This package is the engine the contract leaves
// to the host: it reads hooks from Claude Code's settings format (config.go),
// runs every hook that matches an event through cmdhook.Runner, reads both
// the contract's flat output and Claude's native output (normalise.go),
// applies each hook's failure mode, and folds several hooks' answers into one
// (Set.Fire). The engine package decides where each event fires and what its
// outcome does; docs/hooks.md is the reference.
package hookengine
