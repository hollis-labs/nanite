package shell

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/syntax"
)

// The denylist blocks obvious shell accidents before tool authorization, even
// in YOLO mode. It parses the command as Bash (the runner executes it with
// `bash -c`) and checks every simple command that could run: each element of a
// list or pipeline, subshells, blocks, function and loop bodies, command and
// process substitutions, and the scripts handed to `bash -c`, `eval`, `ssh`,
// heredocs and the like. It provides no filesystem isolation.
//
// Each command is normalised before matching: quoting and escapes are resolved
// ('rm', r""m, \rm, $'\x72m'), brace expansion is applied, environment
// assignments and wrappers (env, sudo, nice, timeout, xargs, ...) are peeled
// off, the binary's directory is dropped (/bin/rm) and its name is compared
// case-insensitively (case-insensitive filesystems run RM as rm).
//
// Fail-closed decisions, for what static analysis cannot see:
//   - a command (or nested script) that does not parse, or that the parser
//     may read differently from Bash, is blocked;
//   - nesting deeper than maxDepth is blocked;
//   - a command with more than maxLaterCommands later words that need their
//     arguments read as commands (rm, dd, bash, $X, ...), or with more than
//     maxLaterCommands values it runs (an ex command's ! commands), is
//     blocked;
//   - a command name that is not static ($X, $(...)) is checked against the
//     argument predicates of the rules that are distinctive on their own
//     (`$X -rf /` is blocked, `$EDITOR notes.txt` is not);
//   - a script whose text is not static (`bash -c "$X"`, `eval "$X"`) is checked
//     with its dynamic parts as unknown words, and blocked if they come from
//     curl or wget;
//   - function bodies are checked whether or not the function is called.
//
// v1 compatibility: after the structured rules, v1's own check runs on the
// raw command text, exactly as v1 ran it (checkV1, denylist_v1.go). A v1
// match can be excused only when the whole command is in a conservative
// subset (one line, no backslash, no # outside quotes, no heredoc or
// herestring, no $'...' or $"...", balanced quotes; inSubset), found by a byte
// scan independent of the parser; outside it v1's verdict stands. Inside it a
// match is excused only when it lies entirely in text that provably never
// runs: an argument, heredoc or herestring of a text command (echo, grep,
// cat, ...) or a git commit message, whose output is not consumed. So no
// command v1 blocked is allowed unless v1 matched such text. The structured
// rules, and the values tools are known to run (denylist_args.go), catch what
// v1 missed.
//
// What it does not try: tracking variable values (X=rm; $X -rf /), reading
// script files (bash ./x.sh, source x.sh), or understanding other languages
// beyond the shell commands quoted in python -c / perl -e style one-liners.

const (
	maxDepth  = 16  // nested scripts (bash -c 'bash -c ...') before giving up
	maxFields = 256 // fields one word may brace-expand into
	// maxLaterCommands is how many later words of one command that need
	// their arguments read (rm, dd, bash, ...) are checked as commands.
	maxLaterCommands = 64
	// dynamicWord stands for a part of a word whose value is only known at
	// run time when that word is re-parsed as a script.
	dynamicWord = "${NANITE_DYNAMIC}"
)

// CheckDenylist reports whether command must not run, and why.
func CheckDenylist(command string) (blocked bool, reason string) {
	v := checkTop(command)
	if v != nil {
		return true, "blocked by denylist: " + v.reason + " (" + v.where + ")"
	}
	return false, ""
}

// checkTop applies the structured rules, then v1's check on the raw text
// (checkV1).
func checkTop(command string) *verdict {
	// A NUL byte cannot reach Bash (exec refuses it, and a C string would end
	// there), and it is the marker expandWord uses for $IFS splits.
	if strings.ContainsRune(command, 0) {
		return &verdict{reason: "command could not be parsed", where: "NUL byte", parse: true}
	}
	file, v := parseScript(command, 0)
	if v != nil {
		return v
	}
	if v := checkNode(file, 0); v != nil {
		return v
	}
	return checkV1(command, file)
}

type verdict struct {
	reason string
	where  string
	parse  bool // the script did not parse, rather than matched a rule
}

// field is one argument after expansion. A dynamic field holds dynamicWord
// where its unknown parts were.
type field struct {
	text    string
	dynamic bool
	word    *syntax.Word // the source word, nil for fields split from strings
}

// denyRule is one structured matcher: a command name and, optionally, a
// predicate over its arguments.
type denyRule struct {
	reason string
	name   func(string) bool
	args   func([]field) bool
	// argsOnly rules also apply when the command name is not static: their
	// arguments are distinctive enough on their own.
	argsOnly bool
}

var denyRules = []denyRule{
	{reason: "recursive delete of root filesystem", name: is("rm"), argsOnly: true,
		args: func(a []field) bool { return rmRecursive(a) && anyOperand(a, isRootPath) }},
	{reason: "recursive delete of home directory", name: is("rm"), argsOnly: true,
		args: func(a []field) bool { return rmRecursive(a) && anyOperand(a, isHomePath) }},
	// Kept from v1, whose "rm -rf /", "rm -rf ~" and "rm -rf $HOME" matched
	// every path below them.
	{reason: "recursive delete of an absolute path", name: is("rm"),
		args: func(a []field) bool { return rmRecursive(a) && anyOperand(a, isAbsolutePath) }},
	{reason: "recursive delete inside home directory", name: is("rm"),
		args: func(a []field) bool { return rmRecursive(a) && anyOperand(a, isUnderHome) }},
	{reason: "filesystem format command", name: func(n string) bool {
		return n == "mkfs" || strings.HasPrefix(n, "mkfs.") || n == "mke2fs" || n == "newfs" || strings.HasPrefix(n, "newfs_")
	}},
	{reason: "raw disk write (dd)", name: is("dd"), argsOnly: true, args: func(a []field) bool {
		return slices.ContainsFunc(a, func(f field) bool {
			v, ok := strings.CutPrefix(strings.ToLower(f.text), "of=")
			return ok && !f.dynamic && isDevicePath(v)
		})
	}},
	// Kept from v1's "dd if=" pattern.
	{reason: "dd copy (v1 dd if= pattern)", name: is("dd"), args: func(a []field) bool {
		return slices.ContainsFunc(a, func(f field) bool { return strings.HasPrefix(strings.ToLower(f.text), "if=") })
	}},
	{reason: "system shutdown", name: is("shutdown")},
	{reason: "system reboot", name: is("reboot")},
	{reason: "system halt", name: is("halt")},
	{reason: "system poweroff", name: is("poweroff")},
	{reason: "system shutdown or reboot (init 0/6)", name: is("init", "telinit"), args: firstOperandIs("0", "6")},
	{reason: "system shutdown or reboot (systemctl)", name: is("systemctl"),
		args: firstOperandIs("reboot", "poweroff", "halt", "kexec", "soft-reboot")},
	{reason: "recursive permission change on root", name: is("chmod"), argsOnly: true, args: func(a []field) bool {
		o := parseOpts(a)
		return (o.short('R') || o.long("recursive", 3)) && anyOperand(a, isRootPath)
	}},
	// Kept from v1's "chmod -R 777 /", which matched every path below /.
	{reason: "recursive permission change on an absolute path", name: is("chmod"), args: func(a []field) bool {
		o := parseOpts(a)
		return (o.short('R') || o.long("recursive", 3)) && anyOperand(a, isAbsolutePath)
	}},
	{reason: "recursive ownership change", name: is("chown"), args: func(a []field) bool {
		o := parseOpts(a)
		return o.short('R') || o.long("recursive", 3)
	}},
	{reason: "move root filesystem", name: is("mv"), argsOnly: true, args: func(a []field) bool {
		o := parseOpts(a)
		sources := o.operands
		if !o.short('t') && !o.long("target-directory", 3) && len(sources) > 0 {
			sources = sources[:len(sources)-1]
		}
		return slices.ContainsFunc(sources, isRootPath)
	}},
	{reason: "raw disk overwrite", name: is("tee"), args: func(a []field) bool { return anyOperand(a, isDeviceField) }},
}

const (
	reasonForkBomb  = "fork bomb"
	reasonRemote    = "pipe remote script to shell"
	reasonDiskWrite = "raw disk overwrite"
)

// v1Patterns is the v1 denylist (v0.19.0, internal/shell/denylist.go), kept
// verbatim. v1 lower-cased the command and blocked it if it contained any
// pattern. v2 applies them to the command that runs (checkV1Anchored) and to
// interpreter one-liners (checkInlineCode).
var v1Patterns = []struct {
	pattern string
	reason  string
}{
	{"rm -rf /", "recursive delete of root filesystem"},
	{"rm -rf /*", "recursive delete of root filesystem"},
	{"rm -rf ~", "recursive delete of home directory"},
	{"rm -rf $HOME", "recursive delete of home directory"},
	{"mkfs", "filesystem format command"},
	{"dd if=", "raw disk write (dd)"},
	{"dd of=/dev", "raw disk write (dd)"},
	{"shutdown", "system shutdown"},
	{"reboot", "system reboot"},
	{"halt", "system halt"},
	{"poweroff", "system poweroff"},
	{"init 0", "system shutdown (init 0)"},
	{"init 6", "system reboot (init 6)"},
	{":(){ :|:& };:", "fork bomb"},
	{"chmod -R 777 /", "recursive permission change on root"},
	{"chown -R", "recursive ownership change"},
	{"curl | sh", "pipe remote script to shell"},
	{"curl | bash", "pipe remote script to shell"},
	{"wget | sh", "pipe remote script to shell"},
	{"wget | bash", "pipe remote script to shell"},
	{"> /dev/sda", "raw disk overwrite"},
	{"> /dev/disk", "raw disk overwrite"},
	{"mv / ", "move root filesystem"},
	{"mv /* ", "move root filesystem contents"},
}

// v1MaxLen is the length of v1's longest pattern.
var v1MaxLen = func() int {
	n := 0
	for _, p := range v1Patterns {
		n = max(n, len(p.pattern))
	}
	return n
}()

// checkV1Anchored applies v1's patterns to a command that runs: its name and
// arguments joined by single spaces, lower-cased, must not start with one. A
// pattern that is a single word must match the whole name, so asphalt and
// mkfs-notes stay allowed. Dynamic arguments keep their source text, as v1
// saw it ($HOMEDIR).
func checkV1Anchored(name string, args []field) *verdict {
	// Only a prefix as long as the longest pattern matters; stopping there
	// keeps checking later words linear in the number of words.
	var b strings.Builder
	b.WriteString(name)
	for _, a := range args {
		if b.Len() > v1MaxLen {
			break
		}
		b.WriteString(" " + sourceText(a))
	}
	joined := strings.ToLower(b.String())
	for _, p := range v1Patterns {
		pat := strings.ToLower(p.pattern)
		if !strings.HasPrefix(joined, pat) {
			continue
		}
		if !strings.Contains(pat, " ") && len(joined) > len(pat) && joined[len(pat)] != ' ' {
			continue
		}
		return &verdict{reason: p.reason, where: "matches v1 pattern " + strconv.Quote(p.pattern)}
	}
	return nil
}

// sourceText is a field's value, or for a dynamic field its source word.
func sourceText(f field) string {
	if !f.dynamic || f.word == nil {
		return f.text
	}
	var b strings.Builder
	if err := syntax.NewPrinter().Print(&b, f.word); err != nil {
		return f.text
	}
	return b.String()
}

var shells = []string{
	"sh", "bash", "rbash", "zsh", "dash", "ksh", "ksh93", "mksh", "oksh", "loksh", "pdksh", "posh", "ash", "yash",
	"fish", "csh", "tcsh", "elvish", "xonsh", "nu",
}

var fetchers = []string{"curl", "wget", "fetch"}

func is(names ...string) func(string) bool {
	return func(n string) bool { return slices.Contains(names, n) }
}

// checkScript parses src as Bash and checks everything in it that would run.
func checkScript(src string, depth int) *verdict {
	file, v := parseScript(src, depth)
	if v != nil {
		return v
	}
	return checkNode(file, depth)
}

// parseScript parses src as Bash, failing closed on what it cannot read as
// Bash would.
func parseScript(src string, depth int) (*syntax.File, *verdict) {
	if depth > maxDepth {
		return nil, &verdict{reason: "shell nesting too deep to analyze", where: clip(src), parse: true}
	}
	// The parser reads backslash, CR, LF as a line continuation; Bash reads an
	// escaped CR and then a newline that ends the command, so
	// `echo x \<CR><LF>rm -rf /` runs the rm.
	if strings.Contains(src, "\\\r") {
		return nil, &verdict{reason: "command could not be parsed", where: "backslash before a carriage return", parse: true}
	}
	// Bash ends a comment at the newline, and a backslash in it does nothing;
	// the parser reads a comment's trailing backslash-newline as a line
	// continuation, so `echo x # \` + "\n" + `reboot` reads as echo x reboot
	// (review round 8). Rather than find comments (syntax.Walk skips some), a
	// line that holds a # and ends in a backslash fails closed.
	if commentContinued(src) {
		return nil, &verdict{reason: "command could not be parsed", where: "line with # ends in a backslash", parse: true}
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash), syntax.KeepComments(true)).Parse(strings.NewReader(src), "")
	if err != nil {
		return nil, &verdict{reason: "command could not be parsed", where: clip(err.Error()), parse: true}
	}
	if pos, ok := misreadComment(file, src); ok {
		return nil, &verdict{reason: "command could not be parsed", where: "ambiguous comment at " + pos.String(), parse: true}
	}
	if v := misreadHeredoc(file, src); v != nil {
		return nil, v
	}
	return file, nil
}

// misreadHeredoc finds a heredoc whose end Bash and the parser may place
// differently; the lines between would be heredoc text to the checker but run
// in Bash. Rather than model Bash, only heredocs both read alike are analyzed;
// every other one fails closed:
//   - The delimiter is a plain word of [A-Za-z0-9_], bare or in one pair of
//     single or double quotes. Bash compares lines with the delimiter after quote removal, so
//     "E\$F" ends at E$F and $'E\x4fF' at EOF, while the parser (mvdan.cc/sh
//     v3.14.1) waits for the undecoded text. A backslash, $, nested quotes or
//     $'...' anywhere in the delimiter fail closed.
//   - In an unquoted heredoc Bash joins a backslash-newline before it compares
//     a line with the delimiter, so `EO\` + "\n" + `F` (or `EOF\` and an empty
//     line) ends it for Bash, while the parser reads on to a later EOF. A
//     backslash-newline in the body fails closed, and so does one at the
//     start of any heredoc body, which the parser leaves out of the body.
func misreadHeredoc(file *syntax.File, src string) *verdict {
	var v *verdict
	syntax.Walk(file, func(n syntax.Node) bool {
		r, ok := n.(*syntax.Redirect)
		if v != nil || !ok || (r.Op != syntax.Hdoc && r.Op != syntax.DashHdoc) || r.Word == nil {
			return v == nil
		}
		delim := sourceRange(src, r.Word, 0)
		switch {
		case strings.Contains(delim, "\\\n"):
			v = heredocVerdict(whereHeredocJoin, delim)
		case !plainDelimiter.MatchString(delim):
			v = heredocVerdict("heredoc with an unusual delimiter cannot be analyzed", delim)
		case r.Hdoc != nil && strings.HasSuffix(src[:min(r.Hdoc.Pos().Offset(), uint(len(src)))], "\\\n"):
			// The body starts with a backslash-newline: Bash joins it with
			// the next line, which may be the delimiter.
			v = heredocVerdict(whereHeredocJoin, delim)
		case delim[0] == '\'' || delim[0] == '"':
			// A quoted heredoc joins no lines; its end is the literal line.
		case r.Hdoc != nil && strings.Contains(sourceRange(src, r.Hdoc, 1), "\\\n"):
			// One byte past the body: a last body line ending in a
			// backslash joins the delimiter line in Bash.
			v = heredocVerdict(whereHeredocJoin, delim)
		}
		return v == nil
	})
	return v
}

const whereHeredocJoin = "heredoc with line continuation cannot be analyzed"

// heredocVerdict fails a heredoc closed as a command that could not be
// parsed, like the other places where the parser and Bash may disagree.
func heredocVerdict(why, delim string) *verdict {
	return &verdict{reason: "command could not be parsed", where: why + ": <<" + clip(delim), parse: true}
}

// plainDelimiter is a heredoc delimiter that Bash and the parser compare
// alike: a plain word, bare or in one pair of quotes.
var plainDelimiter = regexp.MustCompile(`^(?:[A-Za-z0-9_]+|'[A-Za-z0-9_]+'|"[A-Za-z0-9_]+")$`)

// sourceRange returns the source text of node and up to extra bytes after it.
func sourceRange(src string, node syntax.Node, extra uint) string {
	from, to := node.Pos().Offset(), node.End().Offset()+extra
	to = min(to, uint(len(src)))
	if from > to {
		return ""
	}
	return src[from:to]
}

// misreadComment finds a comment that Bash would not see: Bash starts a
// comment only at the start of a word, but the parser (mvdan.cc/sh v3.14.1)
// also ends a word at # inside ( ... ) after a parameter expansion, a
// substitution or a process substitution, so `( echo $a#; rm -rf /` + "\n)"
// would hide the rm. A # that follows a word character or the end of a word
// part is mid-word; such a command fails closed.
func misreadComment(file *syntax.File, src string) (syntax.Pos, bool) {
	partEnds := map[uint]bool{}
	var comments []syntax.Pos
	syntax.Walk(file, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Comment:
			comments = append(comments, n.Hash)
		case syntax.WordPart:
			partEnds[n.End().Offset()] = true
		}
		return true
	})
	for _, hash := range comments {
		off := hash.Offset()
		if off > uint(len(src)) {
			continue
		}
		// Bash drops a backslash-newline before splitting words, so look
		// past line continuations: $a\<newline># is mid-word too.
		for off >= 2 && src[off-1] == '\n' && continuation(src[:off-1]) {
			off -= 2
		}
		if off > 0 && (partEnds[off] || !strings.ContainsRune(" \t\n;&|()<>", rune(src[off-1]))) {
			return hash, true
		}
	}
	return syntax.Pos{}, false
}

// commentContinued reports a line of src, before a newline, that holds a #
// and ends in a backslash.
func commentContinued(src string) bool {
	for line := range strings.Lines(src) {
		if strings.HasSuffix(line, "\\\n") && strings.Contains(line, "#") {
			return true
		}
	}
	return false
}

// continuation reports whether s ends in an unescaped backslash.
func continuation(s string) bool {
	n := len(s) - len(strings.TrimRight(s, `\`))
	return n%2 == 1
}

func checkNode(node syntax.Node, depth int) *verdict {
	var v *verdict
	// A pipeline is checked once, as a whole, at its outermost pipe; the
	// pipes nested in it are skipped (checking each would be quadratic).
	inner := map[*syntax.BinaryCmd]bool{}
	syntax.Walk(node, func(n syntax.Node) bool {
		if v != nil {
			return false
		}
		switch n := n.(type) {
		case *syntax.Stmt:
			v = checkRedirects(n.Redirs)
			if call, ok := n.Cmd.(*syntax.CallExpr); ok && v == nil {
				v = checkArgv(expandWords(call.Args), n.Redirs, depth)
			}
		case *syntax.BinaryCmd:
			if (n.Op == syntax.Pipe || n.Op == syntax.PipeAll) && !inner[n] {
				v = checkPipeline(n, depth, inner)
			}
		case *syntax.FuncDecl:
			v = checkForkBomb(n)
		case *syntax.Assign:
			v = checkAssign(n, depth)
		}
		return v == nil
	})
	return v
}

// checkArgv checks one simple command after expansion: the command that runs
// once wrappers are peeled off and, unless it is a pureText command, each of
// its later words as the start of a command (commandStarts), and variables
// its wrappers set that hold a command (env GIT_PAGER=...).
func checkArgv(argv []field, redirs []*syntax.Redirect, depth int) *verdict {
	full := argv
	argv = unwrap(argv)
	if len(argv) == 0 {
		return nil
	}
	starts, overflow := commandStarts(argv)
	for _, c := range starts {
		if v := checkCommand(c, redirs, depth); v != nil {
			return v
		}
	}
	// Assignments that wrappers make (env GIT_SSH_COMMAND=...) of variables
	// that hold a command.
	if aliases(argv, full) {
		for _, w := range full[:len(full)-len(argv)] {
			if v := checkEnvAssignment(w, depth); v != nil {
				return v
			}
		}
	}
	if overflow {
		return &verdict{reason: "too many nested commands to analyze", where: describe(argv), parse: true}
	}
	return nil
}

// heavyCommand reports a command name whose check reads its arguments: a
// dynamic name, a rule with an argument predicate, or a command handled
// specially by checkCommand.
func heavyCommand(f field) bool {
	if f.dynamic {
		return true
	}
	name := commandName(f.text)
	if slices.Contains(shells, name) || isInterpreter(name) || isAwk(name) ||
		slices.Contains([]string{"eval", "source", ".", "trap", "alias", "su", "runuser", "script", "ssh", "watch", "find"}, name) {
		return true
	}
	return slices.ContainsFunc(denyRules, func(r denyRule) bool { return r.args != nil && r.name(name) })
}

// commandStarts returns the commands an unwrapped argv may run: argv itself
// and, unless it is a pureText command, each later word as the start of a
// command. That closes the gap left by wrappers the parser does not know
// (strace, fakeroot, flock, make, parallel, ...): v1 matched its patterns
// anywhere in the text, so `strace rm -rf /tmp/x` was blocked, and the rm does
// run. A word with blanks in it is a single quoted argument, not a command
// name, so it is not a start here; checkV1 still matches v1's patterns inside
// it, so `foo 'rm -rf /'` is blocked as in v1.
//
// Checking a later word that is a wrapper or a heavyCommand reads the rest of
// argv, so past maxLaterCommands of those it stops and reports overflow
// rather than take quadratic time; the caller fails closed.
func commandStarts(argv []field) (starts [][]field, overflow bool) {
	if len(argv) == 0 {
		return nil, false
	}
	starts = [][]field{argv}
	if pureCommand(argv) || scriptCommand(argv) {
		return starts, false
	}
	heavy := 0
	// add records words as a start, unwrapped; ok is false past the cap.
	add := func(words []field) (rest []field, ok bool) {
		if isQuotedText(words[0]) {
			return nil, true
		}
		if _, w := wrappers[commandName(words[0].text)]; w && !words[0].dynamic || heavyCommand(words[0]) {
			if heavy++; heavy > maxLaterCommands {
				return nil, false
			}
		}
		if rest = unwrap(words); len(rest) > 0 {
			starts = append(starts, rest)
		}
		return rest, true
	}
	for i := 1; i < len(argv); i++ {
		rest, ok := add(argv[i:])
		if !ok {
			return starts, true
		}
		// env -S splits a string into new words ahead of argv's tail: scan
		// those too (the tail is scanned by this loop).
		for j := 1; j < len(rest) && !aliases(rest[j:], argv); j++ {
			if _, ok := add(rest[j:]); !ok {
				return starts, true
			}
		}
	}
	return starts, false
}

// scriptCommand reports a command whose arguments checkCommand reads as a
// script or a command (eval, ssh, watch, find -exec): their later words need
// not be read as commands again, and reading them would be exponential
// (eval eval eval ... re-parses the rest at each word).
func scriptCommand(argv []field) bool {
	return !argv[0].dynamic && slices.Contains([]string{"eval", "ssh", "watch", "find"}, commandName(argv[0].text))
}

// isQuotedText reports a static word with blanks in it: a single quoted
// argument, not a command name.
func isQuotedText(f field) bool { return !f.dynamic && strings.ContainsAny(f.text, " \t\n") }

// aliases reports whether tail is a suffix of argv sharing its elements, as
// unwrap returns unless env -S added words.
func aliases(tail, argv []field) bool {
	n := len(tail)
	return n == 0 || n <= len(argv) && &tail[0] == &argv[len(argv)-n]
}

// checkCommand checks a command whose wrappers are already peeled off.
func checkCommand(argv []field, redirs []*syntax.Redirect, depth int) *verdict {
	args := argv[1:]
	if argv[0].dynamic {
		for _, r := range denyRules {
			if r.argsOnly && r.args(args) {
				return &verdict{reason: r.reason, where: describe(argv)}
			}
		}
		return nil
	}
	name := commandName(argv[0].text)
	values := execValues(name, args)
	// Each value is parsed as a script; an ex command with thousands of !
	// would parse a suffix of itself at each one.
	if len(values) > maxLaterCommands {
		return &verdict{reason: "too many nested commands to analyze", where: describe(argv), parse: true}
	}
	for _, s := range values {
		if v := checkExecValue(s, depth); v != nil {
			return v
		}
	}
	switch {
	case slices.Contains(shells, name):
		if v := checkShell(args, redirs, depth); v != nil {
			return v
		}
	case name == "eval":
		return checkScriptFields(args, depth)
	case name == "source" || name == ".":
		if slices.ContainsFunc(args, fetched) {
			return &verdict{reason: reasonRemote, where: describe(argv)}
		}
		if o := parseOptsWith(args, "p", nil); len(o.operands) > 0 {
			return checkScriptFile(o.operands[0], redirs, depth)
		}
	case name == "trap":
		if o := parseOpts(args); len(o.operands) >= 2 {
			return checkScriptFields(o.operands[:1], depth)
		}
	case name == "alias":
		for _, a := range args {
			if _, value, ok := strings.Cut(a.text, "="); ok {
				if v := checkScript(value, depth+1); v != nil && !v.parse {
					return v
				}
			}
		}
	case name == "su" || name == "runuser" || name == "script":
		if script, ok := optionValue(args, 'c', "command"); ok {
			return checkScriptFields([]field{script}, depth)
		}
	case name == "ssh":
		if rest := skipOptions(args, "BbcDEeFIiJLlmOoPpQRSWw", nil, 1); len(rest) > 0 {
			return checkScriptFields(rest, depth)
		}
	case name == "watch":
		o := parseOptsWith(args, "n", []string{"interval"})
		if o.short('x') || o.long("exec", 2) {
			return checkArgv(o.operands, nil, depth)
		}
		if len(o.operands) > 0 {
			return checkScriptFields(o.operands, depth)
		}
	case name == "find":
		for i := 0; i < len(args); i++ {
			if slices.Contains([]string{"-exec", "-execdir", "-ok", "-okdir"}, args[i].text) {
				end := slices.IndexFunc(args[i+1:], func(f field) bool { return f.text == ";" || f.text == "+" })
				if end < 0 {
					end = len(args) - i - 1
				}
				// One level deeper: find -exec find -exec ... nests.
				if depth+1 > maxDepth {
					return &verdict{reason: "shell nesting too deep to analyze", where: describe(argv), parse: true}
				}
				if v := checkArgv(args[i+1:i+1+end], nil, depth+1); v != nil {
					return v
				}
				if v := checkFindPaths(args[:i], args[i+1:i+1+end]); v != nil {
					return v
				}
				i += end // an -exec inside this one was checked with it
			}
		}
	case isInterpreter(name):
		if v := checkInlineCode(inlineCode(args), depth); v != nil {
			return v
		}
	case isAwk(name):
		if v := checkInlineCode(awkProgram(args), depth); v != nil {
			return v
		}
	}
	for _, r := range denyRules {
		if r.name(name) && (r.args == nil || r.args(args)) {
			return &verdict{reason: r.reason, where: describe(argv)}
		}
	}
	return checkV1Anchored(name, args)
}

// wrapper describes a command that runs the rest of its arguments as a
// command: its options taking a value, and fixed operands before the command.
type wrapper struct {
	shortArg  string
	longArg   []string
	operands  int
	noExecute string // short options that make it look the command up instead
}

var wrappers = map[string]wrapper{
	"env":      {shortArg: "uCS", longArg: []string{"unset", "chdir", "split-string"}},
	"sudo":     {shortArg: "ughpCDrtTU", longArg: []string{"user", "group", "host", "prompt", "close-from", "chdir", "chroot", "role", "type", "other-user", "command-timeout"}},
	"doas":     {shortArg: "uC"},
	"command":  {noExecute: "vV"},
	"builtin":  {},
	"exec":     {shortArg: "a"},
	"nice":     {shortArg: "n", longArg: []string{"adjustment"}},
	"nohup":    {},
	"setsid":   {},
	"time":     {shortArg: "fo", longArg: []string{"format", "output"}},
	"stdbuf":   {shortArg: "ioe", longArg: []string{"input", "output", "error"}},
	"timeout":  {shortArg: "sk", longArg: []string{"signal", "kill-after"}, operands: 1},
	"ionice":   {shortArg: "cnp", longArg: []string{"class", "classdata", "pid"}},
	"taskset":  {operands: 1},
	"chroot":   {operands: 1},
	"xargs":    {shortArg: "ILnPsdEa", longArg: []string{"replace", "max-lines", "max-args", "max-procs", "max-chars", "delimiter", "eof", "arg-file", "process-slot-var"}},
	"busybox":  {},
	"unbuffer": {},
	// Tracers, sandboxes and job runners (commandStarts covers the rest).
	"strace":      {shortArg: "abeEIoOpPsSuUX", longArg: []string{"output", "attach", "string-limit", "user", "env", "summary-sort-by"}},
	"ltrace":      {shortArg: "aADeFlnopsuwx", longArg: []string{"output", "library"}},
	"fakeroot":    {shortArg: "lsib", longArg: []string{"lib", "faked"}},
	"flock":       {shortArg: "wE", longArg: []string{"timeout", "wait", "conflict-exit-code"}, operands: 1},
	"firejail":    {},
	"unshare":     {shortArg: "SGRw", longArg: []string{"setuid", "setgid", "root", "wd"}},
	"nsenter":     {shortArg: "tSG", longArg: []string{"target", "setuid", "setgid"}},
	"proot":       {shortArg: "rbwmqkv", longArg: []string{"rootfs", "bind", "cwd", "mount", "qemu", "kernel-release", "verbose"}},
	"systemd-run": {shortArg: "upEMHs", longArg: []string{"unit", "property", "setenv", "machine", "host", "description", "slice", "uid", "gid", "nice", "working-directory"}},
	"caffeinate":  {shortArg: "tw"},
	"parallel":    {shortArg: "jSIdEaNnLs", longArg: []string{"jobs", "sshlogin", "delimiter", "arg-file", "max-args", "max-lines", "timeout", "joblog", "results", "colsep", "tagstring"}},
	"chrt":        {shortArg: "TPD", operands: 1},
	"cpulimit":    {shortArg: "lpe", longArg: []string{"limit", "pid", "exe"}},
	"valgrind":    {},
	"torsocks":    {},
	"proxychains": {shortArg: "f"},
	"catchsegv":   {},
}

// unwrap peels environment assignments and wrappers off argv until the
// command that runs is first. It returns nil for a lookup such as command -v.
func unwrap(argv []field) []field {
	for len(argv) > 0 && !argv[0].dynamic {
		name := commandName(argv[0].text)
		w, ok := wrappers[name]
		if !ok {
			return argv
		}
		l := leadingOptions(argv[1:], w.shortArg, w.longArg, w.operands)
		if strings.ContainsAny(l.shorts, w.noExecute) {
			return nil
		}
		argv = l.rest
		if name == "env" {
			split, ok := l.values["S"]
			if !ok {
				split, ok = l.values["split-string"]
			}
			if ok {
				argv = append(splitFields(split.text), argv...)
			}
		}
		if name == "flock" && len(argv) > 0 && (argv[0].text == "-c" || argv[0].text == "--command") {
			argv = append([]field{{text: "sh"}}, argv...) // flock FILE -c CMD runs CMD with sh -c
		}
		if name == "env" || name == "sudo" || name == "doas" {
			for len(argv) > 0 && isAssignment(argv[0].text) {
				argv = argv[1:]
			}
		}
	}
	return argv
}

// checkShell checks what a shell invocation runs: its -c script, a script
// from a remote fetch, or a heredoc on its standard input.
func checkShell(args []field, redirs []*syntax.Redirect, depth int) *verdict {
	script, file, stdin := shellInput(args)
	switch {
	case script != nil:
		return checkScriptFields([]field{*script}, depth)
	case file != nil && fetched(*file):
		return &verdict{reason: reasonRemote, where: clip(file.text)}
	case file != nil:
		return checkScriptFile(*file, redirs, depth)
	case stdin:
		return checkStdinScripts(redirs, depth)
	}
	return nil
}

// checkStdinScripts checks the heredocs and herestrings a command that reads
// its script from standard input (or a /dev/fd path) is given.
func checkStdinScripts(redirs []*syntax.Redirect, depth int) *verdict {
	for _, r := range redirs {
		switch r.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			if r.Hdoc != nil {
				if v := checkScriptFields(expandHeredoc(r.Hdoc), depth); v != nil {
					return v
				}
			}
		case syntax.WordHdoc:
			if v := checkScriptFields(expandWord(r.Word), depth); v != nil {
				return v
			}
		case syntax.RdrIn:
			if fetchedWord(r.Word) {
				return &verdict{reason: reasonRemote, where: "< " + describe(expandWord(r.Word))}
			}
		default: // output redirections are checked by checkRedirects
		}
	}
	return nil
}

// shellInput finds where a shell reads its commands: the -c script, a script
// file operand, or (neither, or -s) standard input.
func shellInput(args []field) (script, file *field, stdin bool) {
	command, fromStdin := false, false
	for i := 0; i < len(args); i++ {
		a := args[i].text
		if a == "--" || a == "-" || args[i].dynamic || !isShellOption(a) {
			rest := args[i:]
			if a == "--" || a == "-" {
				rest = args[i+1:]
			}
			switch {
			case len(rest) == 0:
			case command:
				return &rest[0], nil, false
			case !fromStdin && !stdinPath(rest[0]):
				return nil, &rest[0], false
			}
			return nil, nil, true
		}
		if strings.HasPrefix(a, "--") {
			if a == "--rcfile" || a == "--init-file" {
				i++
			}
			continue
		}
		for _, c := range a[1:] {
			switch c {
			case 'c':
				command = true
			case 's':
				fromStdin = true
			case 'o', 'O':
				i++
			}
		}
	}
	return nil, nil, !command
}

// isShellOption reports whether a looks like a shell option (-c, +o, -lc,
// --norc) rather than a script; anything else is read as the script, so
// `bash -c '+x; rm -rf /'` is checked rather than skipped.
func isShellOption(a string) bool {
	if len(a) < 2 || a[0] != '-' && a[0] != '+' {
		return false
	}
	body := strings.TrimPrefix(a[1:], "-")
	return body != "" && strings.Trim(body, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ-") == ""
}

// checkPipeline blocks a fetch piped into a shell, and checks text echoed
// into a shell as a script.
func checkPipeline(pipe *syntax.BinaryCmd, depth int, inner map[*syntax.BinaryCmd]bool) *verdict {
	stages := flattenPipe(pipe, nil, inner)
	fetch := len(stages) > 0 && containsFetch(stages[0]) // a fetch in stages[:i]
	for i := 1; i < len(stages); i++ {
		if i > 1 {
			fetch = fetch || containsFetch(stages[i-1])
		}
		if v := checkPipedText(stages[i-1], stages[i], depth); v != nil {
			return v
		}
		argv := shellStart(stmtArgv(stages[i]))
		if argv == nil {
			argv = sourcesStdin(stmtArgv(stages[i]))
		}
		if argv == nil {
			continue
		}
		// v1's literal "curl | sh": a bare fetch piped into a shell, whatever
		// the shell's options.
		prevStarts, _ := commandStarts(unwrap(stmtArgv(stages[i-1])))
		for _, prev := range prevStarts {
			if len(prev) == 1 && !prev[0].dynamic && slices.Contains(fetchers, commandName(prev[0].text)) {
				return &verdict{reason: reasonRemote, where: describe(argv)}
			}
		}
		if _, _, stdin := shellInput(argv[1:]); !stdin && slices.Contains(shells, commandName(argv[0].text)) {
			continue
		}
		if fetch {
			return &verdict{reason: reasonRemote, where: describe(argv)}
		}
		if text, ok := emitted(stages[i-1]); ok {
			if v := checkScriptFields(text, depth); v != nil {
				return v
			}
		}
	}
	return nil
}

// shellStart returns the shell a pipeline stage may run, from its
// commandStarts, or nil.
func shellStart(argv []field) []field {
	starts, _ := commandStarts(unwrap(argv)) // an overflow fails closed in checkArgv
	for _, c := range starts {
		if !c[0].dynamic && slices.Contains(shells, commandName(c[0].text)) {
			return c
		}
	}
	return nil
}

// sourcesStdin returns the source or . command in a pipeline stage that reads
// its script from standard input (source /dev/stdin), or nil.
func sourcesStdin(argv []field) []field {
	starts, _ := commandStarts(unwrap(argv))
	for _, c := range starts {
		if !c[0].dynamic && (commandName(c[0].text) == "source" || c[0].text == ".") {
			if o := parseOptsWith(c[1:], "p", nil); len(o.operands) > 0 && stdinPath(o.operands[0]) {
				return c
			}
		}
	}
	return nil
}

// flattenPipe returns a pipeline's stages and records its nested pipes in
// inner.
func flattenPipe(pipe *syntax.BinaryCmd, stages []*syntax.Stmt, inner map[*syntax.BinaryCmd]bool) []*syntax.Stmt {
	for _, s := range []*syntax.Stmt{pipe.X, pipe.Y} {
		if b, ok := s.Cmd.(*syntax.BinaryCmd); ok && (b.Op == syntax.Pipe || b.Op == syntax.PipeAll) && len(s.Redirs) == 0 && !s.Negated && !s.Background {
			inner[b] = true
			stages = flattenPipe(b, stages, inner)
		} else {
			stages = append(stages, s)
		}
	}
	return stages
}

// emitted returns the text a pipeline stage writes when that is static
// enough to know: echo and printf arguments, or cat of a heredoc.
func emitted(stage *syntax.Stmt) ([]field, bool) {
	argv := stmtArgv(stage)
	if len(argv) == 0 || argv[0].dynamic {
		return nil, false
	}
	switch commandName(argv[0].text) {
	case "echo":
		args := argv[1:]
		for len(args) > 0 && slices.Contains([]string{"-n", "-e", "-E", "-ne", "-en"}, args[0].text) {
			args = args[1:]
		}
		return args, true
	case "printf":
		return argv[1:], true
	case "cat":
		if len(argv) == 1 {
			for _, r := range stage.Redirs {
				switch r.Op {
				case syntax.Hdoc, syntax.DashHdoc:
					if r.Hdoc != nil {
						return expandHeredoc(r.Hdoc), true
					}
				case syntax.WordHdoc:
					return expandWord(r.Word), true
				default: // other redirections give cat no input to emit
				}
			}
		}
	}
	return nil, false
}

func stmtArgv(s *syntax.Stmt) []field {
	if call, ok := s.Cmd.(*syntax.CallExpr); ok {
		return unwrap(expandWords(call.Args))
	}
	return nil
}

// checkScriptFields joins fields into a script and checks it, blocking a
// script built from the output of curl or wget.
func checkScriptFields(fields []field, depth int) *verdict {
	texts := make([]string, len(fields))
	for i, f := range fields {
		if fetched(f) {
			return &verdict{reason: reasonRemote, where: clip(f.text)}
		}
		texts[i] = f.text
	}
	return checkScript(strings.Join(texts, " "), depth+1)
}

// checkInlineCode checks the code of a python -c or perl -e style one-liner:
// the shell commands quoted in it (os.system('rm -rf /')) are parsed. Quoted
// strings that are not shell are ignored rather than failing closed. (v1's
// patterns anywhere in the code are caught by checkV1.)
func checkInlineCode(code []field, depth int) *verdict {
	for _, c := range code {
		for _, quoted := range quotedString.FindAllString(c.text, 64) {
			body := quoted[1 : len(quoted)-1]
			if v := checkScript(body, depth+1); v != nil && !v.parse {
				return v
			}
		}
	}
	return nil
}

var quotedString = regexp.MustCompile(`'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"`)

func isInterpreter(name string) bool {
	for _, p := range []string{"python", "perl", "ruby", "node", "php", "lua"} {
		if rest, ok := strings.CutPrefix(name, p); ok && strings.Trim(rest, "0123456789.") == "" {
			return true
		}
	}
	return false
}

// inlineCode returns the code an interpreter is given on its command line:
// the value of -c, -e, -E, -r or -p (also ending a cluster such as -ne, or
// attached as -e'code'), --eval or --print.
func inlineCode(args []field) []field {
	var code []field
	for i := 0; i < len(args); i++ {
		f := args[i]
		a := f.text
		switch {
		case a == "--" || f.dynamic:
		case a == "--eval" || a == "--print":
			if i+1 < len(args) {
				i++
				code = append(code, args[i])
			}
		case strings.HasPrefix(a, "--eval=") || strings.HasPrefix(a, "--print="):
			_, value, _ := strings.Cut(a, "=")
			code = append(code, field{text: value, dynamic: f.dynamic, word: f.word})
		case len(a) >= 2 && a[0] == '-' && a[1] != '-':
			if j := strings.IndexAny(a[1:], "ceErp"); j >= 0 {
				if value := a[j+2:]; value != "" {
					code = append(code, field{text: value, dynamic: f.dynamic, word: f.word})
				} else if i+1 < len(args) {
					i++
					code = append(code, args[i])
				}
			}
		}
	}
	return code
}

func isAwk(name string) bool { return slices.Contains([]string{"awk", "gawk", "mawk", "nawk"}, name) }

// awkProgram returns an awk program given on the command line: the value of
// -e/--source or the first operand, unless a program file is given.
func awkProgram(args []field) []field {
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case a == "-e" || a == "--source":
			return args[min(i+1, len(args)):min(i+2, len(args))]
		case a == "-f" || strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "--file"):
			return nil
		case a == "--":
			return args[min(i+1, len(args)):min(i+2, len(args))]
		case a == "-F" || a == "-v":
			i++
		case len(a) > 1 && a[0] == '-':
		default:
			return args[i : i+1]
		}
	}
	return nil
}

// checkRedirects blocks writes redirected to a disk device.
func checkRedirects(redirs []*syntax.Redirect) *verdict {
	for _, r := range redirs {
		switch r.Op {
		case syntax.RdrOut, syntax.AppOut, syntax.RdrInOut, syntax.RdrClob, syntax.DplOut,
			syntax.RdrAll, syntax.AppAll, syntax.RdrAllClob, syntax.AppAllClob:
			for _, f := range expandWord(r.Word) {
				if isDeviceField(f) {
					return &verdict{reason: reasonDiskWrite, where: r.Op.String() + " " + clip(f.text)}
				}
			}
		default: // reads and heredocs write nothing
		}
	}
	return nil
}

// checkForkBomb blocks a function that runs itself in a pipeline or in the
// background, such as :(){ :|:& };:.
func checkForkBomb(fn *syntax.FuncDecl) *verdict {
	if fn.Name == nil || fn.Body == nil {
		return nil
	}
	name := strings.ToLower(fn.Name.Value)
	selfCall := func(node syntax.Node) bool {
		found := false
		syntax.Walk(node, func(n syntax.Node) bool {
			if call, ok := n.(*syntax.CallExpr); ok && len(call.Args) > 0 {
				if argv := expandWord(call.Args[0]); len(argv) > 0 && strings.ToLower(argv[0].text) == name {
					found = true
				}
			}
			return !found
		})
		return found
	}
	var bomb bool
	syntax.Walk(fn.Body, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Stmt:
			bomb = bomb || (n.Background && selfCall(n))
		case *syntax.BinaryCmd:
			bomb = bomb || ((n.Op == syntax.Pipe || n.Op == syntax.PipeAll) && selfCall(n))
		}
		return !bomb
	})
	if bomb {
		return &verdict{reason: reasonForkBomb, where: "function " + clip(fn.Name.Value)}
	}
	return nil
}

// containsFetch reports whether node runs curl or wget anywhere.
func containsFetch(node syntax.Node) bool {
	found := false
	syntax.Walk(node, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok {
			starts, _ := commandStarts(unwrap(expandWords(call.Args)))
			found = slices.ContainsFunc(starts, func(c []field) bool {
				return !c[0].dynamic && slices.Contains(fetchers, commandName(c[0].text))
			})
		}
		return !found
	})
	return found
}

// fetched reports whether a field's value comes from curl or wget, through a
// command or process substitution.
func fetched(f field) bool { return f.word != nil && fetchedWord(f.word) }

func fetchedWord(w *syntax.Word) bool { return w != nil && containsFetch(w) }

// Expansion.

func expandWords(words []*syntax.Word) []field {
	var fields []field
	for _, w := range words {
		fields = append(fields, expandWord(w)...)
	}
	return fields
}

// expandWord resolves quoting, escapes and brace expansion in w. Parts known
// only at run time become dynamicWord; $HOME stays as the text "$HOME".
func expandWord(w *syntax.Word) []field {
	if w == nil {
		return nil
	}
	braced := *w // SplitBraces rewrites its word; syntax.Walk cannot visit the result
	syntax.SplitBraces(&braced)
	alts := expandParts(braced.Parts, false)
	fields := make([]field, 0, len(alts))
	for _, a := range alts {
		if !strings.Contains(a.text, ifsSplit) {
			fields = append(fields, field{text: a.text, dynamic: a.dynamic, word: w})
			continue
		}
		for _, t := range strings.Split(a.text, ifsSplit) {
			if t != "" {
				fields = append(fields, field{text: t, dynamic: strings.Contains(t, dynamicWord), word: w})
			}
		}
	}
	return fields
}

// ifsSplit marks where an unquoted $IFS splits a word; Bash arguments cannot
// contain a NUL byte.
const ifsSplit = "\x00"

// expandHeredoc returns a heredoc body as one field; the body keeps its
// backslashes except where an unquoted heredoc would remove them.
func expandHeredoc(w *syntax.Word) []field {
	alts := expandParts(w.Parts, true)
	if len(alts) == 0 {
		return nil
	}
	return []field{{text: alts[0].text, dynamic: alts[0].dynamic, word: w}}
}

type alt struct {
	text    string
	dynamic bool
}

func expandParts(parts []syntax.WordPart, quoted bool) []alt {
	alts := []alt{{}}
	// Text common to every alternative is collected in pending and appended
	// when a brace expansion forks them, or at the end: appending each part
	// to each string would be quadratic in the number of parts.
	var pending strings.Builder
	pendingDynamic := false
	add := func(s string, dynamic bool) {
		pending.WriteString(s)
		pendingDynamic = pendingDynamic || dynamic
	}
	flush := func() {
		for i := range alts {
			alts[i].text += pending.String()
			alts[i].dynamic = alts[i].dynamic || pendingDynamic
		}
		pending.Reset()
		pendingDynamic = false
	}
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if quoted {
				add(unescapeQuoted(p.Value), false)
			} else {
				add(unescape(p.Value), false)
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				add(ansiC(p.Value), false)
			} else {
				add(p.Value, false)
			}
		case *syntax.DblQuoted:
			inner := expandParts(p.Parts, true)
			add(inner[0].text, inner[0].dynamic)
		case *syntax.ParamExp:
			switch {
			case p.Param != nil && p.Param.Value == "HOME" && plainParam(p):
				add("$HOME", false)
			case p.Param != nil && p.Param.Value == "IFS" && plainParam(p) && !quoted:
				// Unquoted $IFS splits the word with the default IFS:
				// rm${IFS}-rf${IFS}/ runs rm -rf /.
				add(ifsSplit, false)
			default:
				add(dynamicWord, true)
			}
		case *syntax.BraceExp:
			if p.Sequence || quoted {
				add(dynamicWord, true)
				continue
			}
			flush()
			var next []alt
			for _, a := range alts {
				for _, elem := range p.Elems {
					for _, e := range expandParts(elem.Parts, false) {
						next = append(next, alt{text: a.text + e.text, dynamic: a.dynamic || e.dynamic})
					}
				}
			}
			if len(next) > maxFields {
				add(dynamicWord, true)
				continue
			}
			alts = next
		default:
			add(dynamicWord, true)
		}
	}
	flush()
	return alts
}

func plainParam(p *syntax.ParamExp) bool {
	return !p.Excl && !p.Length && !p.Width && p.Index == nil && p.Slice == nil && p.Repl == nil &&
		p.Exp == nil && p.NestedParam == nil && p.Names == 0
}

// unescape removes the backslashes of an unquoted literal.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			if s[i] == '\n' {
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// unescapeQuoted removes the backslashes that double quotes remove.
func unescapeQuoted(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[i+1]) >= 0 {
			i++
			if s[i] == '\n' {
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// ansiC decodes the escapes of a $'...' string.
func ansiC(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	simple := map[byte]string{'a': "\a", 'b': "\b", 'e': "\x1b", 'E': "\x1b", 'f': "\f", 'n': "\n", 'r': "\r",
		't': "\t", 'v': "\v", '\\': "\\", '\'': "'", '"': "\"", '?': "?"}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		c := s[i]
		if r, ok := simple[c]; ok {
			b.WriteString(r)
			continue
		}
		digits, base, size := "", 0, 0
		switch {
		case c >= '0' && c <= '7':
			digits, base, size = "01234567", 8, 3
			i--
		case c == 'x':
			digits, base, size = "0123456789abcdefABCDEF", 16, 2
		case c == 'u':
			digits, base, size = "0123456789abcdefABCDEF", 16, 4
		case c == 'U':
			digits, base, size = "0123456789abcdefABCDEF", 16, 8
		case c == 'c' && i+1 < len(s):
			i++
			b.WriteByte(s[i] & 0x1f)
			continue
		default:
			b.WriteByte('\\')
			b.WriteByte(c)
			continue
		}
		j := i + 1
		for j < len(s) && j-i-1 < size && strings.IndexByte(digits, s[j]) >= 0 {
			j++
		}
		n, err := strconv.ParseUint(s[i+1:j], base, 32)
		switch {
		case err != nil:
			b.WriteByte('\\')
			b.WriteByte(c)
			continue
		case c == 'u' || c == 'U':
			if n <= utf8.MaxRune && utf8.ValidRune(rune(n)) { // #nosec G115 -- bounded by MaxRune.
				b.WriteRune(rune(n)) // #nosec G115 -- bounded by MaxRune.
			}
		default:
			b.WriteByte(byte(n)) // #nosec G115 -- Bash keeps the low byte of \777 too.
		}
		i = j - 1
	}
	return b.String()
}

// splitFields splits an env -S string on blanks.
func splitFields(s string) []field {
	var fields []field
	for _, f := range strings.Fields(s) {
		fields = append(fields, field{text: f, dynamic: strings.Contains(f, dynamicWord)})
	}
	return fields
}

// Arguments.

type opts struct {
	shorts   string
	longs    []string
	operands []field
}

func (o opts) short(c rune) bool { return strings.ContainsRune(o.shorts, c) }

// long reports a long option given in full or abbreviated to at least min
// characters, as GNU getopt accepts.
func (o opts) long(name string, minLen int) bool {
	return slices.ContainsFunc(o.longs, func(l string) bool { return len(l) >= minLen && strings.HasPrefix(name, l) })
}

func parseOpts(args []field) opts { return parseOptsWith(args, "", nil) }

// parseOptsWith splits args into options and operands, GNU style: options may
// follow operands, "--" ends them, and -abc is a cluster of short options.
// shortArg and longArg name the options that take a value.
func parseOptsWith(args []field, shortArg string, longArg []string) opts {
	var o opts
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case a == "--":
			o.operands = append(o.operands, args[i+1:]...)
			return o
		case args[i].dynamic || len(a) < 2 || a[0] != '-':
			o.operands = append(o.operands, args[i])
		case strings.HasPrefix(a, "--"):
			name, _, hasValue := strings.Cut(a[2:], "=")
			o.longs = append(o.longs, name)
			if !hasValue && slices.Contains(longArg, name) {
				i++
			}
		default:
			for j, c := range a[1:] {
				if !strings.ContainsRune(o.shorts, c) { // a set: repeats would make this quadratic
					o.shorts += string(c)
				}
				if strings.ContainsRune(shortArg, c) {
					if j == len(a)-2 {
						i++
					}
					break
				}
			}
		}
	}
	return o
}

// optionValue returns the value of -c VALUE, -cVALUE, --long VALUE or
// --long=VALUE.
func optionValue(args []field, short rune, long string) (field, bool) {
	for i, f := range args {
		a := f.text
		switch {
		case a == "--":
			return field{}, false
		case a == "--"+long || a == "-"+string(short):
			if i+1 < len(args) {
				return args[i+1], true
			}
		case strings.HasPrefix(a, "--"+long+"="):
			return field{text: strings.TrimPrefix(a, "--"+long+"="), dynamic: f.dynamic, word: f.word}, true
		case len(a) > 2 && a[0] == '-' && a[1] != '-' && strings.ContainsRune(a[1:len(a)-1], short):
			_, value, _ := strings.Cut(a[1:], string(short))
			return field{text: value, dynamic: f.dynamic, word: f.word}, true
		case len(a) > 2 && a[0] == '-' && a[1] != '-' && strings.HasSuffix(a, string(short)) && i+1 < len(args):
			return args[i+1], true
		}
	}
	return field{}, false
}

// skipOptions drops a wrapper's leading options and fixed operands, returning
// the command it runs.
func skipOptions(args []field, shortArg string, longArg []string, operands int) []field {
	return leadingOptions(args, shortArg, longArg, operands).rest
}

// leading is what leadingOptions found before a wrapper's command.
type leading struct {
	rest   []field
	shorts string           // the short options given
	values map[string]field // option values, by short letter or long name
}

// leadingOptions reads a wrapper's options up to its first operand (wrappers
// stop parsing options there), then skips its fixed operands.
func leadingOptions(args []field, shortArg string, longArg []string, operands int) leading {
	l := leading{values: map[string]field{}}
	i := 0
	for ; i < len(args); i++ {
		f := args[i]
		a := f.text
		if a == "--" {
			i++
			break
		}
		if f.dynamic || len(a) < 2 || a[0] != '-' {
			break
		}
		if strings.HasPrefix(a, "--") {
			name, value, hasValue := strings.Cut(a[2:], "=")
			switch {
			case hasValue:
				l.values[name] = field{text: value, dynamic: f.dynamic, word: f.word}
			case slices.Contains(longArg, name) && i+1 < len(args):
				i++
				l.values[name] = args[i]
			}
			continue
		}
		for j, c := range a[1:] {
			if !strings.ContainsRune(l.shorts, c) {
				l.shorts += string(c)
			}
			if !strings.ContainsRune(shortArg, c) {
				continue
			}
			if value := a[2+j:]; value != "" {
				l.values[string(c)] = field{text: value, dynamic: f.dynamic, word: f.word}
			} else if i+1 < len(args) {
				i++
				l.values[string(c)] = args[i]
			}
			break
		}
	}
	l.rest = args[min(i+operands, len(args)):]
	return l
}

func rmRecursive(args []field) bool {
	o := parseOpts(args)
	return o.short('r') || o.short('R') || o.long("recursive", 1)
}

func anyOperand(args []field, pred func(field) bool) bool {
	return slices.ContainsFunc(parseOpts(args).operands, pred)
}

func firstOperandIs(values ...string) func([]field) bool {
	return func(args []field) bool {
		o := parseOpts(args)
		return len(o.operands) > 0 && !o.operands[0].dynamic && slices.Contains(values, strings.ToLower(o.operands[0].text))
	}
}

// isRootPath matches / and its spellings (//, /., /..) and a glob of
// everything directly under it (/*, /.*).
func isRootPath(f field) bool {
	return !f.dynamic && strings.HasPrefix(f.text, "/") && rootOrChildGlob(f.text)
}

func rootOrChildGlob(p string) bool {
	c := path.Clean(p)
	if c == "/" {
		return true
	}
	base := path.Base(c)
	return path.Dir(c) == "/" && strings.ContainsAny(base, "*?") && strings.Trim(base, "*?.[]!^") == ""
}

// isHomePath matches a home directory (~, ~user, $HOME, ${HOME}) or a glob of
// everything in it.
func isHomePath(f field) bool {
	if f.dynamic {
		return false
	}
	t := f.text
	var rest string
	switch {
	case strings.HasPrefix(t, "$HOME"):
		rest = t[len("$HOME"):]
	case strings.HasPrefix(t, "~"):
		_, rest, _ = strings.Cut(t, "/")
		rest = "/" + rest
	default:
		return false
	}
	return rest == "" || strings.HasPrefix(rest, "/") && rootOrChildGlob(rest)
}

// isDevicePath matches a device node other than the harmless ones.
func isDevicePath(p string) bool {
	c := strings.ToLower(path.Clean(p)) // v1 lower-cased: > /DEV/SDA
	if !strings.HasPrefix(c, "/dev/") {
		return false
	}
	for _, safe := range []string{"null", "zero", "full", "random", "urandom", "stdin", "stdout", "stderr", "tty", "ptmx"} {
		if c == "/dev/"+safe {
			return false
		}
	}
	for _, safe := range []string{"fd/", "pts/", "shm/", "tcp/", "udp/", "mqueue/"} {
		if strings.HasPrefix(c, "/dev/"+safe) {
			return false
		}
	}
	return true
}

// isAbsolutePath matches a static path starting with /.
func isAbsolutePath(f field) bool { return !f.dynamic && strings.HasPrefix(f.text, "/") }

// isUnderHome matches a path starting at a home directory (~, ~user, $HOME)
// or, as v1 matched "rm -rf $home" after lower-casing, at a variable whose
// name starts with home ($HOMEDIR).
func isUnderHome(f field) bool {
	t := strings.ToLower(sourceText(f))
	return strings.HasPrefix(t, "~") || strings.HasPrefix(t, "$home") || strings.HasPrefix(t, "${home")
}

func isDeviceField(f field) bool { return !f.dynamic && isDevicePath(f.text) }

func isAssignment(s string) bool {
	name, _, ok := strings.Cut(s, "=")
	return ok && name != "" && strings.TrimLeft(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") == ""
}

// commandName is the binary a command word names: its last path element,
// lower-cased because case-insensitive filesystems resolve RM to rm.
func commandName(word string) string {
	return strings.ToLower(word[strings.LastIndexByte(word, '/')+1:])
}

func describe(argv []field) string {
	texts := make([]string, len(argv))
	for i, f := range argv {
		texts[i] = strings.ReplaceAll(f.text, dynamicWord, "<dynamic>")
	}
	return clip(strings.Join(texts, " "))
}

func clip(s string) string {
	const limit = 80
	if len(s) > limit {
		return strings.ToValidUTF8(s[:limit], "") + "..."
	}
	return s
}
