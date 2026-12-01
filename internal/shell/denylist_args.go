package shell

import (
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Arguments that may run.
//
// Many commands run some of their arguments: git runs core.pager,
// alias.x='!...' and core.sshCommand values, sed runs its e command, vim runs
// -c '!...', tar runs --to-command, rsync runs -e, and so on. The values those
// commands are known to run are parsed as scripts (execValues, execEnv), so
// the structured rules apply there too: git -c core.pager='rm -r -f /' is
// blocked although v1 missed it. (v1's own patterns anywhere in the command
// are checked by checkV1.)

// pureText commands never run their later words as a command, so
// commandStarts does not read their later words as the start of a command
// (echo rm -rf / runs echo). Commands with rules of their own (rm, dd, chmod,
// chown, mv, tee) are here because their rules see their operands and none of
// them executes one. Left off on purpose because an option runs a command:
// sort (--compress-program), ag/ack (--pager), less/more (+!cmd), sed (e), vim
// (-c), git, go (-exec), find (-exec), xargs, awk, make, tar, rsync, ssh, jq
// (its output is often piped into a shell). man and rg are here with their
// running options (-P, --pre) checked by execValues. This list does not
// excuse v1 matches; textCommands in denylist_v1.go does, more narrowly.
var pureText = map[string]bool{
	"echo": true, "printf": true, "grep": true, "egrep": true, "fgrep": true, "rg": true, "cat": true, "tac": true,
	"ls": true, "man": true, "which": true, "whereis": true, "whatis": true, "apropos": true, "type": true,
	"help": true, "wc": true, "head": true, "tail": true, "cut": true, "uniq": true, "tr": true,
	"cmp": true, "basename": true, "dirname": true, "realpath": true, "readlink": true, "stat": true,
	"test": true, "[": true, "printenv": true, "kill": true, "pkill": true, "pgrep": true, "touch": true,
	"mkdir": true, "rmdir": true, "cp": true, "ln": true,
	"rm": true, "dd": true, "chmod": true, "chown": true, "mv": true, "tee": true,
}

// pureCommand reports whether an unwrapped argv runs a pureText command.
func pureCommand(argv []field) bool {
	return len(argv) > 0 && !argv[0].dynamic && pureText[commandName(argv[0].text)]
}

// gitSubcommand finds git's subcommand after its global options, and the
// values of -c.
func gitSubcommand(args []field) (sub int, configs []field) {
	for i := 0; i < len(args); i++ {
		a := args[i].text
		switch {
		case args[i].dynamic:
			return i, configs
		case a == "-c":
			if i+1 < len(args) {
				i++
				configs = append(configs, args[i])
			}
		case strings.HasPrefix(a, "-c") && !strings.HasPrefix(a, "--"):
			configs = append(configs, field{text: a[2:], dynamic: args[i].dynamic, word: args[i].word})
		case slices.Contains([]string{"-C", "--git-dir", "--work-tree", "--namespace", "--config-env", "--super-prefix", "--list-cmds", "--exec-path"}, a):
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return i, configs
		}
	}
	return -1, configs
}

// gitRunsConfig reports a git config key whose value git runs as a command
// (core.pager, pager.log, core.sshCommand, diff.external, alias.x='!...').
func gitRunsConfig(key string) bool {
	parts := strings.Split(strings.ToLower(key), ".")
	last := parts[len(parts)-1]
	return parts[0] == "pager" || parts[0] == "alias" || slices.Contains([]string{
		"pager", "editor", "sshcommand", "fsmonitor", "external", "helper", "textconv", "clean", "smudge",
		"process", "command", "driver", "program", "askpass", "cmd", "packobjectshook", "sendmailcmd", "browser",
		"proxy", "gitproxy", "receivepack", "uploadpack",
	}, last)
}

// execEnv are environment variables whose value programs run as a command.
var execEnv = map[string]bool{
	"GIT_SSH_COMMAND": true, "GIT_SSH": true, "GIT_PAGER": true, "PAGER": true, "MANPAGER": true,
	"SYSTEMD_PAGER": true, "GIT_EDITOR": true, "GIT_SEQUENCE_EDITOR": true, "EDITOR": true, "VISUAL": true,
	"SUDO_EDITOR": true, "FCEDIT": true, "SHELL": true, "GIT_EXTERNAL_DIFF": true, "GIT_ASKPASS": true,
	"SSH_ASKPASS": true, "SUDO_ASKPASS": true, "PROMPT_COMMAND": true, "LESSOPEN": true, "LESSCLOSE": true,
	"BROWSER": true, "GIT_PROXY_COMMAND": true, "RSYNC_RSH": true,
}

// checkEnvAssignment parses NAME=value as a script when NAME is in execEnv.
func checkEnvAssignment(f field, depth int) *verdict {
	if !isAssignment(f.text) {
		return nil
	}
	name, value, _ := strings.Cut(f.text, "=")
	if !execEnv[name] {
		return nil
	}
	return checkExecValue(field{text: value, dynamic: f.dynamic, word: f.word}, depth)
}

// checkAssign checks an assignment: a variable that holds a command (GIT_PAGER=...) as a script, and an array literal as a
// command, as "${a[@]}" runs it.
func checkAssign(a *syntax.Assign, depth int) *verdict {
	if a.Array != nil {
		var elems []field
		for _, e := range a.Array.Elems {
			if e.Value != nil {
				elems = append(elems, expandWord(e.Value)...)
			}
		}
		if v := checkArgv(elems, nil, depth); v != nil {
			return v
		}
	}
	if a.Value == nil {
		return nil
	}
	value := expandWord(a.Value)
	if a.Name != nil && execEnv[a.Name.Value] {
		for _, f := range value {
			if v := checkExecValue(f, depth); v != nil {
				return v
			}
		}
	}
	return nil
}

// checkExecValue checks a value a command runs: a fetch, and its text parsed
// as a script with the structured rules. A value that does not parse is left
// to checkV1 rather than failing closed: such values are often not shell (an
// ex command, a program path).
func checkExecValue(f field, depth int) *verdict {
	if fetched(f) {
		return &verdict{reason: reasonRemote, where: clip(f.text)}
	}
	script := strings.TrimLeft(strings.TrimSpace(f.text), "!|")
	if v := checkScript(script, depth+1); v != nil && !v.parse {
		return v
	}
	return nil
}

// execValues returns the argument values a command runs as a command.
func execValues(name string, args []field) []field {
	switch {
	case name == "git":
		return gitExecValues(args)
	case name == "sed" || name == "gsed":
		return sedExecValues(args)
	case slices.Contains([]string{"vi", "vim", "nvim", "ex", "view", "vimdiff", "gvim", "evim", "gview", "rvim"}, name):
		var cmds []field
		for _, f := range optionValues(args, "c", []string{"cmd"}) {
			cmds = append(cmds, bangScripts(f)...)
		}
		for _, f := range plusCommands(args) {
			cmds = append(cmds, bangScripts(f)...)
		}
		return cmds
	case name == "less" || name == "more":
		var cmds []field
		for _, f := range plusCommands(args) {
			cmds = append(cmds, bangScripts(f)...)
		}
		return cmds
	case name == "tar" || name == "gtar" || name == "bsdtar":
		values := optionValues(args, "IF", []string{"to-command", "use-compress-program", "info-script", "new-volume-script", "rsh-command", "rmt-command"})
		for _, f := range optionValues(args, "", []string{"checkpoint-action"}) {
			if cmd, ok := strings.CutPrefix(f.text, "exec="); ok {
				values = append(values, field{text: cmd, dynamic: f.dynamic, word: f.word})
			}
		}
		return values
	case name == "rsync":
		return optionValues(args, "e", []string{"rsh", "rsync-path"})
	case name == "make" || name == "gmake":
		var values []field
		for _, a := range args {
			if n, v, ok := strings.Cut(a.text, "="); ok && isAssignment(a.text) && (n == "SHELL" || execEnv[n]) {
				values = append(values, field{text: v, dynamic: a.dynamic, word: a.word})
			}
		}
		return values
	case name == "ssh" || name == "scp" || name == "sftp":
		var values []field
		for _, f := range optionValues(args, "o", nil) {
			key, value, ok := strings.Cut(f.text, "=")
			if !ok {
				key, value, _ = strings.Cut(f.text, " ")
			}
			if slices.Contains([]string{"proxycommand", "localcommand", "knownhostscommand", "remotecommand"}, strings.ToLower(strings.TrimSpace(key))) {
				values = append(values, field{text: value, dynamic: f.dynamic, word: f.word})
			}
		}
		if name != "ssh" {
			values = append(values, optionValues(args, "S", nil)...)
		}
		return values
	case name == "go":
		// Go flags take one dash: -exec, -toolexec.
		long := make([]field, len(args))
		for i, f := range args {
			long[i] = f
			if strings.HasPrefix(f.text, "-exec") || strings.HasPrefix(f.text, "-toolexec") {
				long[i].text = "-" + f.text
			}
		}
		return optionValues(long, "", []string{"exec", "toolexec"})
	case name == "man":
		return optionValues(args, "P", []string{"pager", "html"})
	case name == "rg":
		return optionValues(args, "", []string{"pre"})
	}
	return nil
}

// gitExecValues returns what git runs: -c values of keys that run a command
// (an alias only when it starts with !), the value of git config KEY VALUE
// for such a key, and rebase --exec, difftool --extcmd, submodule foreach,
// bisect run, filter-branch filters and --upload-pack style options.
func gitExecValues(args []field) []field {
	sub, configs := gitSubcommand(args)
	var values []field
	for _, c := range configs {
		key, value, _ := strings.Cut(c.text, "=")
		if gitRunsConfig(key) && (!strings.HasPrefix(strings.ToLower(key), "alias.") || strings.HasPrefix(value, "!")) {
			values = append(values, field{text: value, dynamic: c.dynamic, word: c.word})
		}
	}
	if sub < 0 || args[sub].dynamic {
		return values
	}
	rest := args[sub+1:]
	switch args[sub].text {
	case "config":
		var ops []field
		for i := 0; i < len(rest); i++ {
			a := rest[i].text
			switch {
			case slices.Contains([]string{"-f", "--file", "--blob", "--type", "--default", "--comment", "--value"}, a):
				i++
			case strings.HasPrefix(a, "-") && !rest[i].dynamic:
			default:
				ops = append(ops, rest[i])
			}
		}
		if len(ops) > 0 && slices.Contains([]string{"set", "add"}, ops[0].text) {
			ops = ops[1:]
		}
		if len(ops) >= 2 && gitRunsConfig(ops[0].text) && (!strings.HasPrefix(strings.ToLower(ops[0].text), "alias.") || strings.HasPrefix(ops[1].text, "!")) {
			values = append(values, ops[1])
		}
	case "submodule":
		if i := slices.IndexFunc(rest, func(f field) bool { return f.text == "foreach" }); i >= 0 {
			cmd := rest[i+1:]
			for len(cmd) > 0 && strings.HasPrefix(cmd[0].text, "-") {
				cmd = cmd[1:]
			}
			values = append(values, joinFields(cmd))
		}
	case "bisect":
		if len(rest) > 1 && rest[0].text == "run" {
			values = append(values, joinFields(rest[1:]))
		}
	case "rebase", "difftool":
		values = append(values, optionValues(rest, "x", []string{"exec", "extcmd"})...)
	case "filter-branch":
		values = append(values, optionValues(rest, "", []string{"env-filter", "tree-filter", "index-filter", "parent-filter", "msg-filter", "commit-filter", "tag-name-filter"})...)
	}
	return append(values, optionValues(rest, "", []string{"upload-pack", "receive-pack", "exec"})...)
}

// joinFields joins argv words into one script field.
func joinFields(fields []field) field {
	texts := make([]string, len(fields))
	dynamic := false
	for i, f := range fields {
		texts[i] = f.text
		dynamic = dynamic || f.dynamic
	}
	return field{text: strings.Join(texts, " "), dynamic: dynamic}
}

// optionValues returns every value of the given options, in any of the forms
// -sVALUE, -s VALUE, -xs VALUE, --long=VALUE and --long VALUE.
func optionValues(args []field, shorts string, longs []string) []field {
	var values []field
	for i := 0; i < len(args); i++ {
		f := args[i]
		a := f.text
		switch {
		case a == "--":
			return values
		case strings.HasPrefix(a, "--"):
			name, value, hasValue := strings.Cut(a[2:], "=")
			if !slices.Contains(longs, name) {
				continue
			}
			if hasValue {
				values = append(values, field{text: value, dynamic: f.dynamic, word: f.word})
			} else if i+1 < len(args) {
				i++
				values = append(values, args[i])
			}
		case len(a) >= 2 && a[0] == '-' && shorts != "":
			k := strings.IndexAny(a[1:], shorts)
			if k < 0 {
				continue
			}
			if value := a[k+2:]; value != "" {
				values = append(values, field{text: value, dynamic: f.dynamic, word: f.word})
			} else if i+1 < len(args) {
				i++
				values = append(values, args[i])
			}
		}
	}
	return values
}

// plusCommands returns the +command arguments of vim and less.
func plusCommands(args []field) []field {
	var cmds []field
	for _, f := range args {
		if f.text == "--" {
			break
		}
		if cmd, ok := strings.CutPrefix(f.text, "+"); ok {
			cmds = append(cmds, field{text: strings.TrimPrefix(cmd, "+"), dynamic: f.dynamic, word: f.word})
		}
	}
	return cmds
}

// bangScripts returns the shell commands in an ex or less command: the text
// after each ! (:!cmd, :r !cmd, :silent !cmd), and the strings quoted in it
// (:call system('cmd')). A ! followed by another ! is skipped: checkExecValue
// trims leading ! and |, so its script is the next one's.
func bangScripts(f field) []field {
	var scripts []field
	for i := strings.IndexByte(f.text, '!'); i >= 0; {
		if i+1 >= len(f.text) || f.text[i+1] != '!' {
			scripts = append(scripts, field{text: f.text[i+1:], dynamic: f.dynamic, word: f.word})
		}
		j := strings.IndexByte(f.text[i+1:], '!')
		if j < 0 {
			break
		}
		i += j + 1
	}
	for _, q := range quotedString.FindAllString(f.text, 64) {
		scripts = append(scripts, field{text: q[1 : len(q)-1], dynamic: f.dynamic, word: f.word})
	}
	return scripts
}

// sedExecValues returns the commands a sed script runs: GNU sed's e command
// and the replacement of s///e.
func sedExecValues(args []field) []field {
	var scripts []field
	explicit := false
	for i := 0; i < len(args); i++ {
		f := args[i]
		a := f.text
		switch {
		case a == "--":
			i = len(args)
		case strings.HasPrefix(a, "--expression="):
			explicit = true
			scripts = append(scripts, field{text: strings.TrimPrefix(a, "--expression="), dynamic: f.dynamic, word: f.word})
		case a == "--expression" || a == "--file" || a == "--line-length":
			explicit = explicit || a != "--line-length"
			if i+1 < len(args) {
				i++
				if a == "--expression" {
					scripts = append(scripts, args[i])
				}
			}
		case strings.HasPrefix(a, "--file="):
			explicit = true
		case len(a) >= 2 && a[0] == '-' && a[1] != '-' && !f.dynamic:
			for j := 1; j < len(a); j++ {
				c := a[j]
				if c == 'i' {
					break // -iSUFFIX
				}
				if c != 'e' && c != 'f' && c != 'l' {
					continue
				}
				value := a[j+1:]
				if value == "" && i+1 < len(args) {
					i++
					value = args[i].text
				}
				if c == 'e' {
					scripts = append(scripts, field{text: value, dynamic: f.dynamic, word: f.word})
				}
				explicit = explicit || c != 'l'
				break
			}
		}
	}
	if !explicit {
		if o := parseOptsWith(args, "efl", []string{"expression", "file", "line-length"}); len(o.operands) > 0 {
			scripts = append(scripts, o.operands[0])
		}
	}
	var cmds []field
	for _, s := range scripts {
		for _, c := range sedRuns(s.text) {
			cmds = append(cmds, field{text: c, dynamic: s.dynamic, word: s.word})
		}
	}
	return cmds
}

// sedRuns parses a sed script just enough to find what it runs: the text of
// e commands and the replacement of s commands with the e flag.
func sedRuns(script string) []string {
	var runs []string
	for line := range strings.SplitSeq(script, "\n") {
		for i := 0; i < len(line); {
			i = skipSedAddress(line, i)
			if i >= len(line) {
				break
			}
			switch c := line[i]; c {
			case 'e':
				runs = append(runs, strings.TrimSpace(line[i+1:]))
				i = len(line)
			case 's', 'y':
				if i+1 >= len(line) {
					i = len(line)
					break
				}
				parts, end := sedDelimitedBy(line, i+2, line[i+1], 2)
				i = end
				flags := line[i:]
				if k := strings.IndexAny(flags, ";}"); k >= 0 {
					flags = flags[:k]
				}
				if c == 's' && len(parts) == 2 && strings.ContainsRune(strings.SplitN(flags, "w", 2)[0], 'e') {
					runs = append(runs, parts[1])
				}
				if strings.Contains(flags, "w") {
					i = len(line)
				}
				i += len(flags)
			case 'a', 'i', 'c', 'r', 'R', 'w', 'W', ':', 'b', 't', 'T':
				i = len(line)
			default:
				if k := strings.IndexAny(line[i:], ";}"); k >= 0 {
					i += k + 1
				} else {
					i = len(line)
				}
			}
		}
	}
	return runs
}

// skipSedAddress skips blanks, separators and an address (1, $, 1,5, /re/,
// \%re%, 1~2, addr!) before a sed command.
func skipSedAddress(line string, i int) int {
	for i < len(line) {
		switch c := line[i]; {
		case strings.IndexByte(" \t;{}!,~+$0123456789", c) >= 0:
			i++
		case c == '/':
			_, i = sedDelimitedBy(line, i+1, '/', 1)
			for i < len(line) && (line[i] == 'I' || line[i] == 'M') {
				i++
			}
		case c == '\\' && i+1 < len(line):
			_, i = sedDelimitedBy(line, i+2, line[i+1], 1)
		default:
			return i
		}
	}
	return i
}

// sedDelimitedBy reads n parts ended by delim from line[start:] and returns
// them, with \delim unescaped, and the index after the last delimiter.
func sedDelimitedBy(line string, start int, delim byte, n int) ([]string, int) {
	var parts []string
	var b strings.Builder
	i := start
	for i < len(line) && len(parts) < n {
		switch c := line[i]; {
		case c == '\\' && i+1 < len(line):
			if line[i+1] != delim {
				b.WriteByte('\\')
			}
			b.WriteByte(line[i+1])
			i += 2
		case c == delim:
			parts = append(parts, b.String())
			b.Reset()
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
	return parts, i
}

// stdinPath reports a script operand that names standard input or another
// inherited file descriptor: -, /dev/stdin, /dev/fd/N, /proc/self/fd/N.
func stdinPath(f field) bool {
	t := f.text
	return !f.dynamic && (t == "-" || t == "/dev/stdin" || strings.HasPrefix(t, "/dev/fd/") || strings.HasPrefix(t, "/proc/self/fd/"))
}

// checkScriptFile checks a script that a shell or source reads from a file
// operand, when its text is known: a process substitution of echo, printf or
// cat (. <(echo ...)), or standard input fed by a heredoc or herestring
// (source /dev/stdin <<< ...). A pipeline into it is checked by
// checkPipeline. Other files are not read.
func checkScriptFile(f field, redirs []*syntax.Redirect, depth int) *verdict {
	if stdinPath(f) {
		return checkStdinScripts(redirs, depth)
	}
	if f.word == nil || len(f.word.Parts) != 1 {
		return nil
	}
	ps, ok := f.word.Parts[0].(*syntax.ProcSubst)
	if !ok || ps.Op != syntax.CmdIn {
		return nil
	}
	for _, s := range ps.Stmts {
		if text, ok := emitted(s); ok {
			if v := checkScriptFields(text, depth); v != nil {
				return v
			}
		}
	}
	return nil
}

// checkPipedText checks text a pipeline stage writes (echo, printf, cat of a
// heredoc) into xargs as the operands it appends (echo / | xargs rm -rf).
func checkPipedText(prev, next *syntax.Stmt, depth int) *verdict {
	text, ok := emitted(prev)
	if !ok {
		return nil
	}
	var raw []field
	if call, ok := next.Cmd.(*syntax.CallExpr); ok {
		raw = expandWords(call.Args)
	}
	argv := unwrap(raw)
	if len(argv) == 0 { // env, command -v x: nothing runs the text
		return nil
	}
	if !raw[0].dynamic && commandName(raw[0].text) == "xargs" {
		l := leadingOptions(raw[1:], wrappers["xargs"].shortArg, wrappers["xargs"].longArg, 0)
		if !strings.ContainsAny(l.shorts, "Iia") && !slices.ContainsFunc(text, func(f field) bool { return f.dynamic }) {
			var appended []field
			for _, t := range text {
				appended = append(appended, splitFields(t.text)...)
			}
			if v := checkArgv(append(slices.Clone(argv), appended...), nil, depth); v != nil {
				return v
			}
		}
	}
	return nil
}

// checkFindPaths checks a find -exec command with {} replaced by find's start
// paths, against the rules that are distinctive on their own: find / -exec
// rm -rf {} \; removes /.
func checkFindPaths(findArgs, cmd []field) *verdict {
	var starts []field
	for _, a := range findArgs {
		if a.dynamic || strings.HasPrefix(a.text, "-") || strings.ContainsAny(a.text[:min(1, len(a.text))], "(!),") {
			break
		}
		starts = append(starts, a)
	}
	cmd = unwrap(cmd)
	if len(cmd) == 0 || !slices.ContainsFunc(cmd, func(f field) bool { return f.text == "{}" }) {
		return nil
	}
	for _, s := range starts {
		argv := make([]field, len(cmd))
		for i, f := range cmd {
			argv[i] = f
			if f.text == "{}" {
				argv[i] = s
			}
		}
		if argv[0].dynamic {
			continue
		}
		name := commandName(argv[0].text)
		for _, r := range denyRules {
			if r.argsOnly && r.name(name) && r.args(argv[1:]) {
				return &verdict{reason: r.reason, where: describe(argv)}
			}
		}
	}
	return nil
}
