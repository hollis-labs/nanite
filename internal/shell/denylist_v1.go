package shell

import (
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"mvdan.cc/sh/v3/syntax"
)

// v1 compatibility by construction.
//
// After the structured rules, checkV1 applies v1's check to the raw command
// exactly as v1 did: the trimmed, lower-cased text must not contain any of
// v1's patterns. So every command v1 blocked is still blocked, except where
// the command lies in the conservative subset (inSubset) and every v1 match
// lies entirely inside text that provably never runs. The structured rules
// only add blocks; nothing they find excuses a v1 match. That
// exemption is narrow and positive (textOnlySpans). A match is excused only
// when it lies inside one of:
//   - a single argument word, heredoc body or herestring of a text command
//     (textCommands: echo, printf, type, which, cat, head, tail, wc, ls, grep,
//     egrep, fgrep, rg);
//   - the message value of git commit, tag, merge, stash or notes (-m,
//     --message);
//
// and only when that command's output is not consumed: it is not a pipeline
// stage feeding another (|, |&), not inside $( ), backquotes, <( ), >( ),
// arithmetic, a function body or a coprocess, and neither it nor an enclosing
// statement redirects output anywhere but /dev/null, >&1, >&2 or >&-. Parts of
// the word that run or assign ($(...), <(...), $((...)) and every parameter
// expansion but a plain $name or ${name}, such as ${x:=...}) are never
// excused. The command name must be static and bare or in /bin or /usr/bin.
//
// The exemption applies only when every simple command in the whole command
// line (every statement, pipeline stage, subshell, compound command and
// substitution) is inert (allInert): echo, printf (not -v), cat, head, tail,
// wc, ls, type, which, grep, egrep, fgrep, rg (not --pre or --hostname-bin,
// nor ugrep's --filter, --pager, --view or --config; for these, not -f or
// --file when the line writes a file), cd, pwd, true, false, test or [ with
// static operands and no -v, -R, [, $ or backquote (test -v 'a[$(...)]'
// evaluates the subscript), and git commit, tag, merge, stash or notes with a
// message when nothing in the line redirects output to a file (the line could
// write a hook that runs the message), each with a static name and no
// assignments or wrapper (command, builtin,
// env, sudo, ...). Any other command anywhere in the line (set, declare, env,
// printenv, compgen, ./f, a shell, an unknown command) voids it, so v1's
// raw check applies. Each review round found another way for the rest of a
// line to read excused text back; the allowlist closes that class.
//
// The exemption also assumes that the programs named run the standard tools and
// that nothing in the same command reads the command's own text back and runs
// it. So it is void for the whole command when the command could change what
// a name runs or replay its own text (selfReplay):
//   - a function definition, coprocess, alias, unalias, hash, enable, exec,
//     eval, source, trap, shopt, fc or history;
//   - a shell, interpreter, awk, sed, xargs, find, parallel, ssh, su, runuser,
//     script or watch, or a command name not known statically, as a command
//     or a later word that may start one (commandStarts);
//   - ps, pgrep, pstree, top, htop, jobs or a bare set, which list command
//     lines or variables;
//   - PATH, BASH_* variables, /proc, $$, PPID, ${!...}, the word history, or
//     the name _ on its own ($_, the last argument of the previous command);
//   - arithmetic, [[ ]], subscripts, slices or declare/local/typeset, which
//     can read a variable named by a value (x=_; (( x )));
//   - a ${x@...} transformation (${x@P} runs $(...) in the value);
//   - a variable name operand not known statically (test -v, [ -v ],
//     printf -v, read, mapfile, unset, ...), where a value a[$(...)] runs.
//
// Git messages are also not excused when the command may configure git
// (config, hook, git_, editor or exec-path in the text with quotes and
// backslashes removed, any output redirection to a file, -c or other global
// options, assignments) or opens an editor (-e, --edit, -c,
// --reedit-message).

// textCommands never run their arguments or standard input, and none of the
// options of these tools runs a command:
//   - echo, printf: builtins that print their arguments (printf -v, which
//     stores into a variable, is excluded in textSpans);
//   - type, which: print what a name resolves to;
//   - cat, head, tail, wc, ls: print files, parts of them, counts or names;
//   - grep, egrep, fgrep: search; no option runs a command;
//   - rg: search; --pre and --hostname-bin run a command, so rg with either
//     (or an argument not known statically) is excluded in textSpans (see
//     searchRuns).
var textCommands = map[string]bool{
	"echo": true, "printf": true, "type": true, "which": true, "cat": true, "head": true, "tail": true, "wc": true,
	"ls": true, "grep": true, "egrep": true, "fgrep": true, "rg": true,
}

// v1TextMatch starts the where of a checkV1 verdict.
const v1TextMatch = "command text matches v1 pattern "

// gitMessageCommands store their -m/--message value as text.
var gitMessageCommands = []string{"commit", "tag", "merge", "stash", "notes"}

// checkV1 blocks the command if v1 would have, unless every v1 match lies in
// text that never runs.
func checkV1(command string, file *syntax.File) *verdict {
	trimmed := strings.TrimSpace(command)
	base := len(command) - len(strings.TrimLeftFunc(command, unicode.IsSpace))
	lower, from, to := lowerWithOffsets(trimmed)
	var spans []span
	computed := false
	for _, p := range v1Patterns {
		pat := strings.ToLower(p.pattern)
		for i := 0; i <= len(lower); {
			j := strings.Index(lower[i:], pat)
			if j < 0 {
				break
			}
			start, end := i+j, i+j+len(pat)
			if !computed {
				// Outside the conservative subset v1's raw check decides.
				if inSubset(command) {
					spans = textOnlySpans(file, command)
				}
				computed = true
			}
			if !covered(spans, base+from[start], base+to[end-1]) {
				return &verdict{reason: p.reason, where: v1TextMatch + strconv.Quote(p.pattern)}
			}
			i = start + 1
		}
	}
	return nil
}

// inSubset reports whether command lies in the conservative subset where a v1
// match may be excused at all. Every review round found another place where
// the parser (mvdan.cc/sh) and Bash read multi-line or escaped input
// differently (heredoc ends, line continuations, a comment ending in a
// backslash), so outside a subset where they cannot disagree v1's raw check
// decides, exactly as v1 did. It is a plain byte scan of the raw text, so no
// parser mismatch can affect it. The subset is a command with:
//   - one line: no newline or carriage return, and no other control
//     character but a tab (the parser reads \v and \f as blanks);
//   - no backslash;
//   - no # outside quotes. Inside double quotes a $( ), ${ }, $[ ] or
//     backquote nests new quotes, so with any of those (or a backquote
//     anywhere) in the command any # fails;
//   - no heredoc or herestring: no << anywhere;
//   - no $'...' or $"..." quoting: no $ followed by a quote anywhere;
//   - balanced single and double quotes.
func inSubset(command string) bool {
	if strings.Contains(command, "<<") || strings.Contains(command, "$'") || strings.Contains(command, `$"`) {
		return false
	}
	nesting := strings.Contains(command, "`") || strings.Contains(command, "$(") ||
		strings.Contains(command, "${") || strings.Contains(command, "$[")
	var quote byte // 0, '\'' or '"'
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case c == '\\' || c < 0x20 && c != '\t' || c == 0x7f:
			return false
		case quote != 0:
			if c == quote {
				quote = 0
			} else if c == '#' && nesting {
				return false
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#':
			return false
		}
	}
	return quote == 0
}

// lowerWithOffsets lower-cases s as strings.ToLower does and maps each byte
// of the result back to the start and end of the rune of s it came from.
// (strings.ToLower maps rune by rune and writes U+FFFD for invalid bytes, so
// lengths can change: İ is two bytes and lowers to i.)
func lowerWithOffsets(s string) (lower string, from, to []int) {
	var b strings.Builder
	b.Grow(len(s))
	from, to = make([]int, 0, len(s)), make([]int, 0, len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		n := b.Len()
		b.WriteRune(unicode.ToLower(r))
		for range b.Len() - n {
			from, to = append(from, i), append(to, i+size)
		}
		i += size
	}
	return b.String(), from, to
}

// span is a byte range [start, end) of the command.
type span struct{ start, end int }

// covered reports whether [start, end) lies inside one span. spans are sorted
// and disjoint.
func covered(spans []span, start, end int) bool {
	k := sort.Search(len(spans), func(k int) bool { return spans[k].end >= end })
	return k < len(spans) && spans[k].start <= start
}

// textOnlySpans returns the parts of src (parsed as file) that never run, as
// described above, sorted and disjoint.
func textOnlySpans(file *syntax.File, src string) []span {
	gitOK := !gitConfigured(src) && !writesFile(file)
	if !allInert(file, gitOK) || selfReplay(file, src) {
		return nil
	}
	fed := map[*syntax.Stmt]bool{}
	consumed := []bool{false}
	var spans []span
	syntax.Walk(file, func(n syntax.Node) bool {
		if n == nil {
			consumed = consumed[:len(consumed)-1]
			return true
		}
		c := consumed[len(consumed)-1]
		switch n := n.(type) {
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				fed[n.X] = true
			}
		case *syntax.Stmt:
			c = c || fed[n] || !outputKept(n.Redirs)
			if !c {
				spans = append(spans, textSpans(n, gitOK)...)
			}
		case *syntax.CmdSubst, *syntax.ProcSubst, *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.FuncDecl, *syntax.CoprocClause:
			c = true
		}
		consumed = append(consumed, c)
		return true
	})
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	// Spans come from different words or heredocs, so they do not overlap;
	// merge any that do so that covered can rely on it.
	merged := spans[:0]
	for _, s := range spans {
		if k := len(merged) - 1; k >= 0 && s.start < merged[k].end {
			merged[k].end = max(merged[k].end, s.end)
			continue
		}
		merged = append(merged, s)
	}
	return merged
}

// inertCommands are the only commands a command line may contain for the
// text exemption to apply: each prints text or file contents, tests static
// operands or changes directory, and none runs, stores or lists anything that
// could hold the command's own text (see inert for the options excluded).
var inertCommands = map[string]bool{
	"echo": true, "printf": true, "cat": true, "head": true, "tail": true, "wc": true, "ls": true, "type": true,
	"which": true, "grep": true, "egrep": true, "fgrep": true, "rg": true, "cd": true, "pwd": true, "true": true,
	"false": true, "test": true, "[": true, "git": true,
}

// allInert reports whether every simple command in file, in every statement,
// pipeline, subshell, compound command and substitution, is an inert command
// (inertCommands) used without an option that runs or stores text. A command
// with assignments, a wrapper (command, builtin, env, sudo, ...), a name not
// known statically, a path outside /bin and /usr/bin, a declaration,
// arithmetic, [[ ]], a function, a coprocess, time or select makes it false.
// Each round of review found another way for the rest of a line to read
// excused text back (set, $_, /proc, BASH_EXECUTION_STRING, ...); with only
// these commands in the line, nothing can run what it reads.
func allInert(file *syntax.File, gitOK bool) bool {
	writes := writesFile(file)
	ok := true
	syntax.Walk(file, func(n syntax.Node) bool {
		st, isStmt := n.(*syntax.Stmt)
		if !ok || !isStmt || st.Cmd == nil {
			return ok
		}
		switch c := st.Cmd.(type) {
		case *syntax.Block, *syntax.Subshell, *syntax.BinaryCmd, *syntax.IfClause, *syntax.WhileClause, *syntax.CaseClause:
		case *syntax.ForClause:
			_, words := c.Loop.(*syntax.WordIter)
			ok = words && !c.Select
		case *syntax.CallExpr:
			ok = inert(c, writes, gitOK)
		default:
			ok = false
		}
		return ok
	})
	return ok
}

// writesFile reports a statement anywhere in file that redirects output
// somewhere other than /dev/null, >&1, >&2 or >&- (see outputKept).
func writesFile(file *syntax.File) bool {
	writes := false
	syntax.Walk(file, func(n syntax.Node) bool {
		if st, ok := n.(*syntax.Stmt); ok && !outputKept(st.Redirs) {
			writes = true
		}
		return !writes
	})
	return writes
}

// inert reports a simple command that is an inertCommands command used
// without an option that runs or stores text: printf -v, an option that runs
// a program (searchRuns) or rg with an argument not known statically, grep or
// rg -f/--file when the line writes a file, test or [ with an operand not
// known statically, -v or -R, or an operand holding [, $ or a backquote (bash
// evaluates the subscript of a name, and a[$(...)] runs the substitution),
// and git other than a commit, tag, merge, stash or notes with a message
// (gitMessageWords) or when the line writes a file (it could write a hook).
func inert(call *syntax.CallExpr, writes, gitOK bool) bool {
	if len(call.Assigns) > 0 || len(call.Args) == 0 {
		return false
	}
	name, ok := plainCommand(call.Args[0])
	if !ok || !inertCommands[name] {
		return false
	}
	argv := expandWords(call.Args)
	args := argv[1:]
	switch name {
	case "printf":
		return !slices.ContainsFunc(args, func(f field) bool { return strings.HasPrefix(f.text, "-v") }) &&
			(len(args) == 0 || !args[0].dynamic)
	case "test", "[":
		return !slices.ContainsFunc(args, func(f field) bool {
			return f.dynamic || f.text == "-v" || f.text == "-R" || strings.ContainsAny(f.text, "[$`")
		})
	case "git":
		return gitOK && !writes && len(gitMessageWords(call.Args[1:])) > 0
	case "rg", "grep", "egrep", "fgrep":
		for _, f := range args {
			t := strings.ToLower(f.text)
			if searchRuns(name, t) || name == "rg" && f.dynamic {
				return false
			}
			short := len(t) >= 2 && t[0] == '-' && t[1] != '-'
			if writes && (strings.HasPrefix(t, "--file") || short && strings.Contains(f.text, "f")) {
				return false
			}
		}
	}
	return true
}

// searchRuns reports an option (lower-cased) of the search command name that
// runs a program: rg --pre and --hostname-bin (rg takes no abbreviations, and
// --pre-glob only limits --pre), and for grep, egrep and fgrep the --filter,
// --pager, --view and --config options of ugrep, which some systems install
// as grep (GNU grep has no such option). rg -z runs fixed decompressors on
// files, not on the command's text.
func searchRuns(name, t string) bool {
	if name == "rg" {
		return strings.HasPrefix(t, "--pre") && !strings.HasPrefix(t, "--pre-glob") || strings.HasPrefix(t, "--hostname-bin")
	}
	for _, o := range []string{"--filter", "--pager", "--view", "--config"} {
		if strings.HasPrefix(t, o) {
			return true
		}
	}
	return false
}

// outputKept reports whether redirs leave standard output and error where
// they were, or send them to /dev/null: no other output redirection.
func outputKept(redirs []*syntax.Redirect) bool {
	for _, r := range redirs {
		switch r.Op {
		case syntax.RdrIn, syntax.DplIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
		case syntax.DplOut:
			if t := staticWord(r.Word); t != "1" && t != "2" && t != "-" {
				return false
			}
		case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.RdrAll, syntax.AppAll:
			if staticWord(r.Word) != "/dev/null" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// staticWord is the value of a word made only of literal and quoted text, or
// "" when any part of it is only known at run time.
func staticWord(w *syntax.Word) string {
	t, _ := staticValue(w)
	return t
}

// staticValue is the value of a word made only of literal and quoted text,
// and false when any part of it is only known at run time.
func staticValue(w *syntax.Word) (string, bool) {
	if w == nil {
		return "", false
	}
	fields := expandWord(w)
	if len(fields) != 1 || fields[0].dynamic {
		return "", false
	}
	return fields[0].text, true
}

// textSpans returns the never-run parts of an unconsumed statement: the
// argument words, heredocs and herestrings of a text command, or the message
// values of a git commit.
func textSpans(stmt *syntax.Stmt, gitOK bool) []span {
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return nil
	}
	name, ok := plainCommand(call.Args[0])
	if !ok {
		return nil
	}
	args := call.Args[1:]
	switch {
	case name == "git":
		if !gitOK || len(call.Assigns) > 0 {
			return nil
		}
		var spans []span
		for _, w := range gitMessageWords(args) {
			spans = append(spans, wordSpans(w)...)
		}
		return spans
	case !textCommands[name]:
		return nil
	case name == "printf" && slices.ContainsFunc(args, func(w *syntax.Word) bool {
		t, ok := staticValue(w)
		return !ok || strings.HasPrefix(t, "-v")
	}):
		return nil // printf -v stores its output in a variable
	case slices.ContainsFunc(args, func(w *syntax.Word) bool {
		t, ok := staticValue(w)
		return name == "rg" && !ok || searchRuns(name, strings.ToLower(t))
	}):
		return nil // rg --pre or --hostname-bin runs a command
	}
	var spans []span
	for _, w := range args {
		spans = append(spans, wordSpans(w)...)
	}
	for _, r := range stmt.Redirs {
		switch r.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			if r.Hdoc != nil {
				spans = append(spans, wordSpans(r.Hdoc)...)
			}
		case syntax.WordHdoc:
			spans = append(spans, wordSpans(r.Word)...)
		default: // other redirections carry no text for the command
		}
	}
	return spans
}

// plainCommand returns the name a command word runs when it is static and
// names a standard tool: a bare name, or one in /bin or /usr/bin.
func plainCommand(w *syntax.Word) (string, bool) {
	t := staticWord(w)
	if t == "" {
		return "", false
	}
	if dir := path.Dir(t); strings.Contains(t, "/") && dir != "/bin" && dir != "/usr/bin" {
		return "", false
	}
	return commandName(t), true
}

// wordSpans is w's source range less the parts of it that run or assign:
// command and process substitutions, arithmetic, and every parameter
// expansion other than a plain $name or ${name} (${x:=...} assigns x, and a
// later ${x@P} or a[...] subscript can run the value).
func wordSpans(w *syntax.Word) []span {
	spans := []span{{int(w.Pos().Offset()), int(w.End().Offset())}} // #nosec G115 -- offsets of a string in memory.
	syntax.Walk(w, func(n syntax.Node) bool {
		if pe, ok := n.(*syntax.ParamExp); ok && plainParam(pe) {
			return false
		}
		switch n.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst, *syntax.ArithmExp, *syntax.ParamExp:
			cut := span{int(n.Pos().Offset()), int(n.End().Offset())} // #nosec G115 -- offsets of a string in memory.
			var rest []span
			for _, s := range spans {
				if cut.end <= s.start || cut.start >= s.end {
					rest = append(rest, s)
					continue
				}
				if s.start < cut.start {
					rest = append(rest, span{s.start, cut.start})
				}
				if cut.end < s.end {
					rest = append(rest, span{cut.end, s.end})
				}
			}
			spans = rest
			return false
		}
		return true
	})
	return spans
}

// gitMessageWords returns the words holding the message of git commit, tag,
// merge, stash or notes: the value of -m or --message, or a word -mVALUE,
// --message=VALUE. It returns nothing unless git's only global options are -C
// DIR, --no-pager and -P, and the subcommand opens no editor (-e, --edit, -c,
// --reedit-message) .
func gitMessageWords(args []*syntax.Word) []*syntax.Word {
	i := 0
	for ; i < len(args); i++ {
		switch staticWord(args[i]) {
		case "-C":
			i++
			continue
		case "--no-pager", "-P":
			continue
		}
		break
	}
	if i >= len(args) || !slices.Contains(gitMessageCommands, staticWord(args[i])) {
		return nil
	}
	var words []*syntax.Word
	rest := args[i+1:]
	for k := 0; k < len(rest); k++ {
		a := staticWord(rest[k])
		switch {
		case a == "--":
			return words
		case a == "--message":
			if k+1 < len(rest) {
				k++
				words = append(words, rest[k])
			}
		case strings.HasPrefix(a, "--message="):
			words = append(words, rest[k])
		case a == "--edit" || strings.HasPrefix(a, "--reedit-message"):
			return nil
		case len(a) >= 2 && a[0] == '-' && a[1] != '-':
			// A short cluster: letters up to m; the rest is m's value.
			letters, value, hasM := strings.Cut(a[1:], "m")
			if strings.ContainsAny(letters, "ec") {
				return nil
			}
			if !hasM {
				continue
			}
			if value != "" {
				words = append(words, rest[k])
			} else if k+1 < len(rest) {
				k++
				words = append(words, rest[k])
			}
		}
	}
	return words
}

// gitConfigured reports a command that may configure what git runs, so that
// a commit could run its message: -c or --config-env, git config, hooks, or
// GIT_* variables.
func gitConfigured(src string) bool {
	// Quotes and backslashes removed, so that .git/ho''oks still reads hooks.
	lower := strings.ToLower(strings.NewReplacer("'", "", `"`, "", `\`, "").Replace(src))
	return strings.Contains(lower, "config") || strings.Contains(lower, "hook") || strings.Contains(lower, "git_") ||
		strings.Contains(lower, "editor") || strings.Contains(lower, "exec-path")
}

// replayNames run text, change what a name runs, or list the command lines
// of running processes; any of them in a command voids the text exemption.
var replayNames = map[string]bool{
	"eval": true, "source": true, ".": true, "exec": true, "trap": true, "alias": true, "unalias": true,
	"enable": true, "hash": true, "fc": true, "history": true, "shopt": true,
	"sed": true, "gsed": true, "xargs": true, "find": true, "parallel": true, "su": true, "runuser": true,
	"script": true, "ssh": true, "watch": true,
	"ps": true, "pgrep": true, "pstree": true, "top": true, "htop": true, "jobs": true,
}

// lastArgument matches the name of $_ (the last argument of the previous
// command) on its own: $_, ${_}, a nameref to it, or arithmetic reading it.
var lastArgument = regexp.MustCompile(`(^|[^A-Za-z0-9_])_($|[^A-Za-z0-9_])`)

// selfReplay reports a command that could change what a name runs or read its
// own text back and run it; see the comment at the top of this file.
func selfReplay(file *syntax.File, src string) bool {
	// Quotes and backslashes removed, so that /p'r'oc still reads /proc.
	plain := strings.NewReplacer("'", "", `"`, "", `\`, "").Replace(src)
	for _, s := range []string{"/proc", "PATH", "BASH_", "${!", "$$", "PPID", "history"} {
		if strings.Contains(plain, s) {
			return true
		}
	}
	if lastArgument.MatchString(plain) {
		return true
	}
	found := false
	syntax.Walk(file, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.FuncDecl, *syntax.CoprocClause:
			found = true
		// Arithmetic evaluates a variable's value as an expression, so
		// x=$'\x5f'; (( x )) reads $_, and a[$(cmd)] in it runs cmd. So do
		// [[ -eq ]], subscripts, slices and declare -i; declare -n makes a
		// nameref.
		case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.LetClause, *syntax.CStyleLoop, *syntax.TestClause, *syntax.DeclClause:
			found = true
		// ${x@P} and ${x@E} expand the value again: prompt expansion runs
		// $(...) in it.
		case *syntax.ParamExp:
			found = n.Index != nil || n.Slice != nil || n.Exp != nil && n.Exp.Op == syntax.OtherParamOps
		case *syntax.Assign:
			found = n.Index != nil
		case *syntax.CallExpr:
			argv := expandWords(n.Args)
			// set with no arguments prints every variable, $_ included.
			found = replays(argv) || len(argv) == 1 && argv[0].text == "set" || dynamicName(argv)
		}
		return !found
	})
	return found
}

// replays reports a simple command that may run or replay text: a name not
// known statically, or a replayNames command, shell, interpreter or awk as
// the command, one of its wrappers, or a later word that may start a command
// (commandStarts).
func replays(argv []field) bool {
	if len(argv) == 0 {
		return false
	}
	if argv[0].dynamic || runsText(commandName(argv[0].text)) {
		return true
	}
	run := unwrap(argv)
	if aliases(run, argv) {
		for _, f := range argv[:len(argv)-len(run)] { // the wrappers
			if f.dynamic || runsText(commandName(f.text)) {
				return true
			}
		}
	}
	starts, _ := commandStarts(run)
	if len(starts) == 0 {
		starts = [][]field{argv}
	}
	for _, c := range starts {
		if c[0].dynamic || runsText(commandName(c[0].text)) {
			return true
		}
	}
	return false
}

// nameCommands take a variable name as an operand; a name holding a[...]
// evaluates the subscript, so a[$(cmd)] runs cmd.
var nameCommands = map[string]bool{
	"read": true, "mapfile": true, "readarray": true, "declare": true, "local": true, "typeset": true,
	"export": true, "readonly": true, "unset": true, "getopts": true, "wait": true,
}

// dynamicName reports a simple command (or one it wraps) whose variable name
// operand is not known statically: test or [ with -v or -R, printf -v, or
// any operand of a nameCommands command. An operand not known statically
// before a test operator or as printf's first argument may itself be -v.
func dynamicName(argv []field) bool {
	run := unwrap(argv)
	cmds := [][]field{argv, run}
	if starts, _ := commandStarts(run); len(starts) > 0 {
		cmds = append(cmds, starts...)
	}
	for _, c := range cmds {
		if len(c) == 0 || c[0].dynamic {
			continue
		}
		args := c[1:]
		switch name := commandName(c[0].text); {
		case nameCommands[name]:
			if slices.ContainsFunc(args, func(f field) bool { return f.dynamic }) {
				return true
			}
		case name == "test" || name == "[":
			for k := 1; k < len(args); k++ {
				if args[k].dynamic && (args[k-1].dynamic || args[k-1].text == "-v" || args[k-1].text == "-R") {
					return true
				}
			}
		case name == "printf":
			for k, f := range args {
				if f.dynamic && k == 0 || strings.HasPrefix(f.text, "-v") && (f.dynamic || k+1 < len(args) && args[k+1].dynamic) {
					return true
				}
			}
		}
	}
	return false
}

// runsText reports a command name that runs text, changes what a name runs
// or lists process command lines.
func runsText(name string) bool {
	return replayNames[name] || slices.Contains(shells, name) || isInterpreter(name) || isAwk(name)
}
