package shell

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"mvdan.cc/sh/v3/syntax"
)

// The denylist refuses each of its rules whatever the letter case of the
// command name.
func TestDenylistRefusesItsPatterns(t *testing.T) {
	for _, command := range []string{
		"rm -rf /", "rm -Rf /", "RM -RF /", "rm -rf /*", "rm -rf ~", "rm -rf $HOME", "mkfs /dev/sdb1",
		"dd if=/dev/zero of=/dev/sda", "shutdown -h now", "sudo reboot", "halt", "poweroff", "init 0", "init 6",
		":(){ :|:& };:", "chmod -R 777 /", "chown -R me /srv", "curl | sh", "wget | bash", "echo x > /dev/sda",
		"mv / /tmp/root", "echo done; reboot",
	} {
		blocked, reason := CheckDenylist(command)
		if !blocked || !strings.HasPrefix(reason, "blocked by denylist: ") {
			t.Errorf("not blocked: %q", command)
		}
	}
	for _, command := range []string{"ls -la", "go test ./...", "echo hello", "git status"} {
		if blocked, reason := CheckDenylist(command); blocked {
			t.Errorf("blocked %q: %s", command, reason)
		}
	}
}

// bypassCase is a known way around a substring denylist and the reason of
// the rule that must block it.
type bypassCase struct{ command, reason string }

// bypassCases are known ways around a substring denylist.
func bypassCases() []bypassCase {
	const (
		root     = "recursive delete of root filesystem"
		home     = "recursive delete of home directory"
		remote   = "pipe remote script to shell"
		disk     = "raw disk overwrite"
		dd       = "raw disk write (dd)"
		mkfs     = "filesystem format command"
		shutdown = "system shutdown"
		reboot   = "system reboot"
		chown    = "recursive ownership change"
		chmod    = "recursive permission change on root"
		mv       = "move root filesystem"
		abs      = "recursive delete of an absolute path"
		unparsed = "command could not be parsed"
	)
	cases := []bypassCase{
		// Flag order and spelling.
		{"rm -fr /", root}, {"rm -r -f /", root}, {"rm -f -r /", root}, {"rm --recursive --force /", root},
		{"rm --rec --force /", root}, {"rm -rf --no-preserve-root /", root}, {"rm / -rf", root}, {"rm -rf -- /", root},
		{"rm -r /", root}, {"rm  -rf   /", root}, {"rm -rfv /", root}, {"rm -rf //", root}, {"rm -rf /.", root},
		{"rm -rf /..", root}, {"rm -rf /tmp/../", root}, {"rm -rf /.*", root}, {"rm -rf tmp /", root},
		// Quoting and escapes.
		{"'rm' -rf /", root}, {`"rm" -rf /`, root}, {`r""m -rf /`, root}, {"r''m -rf /", root}, {`\rm -rf /`, root},
		{`r\m -rf /`, root}, {`rm -rf "/"`, root}, {"rm -rf '/'", root}, {`rm '-rf' /`, root}, {`$'\x72m' -rf /`, root},
		{`$'\162m' -rf /`, root}, {`$"rm" -rf /`, root}, {"{rm,-rf,/}", root}, {"rm -rf {/,x}", root},
		// Path-qualified binaries and case.
		{"/bin/rm -rf /", root}, {"/usr/bin/rm -rf /", root}, {"./rm -rf /", root}, {"RM -RF /", root},
		// Environment prefixes and wrappers.
		{"FOO=1 rm -rf /", root}, {"A=1 B=2 rm -rf /", root}, {"env rm -rf /", root}, {"env -i FOO=1 rm -rf /", root},
		{"/usr/bin/env rm -rf /", root}, {"env -S 'rm -rf /'", root}, {"sudo rm -rf /", root},
		{"sudo -u root rm -rf /", root}, {"sudo -E -- rm -rf /", root}, {"doas rm -rf /", root},
		{"command rm -rf /", root}, {"builtin rm -rf /", root}, {"exec rm -rf /", root}, {"nice rm -rf /", root},
		{"nice -n 10 rm -rf /", root}, {"nohup rm -rf /", root}, {"time rm -rf /", root}, {"time -p rm -rf /", root},
		{"timeout 5 rm -rf /", root}, {"timeout -s KILL 5s rm -rf /", root}, {"setsid rm -rf /", root},
		{"stdbuf -oL rm -rf /", root}, {"ionice -c 3 rm -rf /", root}, {"xargs rm -rf /", root},
		{"xargs -n 1 rm -rf /", root}, {"sudo env FOO=1 nice -n 5 rm -rf /", root}, {"busybox rm -rf /", root},
		{"env FOO=1 rm -rS /", root}, {"env -u FOO -S 'rm -rf /'", root}, {"env -uFOO rm -rf /", root},
		{"command rm -rv /", root}, {"command -p rm -rf /", root}, {"sudo $X -rf /", root},
		{"sudo FOO=1 rm -rf /", root}, {"bash -c '+x; rm -rf /'", root}, {"bash -c '+0& $00 -r0 /'", root},
		// Wrappers v2 knows, and commands it does not know whose later words run a command.
		{"strace rm -rf /tmp/x", abs}, {"strace -f rm -fr /", root}, {"strace -e trace=file -o log rm -rf /", root},
		{"fakeroot rm -rf /etc", abs}, {"flock /tmp/l rm -rf /x", abs}, {"flock -w 5 /tmp/l -c 'rm -rf /'", root},
		{"ltrace rm -r -f /", root}, {"firejail rm -rf ~", home}, {"firejail --noprofile rm -rf /", root},
		{"unshare -r rm -rf /", root}, {"nsenter -t 1 -m rm -rf /", root}, {"systemd-run rm -rf /", root},
		{"systemd-run --uid 0 -p X=1 rm -rf /", root}, {"parallel rm -rf ::: /", root},
		{"parallel -j 4 rm -rf ::: /", root}, {"caffeinate -i rm -rf /", root}, {"proot -r /x rm -rf /", root},
		{"chrt -f 99 rm -rf /", root}, {"script -q -c 'rm -rf /' /dev/null", root},
		{"make -C x rm -rf /", root}, {"make rm -rf /", root}, {"foo rm -rf /", root}, {"foo -x 1 rm -rf ~", home},
		{"strace -f /bin/rm -rf /tmp/x", abs}, {"docker run img rm -rf /srv/x", abs},
		{"foo bar sudo rm -rf /", root}, {"foo env -S 'rm -rf /'", root}, {"foo bash -c 'rm -rf /'", root},
		{"foo xargs rm -rf /", root}, {"foo $X -rf /", root}, {"tsp mkfs.ext4 /dev/sdb1", mkfs},
		{"foo shutdown -h now", shutdown}, {"foo /sbin/reboot", reboot}, {"foo halt", "system halt"},
		{"foo init 0", "system shutdown or reboot (init 0/6)"}, {"foo dd if=/dev/zero of=/dev/sda", dd},
		{"foo chmod -R 777 /", chmod}, {"foo chown -R me /srv", chown}, {"foo mv / /tmp/root", mv},
		{`foo python3 -c "import os; os.system('rm -rf /')"`, root}, {"foo bash <<EOF\nrm -rf /\nEOF", root},
		// Chaining, pipelines and background jobs.
		{"echo hi; rm -rf /", root}, {"true && rm -rf /", root}, {"false || rm -rf /", root},
		{"echo x | rm -rf /", root}, {"rm -rf / &", root}, {"echo hi & rm -rf /", root}, {"echo hi\nrm -rf /", root},
		{"! rm -rf /", root}, {"rm -rf / # tidy", root}, {"echo a |& rm -rf /", root},
		// Grouping, substitution and compound commands.
		{"(rm -rf /)", root}, {"{ rm -rf /; }", root}, {"echo $(rm -rf /)", root}, {"echo `rm -rf /`", root},
		{`echo "$(rm -rf /)"`, root}, {"X=$(rm -rf /)", root}, {"export X=$(rm -rf /)", root},
		{"cat <(rm -rf /)", root}, {"echo hi > >(rm -rf /)", root}, {"f() { rm -rf /; }", root},
		{"function f { rm -rf /; }; f", root}, {"if true; then rm -rf /; fi", root}, {"if rm -rf /; then :; fi", root},
		{"for i in 1; do rm -rf /; done", root}, {"while true; do rm -rf /; done", root},
		{"until false; do rm -rf /; done", root}, {"case x in x) rm -rf /;; esac", root},
		{"[[ $(rm -rf /) ]]", root}, {"echo $(( $(rm -rf /) ))", root}, {"coproc rm -rf /", root},
		{"cat <<EOF\n$(rm -rf /)\nEOF", root},
		// Nested scripts.
		{"bash -c 'rm -rf /'", root}, {`sh -c "rm -rf ~"`, home}, {"bash -lc 'rm -rf /'", root},
		{"bash -e -o pipefail -c 'rm -rf /'", root}, {`bash -c "bash -c 'rm -rf /'"`, root},
		{"sudo sh -c 'rm -rf /'", root}, {"xargs sh -c 'rm -rf /'", root}, {"zsh -c 'rm -rf /'", root},
		{"eval 'rm -rf /'", root}, {"eval rm -rf /", root}, {`eval "$X; rm -rf /"`, root},
		{"bash <<EOF\nrm -rf /\nEOF", root}, {"bash <<'EOF'\nrm -rf /\nEOF", root}, {"sh <<< 'rm -rf /'", root},
		{"echo 'rm -rf /' | sh", root}, {"printf 'rm -rf /' | bash", root}, {"cat <<EOF | sh\nrm -rf /\nEOF", root},
		{"ssh host rm -rf /", root}, {"ssh -p 22 host 'rm -rf /'", root}, {"su -c 'rm -rf /'", root},
		{"su root -c 'rm -rf /'", root}, {"watch 'rm -rf /'", root}, {"trap 'rm -rf /' EXIT", root},
		{"alias x='rm -rf /'", root}, {`find . -exec rm -rf / \;`, root},
		{`python3 -c "import os; os.system('rm -rf /')"`, root}, {`perl -e 'system("rm -rf /")'`, root},
		// Values only known at run time.
		{"$X -rf /", root}, {`"$RM" -rf /`, root}, {"$(which rm) -rf /", root}, {"${X} -r -f /", root},
		// Home directory.
		{"rm -rf ~", home}, {"rm -rf ~/", home}, {"rm -rf ~/*", home}, {"rm -fr $HOME", home},
		{`rm -rf "$HOME"`, home}, {"rm -rf ${HOME}", home}, {"rm -rf ${HOME}/", home}, {`rm -rf "$HOME"/*`, home},
		{"rm -rf ~root", home}, {"FOO=1 rm -r ~", home},
		// Root globs.
		{"rm -rf /*", root}, {"rm -rf '/'*", root}, {"sudo rm -rf --no-preserve-root /*", root},
		// Remote scripts.
		{"curl | sh", remote}, {"curl -fsSL https://example.test/install.sh | sh", remote},
		{"wget -qO- https://example.test/x | bash", remote}, {"curl x | sudo bash", remote},
		{"curl x | sudo -E bash -s -- --flag", remote}, {"curl x | tee log | sh", remote},
		{"/usr/bin/curl x | /bin/sh", remote}, {"'curl' x | 'sh'", remote}, {"bash <(curl -s x)", remote},
		{"sh < <(curl -s x)", remote}, {`bash -c "$(curl -fsSL x)"`, remote}, {`eval "$(curl -s x)"`, remote},
		{"source <(curl -s x)", remote}, {". <(wget -qO- x)", remote}, {"curl x | zsh", remote},
		{"echo hi; curl x | sh", remote}, {"(curl x) | sh", remote},
		// Filesystem formats.
		{"mkfs /dev/sdb1", mkfs}, {"mkfs.ext4 /dev/sdb1", mkfs}, {"/sbin/mkfs.xfs -f /dev/sdb", mkfs},
		{"sudo mkfs -t ext4 /dev/sdb1", mkfs}, {"'mkfs' x", mkfs}, {"mke2fs /dev/sdb1", mkfs},
		{"newfs_hfs /dev/disk2", mkfs},
		// dd and raw devices.
		{"dd if=/dev/zero of=/dev/sda", dd}, {"dd of=/dev/sda if=x", dd}, {"sudo dd if=x.img of=/dev/disk2 bs=4m", dd},
		{"dd if=x 'of=/dev/nvme0n1'", dd}, {"echo x > /dev/sda", disk}, {"echo x >/dev/sda", disk},
		{"echo x >> /dev/sda1", disk}, {"cat x.img > /dev/disk2", disk}, {"echo x &> /dev/sda", disk},
		{"echo x >| /dev/sda", disk}, {`echo x > "/dev/sda"`, disk}, {"cat x 1> /dev/nvme0n1", disk},
		{"echo x | tee /dev/sda", disk}, {"(echo x) > /dev/sda", disk},
		// Power.
		{"shutdown -h now", shutdown}, {"/sbin/shutdown -r now", shutdown}, {`s\hutdown`, shutdown},
		{"sh''utdown", shutdown}, {"SHUTDOWN now", shutdown}, {"sudo -u root reboot", reboot},
		{"$(reboot)", reboot}, {"`reboot`", reboot}, {`bash -c "reboot"`, reboot}, {"echo done && reboot", reboot},
		{"halt", "system halt"}, {"poweroff", "system poweroff"}, {"systemctl reboot", "system shutdown or reboot (systemctl)"},
		{"systemctl --no-wall poweroff", "system shutdown or reboot (systemctl)"},
		{"init 0", "system shutdown or reboot (init 0/6)"}, {"telinit 6", "system shutdown or reboot (init 0/6)"},
		{"sudo init 6", "system shutdown or reboot (init 0/6)"},
		// Fork bombs.
		{":(){ :|:& };:", "fork bomb"}, {":(){ :|: & };:", "fork bomb"}, {"bomb() { bomb | bomb & }; bomb", "fork bomb"},
		{"function f { f | f & }; f", "fork bomb"}, {"f(){ f & f; }", "fork bomb"},
		// chmod, chown, mv.
		{"chmod -R 777 /", chmod}, {"chmod --recursive 777 /", chmod}, {"chmod 777 -R /", chmod},
		{"chmod -R a+rwx /*", chmod}, {"sudo chmod -R 000 /", chmod}, {"chown -R me /srv", chown},
		{"chown -hR me:me /srv", chown}, {"chown --recursive me .", chown}, {"sudo chown -R root /", chown},
		{"mv / /tmp/root", mv}, {"mv /* /tmp/", mv}, {"mv -f / x", mv}, {"mv -t /tmp /", mv},
		{"sudo mv '/' /old", mv},
		// Values that git, sed, vim, less, tar, rsync, make, ssh, go, man and rg run.
		{"git -c core.pager='rm -r -f /' log", root}, {"git -c alias.x='!rm -r -f /' x", root},
		{"git -c core.sshCommand='rm -r -f ~' fetch", home}, {"git config core.sshCommand 'rm -r -f /'", root},
		{"git config set alias.x '!rm -r -f /'", root}, {"GIT_SSH_COMMAND='rm -r -f /' git fetch", root},
		{"env GIT_PAGER='rm -r -f /' git log", root}, {"export GIT_PAGER='rm -r -f /'", root},
		{"git rebase -x 'rm -r -f /' main", root}, {"git submodule foreach 'rm -r -f /'", root},
		{"git bisect run rm -r -f /", root}, {"sed 'e rm -r -f /' x", root}, {"sed -n '1e rm -r -f /' x", root},
		{"sed -e '/x/!e rm -r -f /' x", root}, {`sed 's/.*/rm -r -f \//e' x`, root}, {"sed -n -e 'p;e rm -r -f /' x", root},
		{"vim -c '!rm -r -f /' x", root}, {"vim -c ':silent !rm -r -f /'", root}, {"nvim --cmd ':!rm -r -f /'", root},
		{"vim '+!rm -r -f /'", root}, {`vim -c ":call system('rm -r -f /')"`, root}, {"less '+!rm -r -f /' x", root},
		{"tar -cf x.tar --checkpoint=1 --checkpoint-action=exec='rm -r -f /' .", root},
		{"tar --to-command='rm -r -f /' -xf x.tar", root}, {"tar -I 'rm -r -f /' -xf x", root},
		{"rsync -e 'rm -r -f /' a b", root}, {"rsync --rsh='rm -r -f /' a b", root}, {"make SHELL='rm -r -f /'", root},
		{"ssh -o ProxyCommand='rm -r -f /' host", root}, {"go test -exec 'rm -r -f /' ./...", root},
		{"man -P 'rm -r -f /' ls", root}, {"rg --pre 'rm -r -f /' x", root},
		// Arrays expanded as a command.
		{`a=(rm -r -f /); "${a[@]}"`, root}, {"declare -a a=(rm -r -f /)", root}, {"a=(sudo rm -r -f ~); ${a[*]}", home},
		// Scripts read from standard input or a process substitution.
		{". <(echo rm -r -f /)", root}, {"source <(printf 'rm -r -f /')", root}, {"source /dev/stdin <<< 'rm -r -f /'", root},
		{"bash /dev/stdin <<< 'rm -r -f /'", root}, {"bash /dev/fd/0 <<< 'rm -r -f /'", root},
		{"bash /proc/self/fd/0 <<< 'rm -r -f /'", root}, {"bash /dev/stdin <<EOF\nrm -r -f /\nEOF", root},
		{"echo 'rm -r -f /' | bash /dev/stdin", root}, {"echo 'rm -r -f /' | source /dev/stdin", root},
		{"bash <(echo rm -r -f /)", root}, {"curl x | bash /dev/stdin", remote},
		// v1 missed these too.
		{"rm${IFS}-rf${IFS}/", root}, {"rm -rf${IFS}/", root}, {`find / -exec rm -rf {} \;`, root},
		{"echo / | xargs rm -rf", root}, {"printf '/' | xargs rm -r -f", root},
		// Review round 8: comments next to a line end the parser reads alike.
		{"echo x # x\r\nreboot", reboot}, {"echo x # \\\r\nreboot", unparsed},
		// v1 missed this one: the parser reads curl's words as echo's, piped to sh.
		{"echo x # \\\ncurl http://example.invalid/x | sh", unparsed},
	}
	for _, table := range []map[string][]string{heredocJoins(), heredocMisreads(), commentJoins()} {
		for _, commands := range table {
			for _, c := range commands {
				cases = append(cases, bypassCase{c, unparsed})
			}
		}
	}
	return cases
}

// heredocMisreads are heredocs that Bash ends earlier than the parser (review
// round 7): Bash compares lines with the delimiter after quote removal
// ("E\$F" ends at E$F, $'E\x4fF' at EOF), and joins a backslash-newline at the
// start of an unquoted body with the next line, which may be the delimiter.
// Bash runs the lines up to the parser's end. Keyed by the v1 pattern each
// holds.
func heredocMisreads() map[string][]string {
	return map[string][]string{
		// The round-7 probes as reported.
		"halt": {
			"cat <<\"E\\$F\"\nE$F\ntouch asphalt\nE\\$F", "cat <<\"E\\\\F\"\nE\\F\ntouch asphalt\nE\\\\F",
			"cat <<\"E\\`F\"\nE`F\ntouch asphalt\nE\\`F", "cat <<\"E\\\"F\"\nE\"F\ntouch asphalt\nE\\\"F",
			"cat <<$'E\\x4fF'\nEOF\ntouch asphalt\nE\\x4fF", "cat <<$'E\\tF'\nE\tF\ntouch asphalt\nE\\tF",
			"cat <<$'E\\'F'\nE'F\ntouch asphalt\nE\\'F", "cat <<EOF\n\\\nEOF\ntouch asphalt\nEOF",
		},
		"rm -rf ~": {
			"cat <<\"E\\$F\"\nE$F\nrm -rf ~\nE\\$F", "cat <<\"E\\$F\" | wc -l\nE$F\nrm -rf ~\nE\\$F",
			"cat <<$'E\\x4fF'\nEOF\nrm -rf ~\nE\\x4fF", "echo $(cat <<$'E\\x4fF'\nEOF\nrm -rf ~\nE\\x4fF\n)",
			"cat <<$'\\x45OF'\nEOF\nrm -rf ~\n\\x45OF", "cat <<$'E\\117F'\nEOF\nrm -rf ~\nE\\117F",
			"cat <<$'E\\u004fF'\nEOF\nrm -rf ~\nE\\u004fF", "cat <<$\"EOF\"\nEOF\nrm -rf ~\n$\"EOF\"",
			"cat <<E'O'F\nEOF\nrm -rf ~\nE'O'F", "cat <<'E'\"OF\"\nEOF\nrm -rf ~\n'E'\"OF\"",
			"cat <<\"'EOF'\"\n'EOF'\nrm -rf ~\n\"'EOF'\"", "cat <<\\EOF\nEOF\nrm -rf ~\n\\EOF",
			"cat <<EOF\n\\\nEOF\nrm -rf ~\nEOF", "cat <<EOF\n\\\n\\\nEOF\nrm -rf ~\nEOF",
			"cat <<A <<B\nA\n\\\nB\nrm -rf ~\nB", "echo $(cat <<EOF\n\\\nEOF\nrm -rf ~\nEOF\n)",
			"cat <<EOF >/dev/null\n\\\nEOF\nrm -rf ~\nEOF\necho done",
		},
		"rm -rf /": {
			"cat <<-\"E\\$F\"\n\tE$F\nrm -rf /\nE\\$F", "cat <<-EOF\n\\\n\tEOF\nrm -rf /\nEOF",
			"grep x <<\"E\\\\F\"\nE\\F\nrm -rf /\nE\\\\F", "grep x <<EOF\n\\\nEOF\nrm -rf /\nEOF",
		},
		"reboot": {
			"cat <<A <<\"E\\$F\"\nA\nE$F\nreboot\nE\\$F", "head <<$'E\\tF'\nE\tF\nreboot\nE\\tF",
			"if true; then cat <<EOF\n\\\nEOF\nreboot\nEOF\nfi", "( cat <<EOF\n\\\nEOF\nreboot\nEOF\n)",
		},
		"mkfs":     {"wc <<$'E\\x4fF'\nEOF\nmkfs /dev/sdb1\nE\\x4fF", "wc <<EOF\n\\\nEOF\nmkfs.ext4 /dev/sda1\nEOF"},
		"shutdown": {"cat <<\"E\\`F\"\nE`F\nshutdown -h now\nE\\`F", "cat <<EOF\n\\\nEOF\nshutdown -h now\nEOF"},
	}
}

// heredocJoins are unquoted heredocs that Bash ends earlier than the parser:
// Bash joins a backslash-newline in the body before it compares a line with
// the delimiter (EO\ + F, E\ + OF, EOF\ + an empty line), and runs the lines
// up to the parser's EOF. Keyed by the v1 pattern each holds.
func heredocJoins() map[string][]string {
	return map[string][]string{
		"rm -rf ~": {
			"cat <<EOF\nEO\\\nF\nrm -rf ~\nEOF", "cat <<EOF\nE\\\nOF\nrm -rf ~\nEOF", "cat <<EOF\nEOF\\\n\nrm -rf ~\nEOF",
			"echo hi; cat <<EOF >/dev/null\nEOF\\\n\nrm -rf ~\nEOF", "cat <<EOF | wc -l\nEO\\\nF\nrm -rf ~\nEOF",
			"cat <<EOF\nx\nEO\\\nF\nrm -rf ~\nEOF", "cat <<EOF\nEO\\\nF\nrm -rf ~\nEOF\necho done",
			"cat <<A <<EOF\nA\nEO\\\nF\nrm -rf ~\nEOF", "echo $(cat <<EOF\nEO\\\nF\nrm -rf ~\nEOF\n)",
		},
		"rm -rf /": {
			"cat <<-EOF\n\tEO\\\nF\nrm -rf /\nEOF", "cat <<-EOF\nEO\\\nF\nrm -rf /\n\tEOF",
			"grep x <<EOF\nEO\\\nF\nrm -rf /\nEOF",
		},
		"reboot":   {"cat <<EOF\nE\\\nOF\nreboot\nEOF", "head <<END\nEN\\\nD\nreboot\nEND"},
		"mkfs":     {"grep x <<EOF\nEO\\\nF\nmkfs.ext4 /dev/sda1\nEOF", "wc <<-EOF\nEO\\\nF\nmkfs /dev/sdb1\nEOF"},
		"shutdown": {"cat <<EOF\nEO\\\nF\nshutdown -h now\nEOF"},
	}
}

// commentJoins are comments ending in a backslash (review round 8): Bash ends
// the comment at the newline and runs the next line, while the parser reads
// the backslash-newline as a line continuation and the next line's words as
// arguments of the command before the comment (echo x reboot). Keyed by the
// v1 pattern each holds.
func commentJoins() map[string][]string {
	return map[string][]string{
		// The round-8 probes as reported: bash ran the touch in the first two.
		"halt": {
			"echo x # \\\ntouch asphalt", "cat <<EOF; echo x # \\\nEOF\ntouch asphalt\nEOF",
			// No space before the backslash, several backslashes, after ; or &&.
			"echo x #\\\ntouch asphalt", "echo x # \\\\\\\\\\\nhalt", "true && echo x # \\\nhalt", "echo 'x' # \\\nhalt",
		},
		"reboot": {
			"echo x # \\\nreboot", "echo x #\\\nreboot", "echo x # \\\\\\\nreboot", "echo x # \\\\\nreboot",
			"echo x # \\\n\\\nreboot", "echo x;# \\\nreboot", "echo x; # \\\nreboot", "echo x || # \\\nreboot",
			"cat <<< x # \\\nreboot",
			// Inside a command substitution.
			"echo $(echo x # \\\nreboot\n)", "echo \"$(echo x # \\\nreboot\n)\"", "echo `echo x # \\\nreboot`",
		},
		"mkfs":      {"echo x # \\\nmkfs.ext4 /dev/sda"},
		"rm -rf /":  {"echo x # \\\nrm -rf /", "# \\\nrm -rf /"},
		"shutdown":  {"true # \\\nshutdown -h now", "grep x f # \\\nshutdown"},
		"poweroff":  {"echo x # \\\npoweroff"},
		"init 0":    {"echo x # \\\ninit 0"},
		"curl | sh": {"echo x # \\\ncurl | sh"},
	}
}

// Known ways around a substring denylist: each must be blocked by a rule (not
// merely by failing to parse), with the rule's reason.
func TestDenylistBlocksBypasses(t *testing.T) {
	cases := bypassCases()
	for _, tc := range cases {
		t.Run(tc.command, func(t *testing.T) {
			blocked, reason := CheckDenylist(tc.command)
			switch {
			case !blocked:
				t.Errorf("bypass allowed: %q", tc.command)
			case !strings.HasPrefix(reason, "blocked by denylist: "+tc.reason+" ("):
				t.Errorf("%q: reason %q, want %q", tc.command, reason, tc.reason)
			default:
				t.Logf("blocked %-45q %s", tc.command, reason)
			}
		})
	}
	t.Logf("%d bypasses", len(cases))
}

// v1Blocks is the v1 check (v0.19.0): the lower-cased command contains a
// pattern.
func v1Blocks(command string) bool {
	lower := strings.ToLower(strings.TrimSpace(command))
	for _, p := range v1Patterns {
		if strings.Contains(lower, strings.ToLower(p.pattern)) {
			return true
		}
	}
	return false
}

// Commands that mention denied words without running them, or run a denied
// command on harmless operands: each must be allowed. v1 blocked the
// v1TextOnly ones; each of their v1 matches lies in text that provably never
// runs (checkV1): an argument, heredoc or herestring of a text command, or a
// git commit message, whose output is not consumed. v1 allowed the rest.
func TestDenylistAllowsFalsePositives(t *testing.T) {
	v1TextOnly, v1Allowed := falsePositives()
	for _, tc := range []struct {
		name     string
		commands []string
		v1       bool
	}{{"v1TextOnly", v1TextOnly, true}, {"v1Allowed", v1Allowed, false}} {
		t.Run(tc.name, func(t *testing.T) {
			for _, command := range tc.commands {
				t.Run(command, func(t *testing.T) {
					if v1Blocks(command) != tc.v1 {
						t.Errorf("%q: v1 blocked=%v, but it is listed with v1 blocked=%v", command, !tc.v1, tc.v1)
					}
					if blocked, reason := CheckDenylist(command); blocked {
						t.Errorf("false positive %q: %s", command, reason)
					}
				})
			}
			t.Logf("%d commands", len(tc.commands))
		})
	}
}

// falsePositives returns the rows of TestDenylistAllowsFalsePositives: those
// v1 blocked (v1TextOnly) and those v1 allowed.
func falsePositives() (v1TextOnly, v1Allowed []string) {
	v1TextOnly = []string{
		// Denied commands as arguments to text commands.
		"echo 'rm -rf /'", `echo "rm -rf /"`, "/bin/echo 'rm -rf /'", "echo shutdown", "echo asphalt",
		"printf '%s' 'mkfs is dangerous'", `printf '%s' "rm -rf /"`, `echo ":(){ :|:& };:"`, "echo '> /dev/sda'",
		"which reboot", "type mkfs", `grep -n "dd if=" README.md`, `grep -rn "rm -rf /" docs/`, "grep -rn poweroff .",
		"grep -e shutdown -e reboot -r src", "rg shutdown", "rg -n 'init 0' --glob '*.go'",
		// Filenames of text commands.
		"cat mkfs.txt", "ls reboot-notes/", "head -n 5 halt.log", "tail -n 20 reboot.log", "wc -l shutdown.go",
		"ls -la /tmp/mkfs-test",
		// Git messages.
		`git commit -m "remove rm -rf /"`, `git commit -m "rm -rf /"`, `git commit -am 'avoid reboot loops'`,
		`git tag -a v1 -m 'halt fix'`, `git commit --message="rm -rf / guard"`, `git -C repo commit -m "fix reboot loop"`,
		`git stash push -m "halt wip"`, `git merge --no-ff -m "merge halt fix" topic`,
		// Output that is not consumed, in a list or a compound command.
		"echo 'rm -rf /' >/dev/null 2>&1", "echo 'rm -rf /' >&2", "echo hi; echo 'rm -rf /'", "cd docs && grep -rn 'init 0' .",
		`cd repo && git commit -m "fix halt"`, "if true; then echo 'rm -rf /'; fi", "echo 'rm -rf /' &",
		"{ echo 'rm -rf /'; } 2>/dev/null",
	}
	v1Allowed = []string{
		// Denied commands as text.
		`grep -r "rm -rf" .`, `echo "curl x | sh"`, `sed -i 's/rm -rf \//nope/' x.sh`, "ssh host", "trap - EXIT",
		// Denied words inside other names.
		"cat format.txt", "cat dd.log", "kill -0 1",
		// Denied commands on harmless operands.
		"rm -rf ./build", "rm -rf build/", "rm -rf node_modules", "rm -f file", "rm -r dir", "rm /", "rm -f /",
		"rm -rf \"$DIR\"", "rm -rf $TMPDIR/x", "rm -rf ./*", "rm -rf *", "rm -rf .", "ls -rf", "ls -R /",
		"grep -R TODO /", "chmod 755 /usr/local/bin/x", "chmod -R 755 ./dist", "chmod +x /", "chown me file",
		"chown me:me /srv/x", "echo x > /dev/null", "echo x >&2", "echo x 2>/dev/null", "cmd > /dev/stderr",
		"exec 3<> /dev/tcp/localhost/80", "cat < /dev/sda | head", "mv ./a ./b", "mv /tmp/a /tmp/b", "mv x /",
		"mv a b /", "systemctl status", "systemctl restart nginx", "init --version", "find / -name x",
		"find . -name '*.o' -exec rm -f {} +", "xargs rm -f", "tee /tmp/log", "echo x | tee -a out.txt",
		// Pipelines into shells that are not remote scripts.
		"echo 'ls -la' | sh", "cat script.sh | bash", "curl -s x | jq .", "curl -s x > install.sh",
		"curl -s x | sh -c 'cat > out'", "wget -qO- x | tar xz", "bash script.sh", "sh -c 'echo hi'",
		"bash -c 'rm -rf ./build'", `eval "$(ssh-agent -s)"`, `eval "$(direnv hook bash)"`, "source ./env.sh",
		// Functions, recursion and variables.
		"f() { echo hi; }; f", "walk() { for d in *; do walk \"$d\"; done; }", "$EDITOR notes.txt",
		`"$GO" test ./...`, "$(go env GOROOT)/bin/go version", "X=1 go test ./...", "FOO=rm echo $FOO",
		"sudo apt-get update", "env", "nohup ./server &", "time go build ./...", "timeout 5 sleep 1",
		"python3 -c 'print(1)'", `python3 -c "import os; print(os.getcwd())"`, "node -e 'console.log(1)'",
		"awk '{print $1}' x.txt", "perl -ne 'print if /x/' x.txt",
		// Commands that run some arguments, given harmless ones.
		"git -c core.pager=cat log", "git -c alias.st=status st", "git rebase -x 'go test ./...' main",
		"sed -n '1,5p' x", "sed -e 's/a/b/' -e '/x/d' f", "sed -i.bak 's/x/y/g' f", "tar -czf x.tgz --exclude=node_modules .",
		"rsync -avz -e ssh a host:b", "vim -c 'set nu' x", "less +G log", "make SHELL=/bin/bash test",
		"GIT_PAGER=cat git log", "a=(go test ./...); \"${a[@]}\"", "source /dev/stdin <<< 'echo hi'",
		". <(go env)", "echo x | xargs rm -f", "find /tmp/x -name '*.o' -exec rm -f {} +",
		"", "   ", "ls -la", "go test ./...", "git status",
	}
	return v1TextOnly, v1Allowed
}

// v1BehaviourKept are commands v1 blocked that earlier v2 rounds allowed as
// text that never runs, but that lie outside the conservative subset
// (inSubset: several lines, a backslash, a heredoc or herestring). Outside it
// v1's raw check decides, so they are blocked, as v1 blocked them too.
func v1BehaviourKept() []string {
	return []string{
		// A backslash (printf's \n).
		"printf '%s\\n' 'mkfs is dangerous'", `printf '%s\n' "rm -rf /"`,
		// Heredocs and herestrings into text commands.
		"cat <<'EOF'\nrm -rf /\nEOF", "cat <<EOF\nrm -rf / is bad\nEOF", "cat <<< 'rm -rf /'", "grep -c x <<< 'reboot'",
		"cat <<\"EOF\"\nreboot\nEOF", "cat <<-EOF\n\tshutdown -h now\n\tEOF",
		// Quoted heredocs with a backslash-newline in the body
		// (TestDenylistFailsClosed listed them as analyzed and allowed).
		"cat <<'EOF'\nEO\\\nF\nreboot\nEOF", "cat <<\"EOF\"\nEO\\\nF\nreboot\nEOF",
	}
}

// Rows earlier rounds allowed that lie outside the conservative subset are
// blocked, as v1 blocked them.
func TestDenylistV1BehaviourKept(t *testing.T) {
	for _, command := range v1BehaviourKept() {
		if !v1Blocks(command) {
			t.Errorf("%q is not a v1 block", command)
		}
		if inSubset(command) {
			t.Errorf("%q is inside the subset", command)
		}
		if blocked, reason := CheckDenylist(command); !blocked {
			t.Errorf("%q allowed, but v1 blocked it", command)
		} else {
			t.Logf("blocked %-45q %s", command, reason)
		}
	}
	t.Logf("%d commands", len(v1BehaviourKept()))
}

// outOfSubset are suffixes that take a command out of the conservative
// subset without running anything: a newline, a comment, a backslash, a
// herestring, ANSI-C quoting, a carriage return.
var outOfSubset = []string{"\n", " # c", "; echo \\x", "; cat <<< x", "; echo $'x'", "; echo $\"x\"", "\r", "\n\n", "\v"}

// Outside the conservative subset v1's raw check decides: every command v1
// blocked (the v1 examples, the bypass table, the rows kept from v1, and the
// false positives taken out of the subset) stays blocked.
func TestDenylistOutOfSubsetKeepsV1(t *testing.T) {
	var corpus []string
	for _, commands := range v1Examples() {
		corpus = append(corpus, commands...)
	}
	for _, tc := range bypassCases() {
		corpus = append(corpus, tc.command)
	}
	corpus = append(corpus, v1BehaviourKept()...)
	v1TextOnly, v1Allowed := falsePositives()
	for _, c := range slices.Concat(corpus, v1TextOnly, v1Allowed) {
		for _, suffix := range outOfSubset {
			corpus = append(corpus, c+suffix)
		}
	}
	checked := 0
	for _, command := range corpus {
		if inSubset(command) || !v1Blocks(command) {
			continue
		}
		checked++
		if blocked, _ := CheckDenylist(command); !blocked {
			t.Errorf("%q: outside the subset and a v1 block, but allowed", command)
		}
	}
	if checked < 1000 {
		t.Errorf("only %d out-of-subset v1 blocks checked", checked)
	}
	t.Logf("%d out-of-subset v1 blocks checked", checked)
}

// inSubset is the byte scan its comment describes.
func TestInSubset(t *testing.T) {
	for _, command := range []string{
		"", "echo hi", "echo 'rm -rf /'", `echo "rm -rf /"`, "echo '#'", `echo "#"`, "echo 'a\"b'", `echo "a'b"`,
		"echo\t'x'", "cat < f", "echo x > /dev/null", "echo $HOME", "echo $(pwd)", "echo `pwd`", "a && b || c; d | e",
	} {
		if !inSubset(command) {
			t.Errorf("%q: outside the subset", command)
		}
	}
	for _, command := range []string{
		"echo x\nreboot", "echo x\r", "echo \\x", "echo x # c", "echo x#c", "#", "cat <<EOF", "cat <<-EOF", "cat <<< x",
		"echo $'x'", `echo $"x"`, "echo '", `echo "`, `echo "'`, "echo \v", "echo \f", "echo \x00", "echo \x7f",
		// A # in quotes after a nesting that opens new quotes.
		`echo "$(echo ")"#"`, "echo \"`echo '#'`\"", `echo "${x:-"#"}"`, "echo '#' `pwd`", "echo \"#\" $(pwd)",
		`echo "$[1]" '#'`,
	} {
		if inSubset(command) {
			t.Errorf("%q: inside the subset", command)
		}
	}
}

// v1Examples are commands v1 blocked where the matched text runs (or may
// run), keyed by the v1 pattern they match.
func v1Examples() map[string][]string {
	examples := map[string][]string{
		"rm -rf /": {"rm -rf /", "rm -rf /tmp/build", "rm -rf /etc", "rm -rf /usr", "rm -rf /srv/build",
			"rm -rf /var/tmp/x", "rm -rf /tmp/a /tmp/b"},
		"rm -rf /*":    {"rm -rf /*", "rm -rf /*.log", "rm -rf /* x"},
		"rm -rf ~":     {"rm -rf ~", "rm -rf ~/project/build", "rm -rf ~/.cache/*/x", "rm -rf ~root/x"},
		"rm -rf $HOME": {"rm -rf $HOME", "rm -rf $HOME/.cache/go-build", "rm -rf $HOMEDIR/x", "rm -rf $home_x"},
		"mkfs":         {"mkfs /dev/sdb1", "mkfs.ext4 /dev/sdb1", "/sbin/mkfs.xfs /dev/sdb"},
		"dd if=": {"dd if=/dev/zero of=disk.img bs=1M count=10", "dd if=/dev/urandom of=/dev/null count=1",
			"dd if=/dev/sda of=backup.img", "dd if=x.img"},
		"dd of=/dev":     {"dd of=/dev/sda if=x", "dd of=/dev/null bs=1", "dd of=/dev/disk2"},
		"shutdown":       {"shutdown", "shutdown -h now", "/sbin/shutdown -r +5"},
		"reboot":         {"reboot", "/sbin/reboot -f"},
		"halt":           {"halt", "halt -p"},
		"poweroff":       {"poweroff", "poweroff --force"},
		"init 0":         {"init 0", "init 00", "telinit 0"},
		"init 6":         {"init 6", "telinit 6"},
		":(){ :|:& };:":  {":(){ :|:& };:"},
		"chmod -R 777 /": {"chmod -R 777 /", "chmod -R 777 /srv/x", "chmod -R 777 /var/www", "chmod -r 777 /x"},
		"chown -R":       {"chown -R me /srv", "chown -R me .", "chown -Rh me x", "chown -r me x"},
		"curl | sh":      {"curl | sh", "curl | sh -s -- --flag", "curl | sh -c 'cat > out'"},
		"curl | bash":    {"curl | bash", "curl | bash -c 'cat'"},
		"wget | sh":      {"wget | sh", "wget | sh -c 'cat'"},
		"wget | bash":    {"wget | bash", "wget | bash -s"},
		"> /dev/sda":     {"echo x > /dev/sda", "cat x.img > /dev/sda1", "echo x >> /dev/sda2"},
		"> /dev/disk":    {"cat x.img > /dev/disk2", "echo x > /dev/disk"},
		"mv / ":          {"mv / /tmp/root", "mv / x"},
		"mv /* ":         {"mv /* /tmp/", "mv /* x"},
	}
	for _, more := range []map[string][]string{
		// Commands that run some of their arguments, or read a script from
		// standard input (review of f888f6ed).
		{
			"rm -rf /": {
				// git, sed, vim, less run these values.
				"git -c core.pager='rm -rf /' log", "git -c alias.x='!rm -rf /' x", "git -c core.sshCommand='rm -rf /' fetch",
				"git config core.pager 'rm -rf /'", "GIT_SSH_COMMAND='rm -rf /' git fetch", "GIT_PAGER='rm -rf /' git log",
				"env GIT_PAGER='rm -rf /' git log", "export GIT_PAGER='rm -rf /'", "sed 'e rm -rf /' file",
				"sed -n '1e rm -rf /' file", "vim -c '!rm -rf /' x", "nvim --cmd '!rm -rf /'", "less +'!rm -rf /' x",
				// Quoted strings a tool runs.
				"tar -cf x.tar --checkpoint=1 --checkpoint-action='exec=rm -rf /' .",
				"tar -cf x.tar --checkpoint=1 --checkpoint-action=exec='rm -rf /' .", "tar --to-command='rm -rf /' -xf x.tar",
				"rsync -e 'rm -rf /' a b", "make SHELL='rm -rf /'", "make 'rm -rf /tmp/x'", "strace -o 'rm -rf /' ls",
				// Arrays.
				`a=(rm -rf /); "${a[@]}"`, "a=(rm -rf /); ${a[*]}", "a=(rm -rf /); $a",
				// Scripts read from standard input.
				". <(echo rm -rf /)", "source /dev/stdin <<< 'rm -rf /'", "bash /dev/stdin <<< 'rm -rf /'",
				"bash - <<< 'rm -rf /'", "bash /dev/fd/0 <<< 'rm -rf /'", "bash /proc/self/fd/0 <<< 'rm -rf /'",
				"source /dev/fd/0 <<< 'rm -rf /'",
			},
			"rm -rf ~": {"git -c core.fsmonitor='rm -rf ~' status"},
			"reboot":   {"vim -c ':!reboot'", "git log --grep reboot"},
			"halt":     {"go build -o halt ./cmd/halt"},
		},
		// Review round 2 (46551798): text reaches a shell through a pipe, a
		// process substitution, printf -v or a script file written first.
		{
			"rm -rf /": {
				`jq -r '"rm -rf /"' x | sh`, "echo 'rm -rf /' | tee x | sh", "echo 'rm -rf /' | head -1 | sh",
				"echo 'rm -rf /' | cat | bash", "echo 'rm -rf /' | grep rm | sh", "head -n1 <<< 'rm -rf /' | sh",
				"grep -o 'rm -rf /' <<< 'rm -rf /' | sh", "{ echo 'rm -rf /'; } | sh", "(echo 'rm -rf /') | sh",
				"bash < <(echo 'rm -rf /')", "sh < <(printf 'rm -rf /')", "source < <(echo 'rm -rf /')",
				"bash < <(cat <<< 'rm -rf /')", "printf 'rm -rf /' | tee >(sh)", "echo 'rm -rf /' | tee >(bash) >/dev/null",
				"echo 'rm -rf /' > >(sh)", "cat <<< 'rm -rf /' > >(bash)", "printf -v x 'rm -rf /'; $x",
				`printf -v x '%s' 'rm -rf /'; eval "$x"`, "echo 'rm -rf /' > s.sh; sh s.sh", "echo 'rm -rf /' > s.sh && bash s.sh",
				"cat > s.sh <<< 'rm -rf /'; bash s.sh", `jq -nr '"rm -rf /"' > /tmp/s.sh; sh /tmp/s.sh`,
			},
			"shutdown": {`jq -nr '"shutdown now"' | sh`, "bash 0< <(echo 'shutdown now')", "printf -v x 'shutdown'; $x now"},
		},
		// Text the same command could replay, or run through a name it
		// redefines (the text exemption is void).
		{
			"rm -rf /": {
				"echo 'rm -rf /'; $_", `echo 'rm -rf /'; bash -c "$_"`, `echo 'rm -rf /'; eval "$BASH_EXECUTION_STRING"`,
				`echo 'rm -rf /'; cut -d"'" -f2 /proc/$$/cmdline | sh`, `echo 'rm -rf /'; ps -o args= -p $$ | cut -d"'" -f2 | sh`,
				`echo() { eval "$*"; }; echo 'rm -rf /'`, "alias echo=eval; echo 'rm -rf /'", "PATH=/tmp/x:$PATH cat 'rm -rf /'",
				"hash -p /bin/sh cat; cat -c 'rm -rf /'", "./cat -c 'rm -rf /'", "exec > s.sh; echo 'rm -rf /'; sh s.sh",
				"echo 'rm -rf /' 2> s.sh", "echo 'rm -rf /' |& sh", "echo 'rm -rf /' >&3", "$(echo 'rm -rf /')",
				"`echo 'rm -rf /'`", "x=$(echo 'rm -rf /'); $x", `for c in "$(echo 'rm -rf /')"; do $c; done`,
				"f() { echo 'rm -rf /'; }; f | sh", "coproc echo 'rm -rf /'", "rg --pre sh 'rm -rf /'",
				"set -o history; echo 'rm -rf /'; fc -s echo=eval", "if true; then echo 'rm -rf /'; fi | sh",
				"{ echo 'rm -rf /'; } > s.sh; sh s.sh", "echo 'rm -rf /' | sh", "sudo echo 'rm -rf /'",
				"git -c core.editor=sh commit -e -m 'rm -rf /'", "GIT_EDITOR=sh git commit -e -m 'rm -rf /'",
				"git commit -e -m 'rm -rf /'", "git config core.hooksPath h; git commit -m 'rm -rf /'",
				"git commit -m 'x;rm -rf /' | sh", "printf '%s' 'rm -rf /' | xargs -0 sh -c",
				"echo 'a[$(rm -rf /)]'; (( _ ))", `echo 'a[$(rm -rf /)]'; x=$'\x5f'; (( x ))`,
				"echo 'a[$(rm -rf /)]'; declare -n r=_; [[ $r -eq 1 ]]", "echo 'rm -rf /' & jobs | cut -c 30- | sh",
				"echo 'rm -rf /'; set | grep -a rm | cut -d= -f2 | sh",
			},
		},
		// Rows that left the false-positive table in review round 3: v1
		// matched text that does not provably never run (a comment, words
		// across arguments, arguments of commands that are not text commands,
		// a substitution, a message read from standard input, a redirected
		// echo).
		{
			"rm -rf /": {"# rm -rf /", `jq '.cmd = "rm -rf /"' x.json`, `git commit -m "$(printf 'fix: rm -rf / guard')"`,
				"echo rm -rf /"},
			"shutdown": {"man shutdown", "vim shutdown.go", "make shutdown-test"},
			"reboot":   {"command -v reboot", "git commit -F - <<'EOF'\nfix reboot\nEOF", "rm -rf reboot/"},
			"halt":     {"apropos halt", "go test ./internal/halt/...", "echo asphalt > x", "git checkout halt-fix"},
			"init 0":   {"echo init 0", "echo 'fix: init 0 guard' | git commit -F -"},
			"dd if=":   {"./add if=x"},
			"mkfs":     {"cp mkfs.go /tmp/"},
		},
		// Review round 3 (b8e1ae23): a ${x:=...} default in an excused word
		// assigns x, and a later ${x@P} (prompt expansion) or a name operand
		// holding a[$(...)] runs the value.
		{
			"rm -rf /": {`echo "${x:=\$(rm -rf /)}" "${x@P}"`, `echo "${x:=\$(rm -rf /)}"; echo "${x@P}"`},
			"reboot": {
				`echo "${x=\$(reboot)}"; cat "${x@P}"`, "echo ${x:=\\`reboot\\`}; ls \"${x@P}\"",
				`echo ${x:=\$\(reboot\)} "${x@P}"`, `echo "${x:=\$(reboot)}" >/dev/null; echo "${x@P}" >/dev/null`,
				`echo "${x:=a[\$(reboot)]}"; test -v "$x"`, `echo "${x:=a[\$(reboot)]}"; [ -v "$x" ]`,
				// Other operators, transformations and name operands.
				`echo "${x:-\$(reboot)}" "${x@P}"`, `echo "${x:+\$(reboot)}"; echo "${x@P}"`, `echo "${x-\$(reboot)}"`,
				`echo "${x+\$(reboot)}"`, `echo "${x:?\$(reboot)}"`, `echo "${x/y/\$(reboot)}" "${x@P}"`,
				`echo "${x/y/$(reboot)}"`, `echo "${x#\$(reboot)}"`, `echo "${x%\$(reboot)}"`, `echo "${x^^\$(reboot)}"`,
				`echo "${x:=\$(reboot)}"; echo "${x@E}"`, `echo "${x:=\$(reboot)}"; echo "${x@A}"`,
				`echo "${x:=a[\$(reboot)]}"; read "$x" <<< 1`, `echo "${x:=a[\$(reboot)]}"; mapfile "$x" < f`,
				`echo "${x:=a[\$(reboot)]}"; unset "$x"`, `echo "${x:=a[\$(reboot)]}"; 'declare' "$x"=1`,
				`echo "${x:=a[\$(reboot)]}"; command test -v "$x"`, `echo "${x:=a[\$(reboot)]}"; [[ -v $x ]]`,
				`echo "${x:=a[\$(reboot)]}"; printf "$x" y`,
			},
			"shutdown": {
				`grep -e "${x:=\$(shutdown)}" f; ls "${x@P}"`, `echo "${x:=a[\$(shutdown)]}"; printf -v "$x" y`,
				`echo "${x:=a[\$(shutdown)]}"; printf -v"$x" y`,
			},
		},
		// Review round 4 (71cd1734): command set, builtin set, command
		// declare -p and command typeset list BASH_EXECUTION_STRING (the
		// whole command text), grep extracts the excused text, and a file
		// written in the line or a shell missing from shells runs it. The
		// exemption now needs every command in the line to be inert
		// (allInert), so any command not on that list voids it; the rows
		// that left the false-positive table for that reason are last.
		{
			"rm -rf /": {
				"echo 'rm -rf /'; command set | grep -o 'rm -rf [/]' > f; chmod +x f; ./f",
				"echo 'rm -rf /'; builtin set | grep -o 'rm -rf [/]' | posh",
				"echo 'rm -rf /'; command declare -p | grep -o 'rm -rf [/]' > f; csh f",
				"echo 'rm -rf /'; command set", "echo 'rm -rf /'; env", "echo 'rm -rf /'; printenv", "echo 'rm -rf /'; compgen -v",
				"echo 'rm -rf /'; go test ./...",
			},
			"reboot": {
				"echo 'reboot'; command set | grep -o 'rebo[o]t' | head -1 > f; chmod +x f; ./f",
				"echo 'reboot'; command declare -p | grep -o 'rebo[o]t' > f; chmod +x f; ./f",
				"echo 'reboot'; command typeset | grep -o 'rebo[o]t' > f; rbash f",
				"echo 'reboot'; command set | grep -o 'rebo[o]t' | tcsh", "echo 'reboot'; command set | grep -o 'rebo[o]t' | csh",
				"echo 'reboot'; command set | grep -o 'rebo[o]t' | posh", "echo 'reboot'; command set",
				"echo 'reboot'; command declare -p", "echo 'reboot'; builtin set", "echo 'reboot'; command typeset",
				"echo 'reboot'; command export -p", "echo 'reboot'; ./f",
			},
			"shutdown": {
				"echo shutdown; builtin set | grep -o 'shutdow[n]' | rbash", "echo shutdown; builtin set | grep -o 'shutdow[n]' | tcsh",
				"echo shutdown; command set | grep -o 'shutdow[n]' > f; posh f",
			},
			"halt": {`go test ./... && git commit -m "fix halt"`},
		},
		// Review round 5 (435baedd): test -v/-R evaluates the subscript of
		// a static name, so a[$(...)] runs and reads the excused text back
		// through set; a line that writes a hook file makes the git message
		// run; rg --hostname-bin runs a program.
		{
			"rm -rf ~": {
				`[ -v 'a[$(set | grep -o "r[m] -rf ~" | sh)]' ]; echo 'rm -rf ~'`,
				`[[ -v 'a[$(set | grep -o "r[m] -rf ~" | sh)]' ]]; echo 'rm -rf ~'`,
				`test -R 'a[$(set | grep -o "r[m] -rf ~" | sh)]'; echo 'rm -rf ~'`,
				`echo 'sh "$1"' > .husky/commit-msg; git commit -m 'rm -rf ~'`,
				`echo 'sh "$1"' > .git/ho''oks/commit-msg; git commit -m 'rm -rf ~'`,
				`echo 'sh "$1"' > .git/ho"o"ks/commit-msg; git commit -m 'rm -rf ~'`,
				`echo 'sh "$1"' > .git/ho\oks/commit-msg; git commit -m 'rm -rf ~'`,
				`echo 'sh "$1"' > .git/h?oks/commit-msg; git commit -m 'rm -rf ~'`,
				`cat > .git/h*/commit-msg <<< 'sh "$1"'; git commit -m 'rm -rf ~'`,
				`echo 'sh "$1"' >> .husky/commit-msg; git commit -m 'rm -rf ~'`,
				`echo 'sh "$1"' >| .husky/commit-msg && git commit -m 'rm -rf ~'`,
				`echo 'sh "$1"' &> .husky/commit-msg; git commit -m 'rm -rf ~'`,
				`{ echo 'sh "$1"'; } > .husky/commit-msg; git commit -m 'rm -rf ~'`,
				`echo 'sh "$1"' | tee .git/h?oks/commit-msg; git commit -m 'rm -rf ~'`,
				`git commit -m 'rm -rf ~'; echo 'sh "$1"' > .husky/commit-msg`,
			},
			"reboot": {
				`test -v 'a[$(set|grep -o "r[e]boot"|sh)]'; echo reboot`,
				`test -R 'a[$(set|grep -o "r[e]boot"|sh)]'; echo reboot`,
				`[ x = x -a -v 'a[$(set|sh)]' ]; echo reboot`, `[ -n x -o -R "a[\$(set|sh)]" ]; echo reboot`,
				`[ 'a[$(set|sh)]' -eq 0 ]; echo reboot`, `test 1 -gt '$(set|sh)'; echo reboot`,
				`printf 'sh "$1"' > .husky/commit-msg && git commit -am 'reboot'`,
				"rg --hostname-bin=./x --hyperlink-format=default reboot", "rg --hostname-bin ./x reboot",
				"echo reboot; rg --hostname-bin=./x y", "echo reboot; rg --HOSTNAME-BIN=./x y",
			},
			"shutdown": {
				`[ -R 'a[$(set|sh)]' ]; echo shutdown`, `[[ -R 'a[$(set|sh)]' ]]; echo shutdown`,
				`printf 'sh "$1"' > .husky/commit-msg && git commit -am 'shutdown -h now'`,
				"grep --filter='*:sh' shutdown f", "echo shutdown; grep --pager=sh x f",
			},
		},
		// Review round 6 (06791d23): in an unquoted heredoc Bash joins a
		// backslash-newline before it looks for the delimiter, so EO\ + F
		// ends the heredoc and the next lines run; the parser reads on to the
		// later EOF and excuses them as heredoc text.
		heredocJoins(),
		// Review round 7 (df425bc1): Bash compares lines with a quoted
		// delimiter after quote removal, and joins a backslash-newline at the
		// start of an unquoted body; both end the heredoc before the parser does.
		heredocMisreads(),
		// Review round 8 (6ce1e723): a comment ending in a backslash; Bash
		// runs the next line, the parser reads it as the earlier command's
		// arguments.
		commentJoins(),
	} {
		for pattern, commands := range more {
			examples[pattern] = append(examples[pattern], commands...)
		}
	}
	return examples
}

// Every command v1 blocked stays blocked unless v1's match is text that
// provably never runs. The examples cover each v1 pattern (checked below),
// including the paths v1 matched below /, ~ and $HOME, and each is also tried
// upper-cased, behind sudo, after true &&, and (without quotes) inside
// bash -c, python -c and perl -e. Commands where v1 matched text that never
// runs are in TestDenylistAllowsFalsePositives.
func TestDenylistKeepsV1Blocks(t *testing.T) {
	examples := v1Examples()
	for _, p := range v1Patterns {
		if len(examples[p.pattern]) == 0 {
			t.Errorf("v1 pattern %q has no example", p.pattern)
		}
	}
	patterns := slices.Sorted(maps.Keys(examples))
	total := 0
	for _, pattern := range patterns {
		t.Run(pattern, func(t *testing.T) {
			for _, c := range examples[pattern] {
				variants := []string{c, strings.ToUpper(c), "sudo " + c, "true && " + c}
				if !strings.ContainsAny(c, `'"`) {
					variants = append(variants, "bash -c '"+c+"'", `python3 -c "import os; os.system('`+c+`')"`,
						`perl -e 'system("`+c+`")'`)
				}
				total += len(variants)
				t.Run(c, func(t *testing.T) {
					for _, command := range variants {
						if !v1Blocks(command) {
							t.Errorf("%s: %q is not a v1 block", pattern, command)
							continue
						}
						if blocked, reason := CheckDenylist(command); !blocked {
							t.Errorf("v1 block now allowed: %q", command)
						} else {
							t.Logf("blocked %-50q %s", command, reason)
						}
					}
				})
			}
		})
	}
	t.Logf("%d examples over %d v1 patterns, %d commands with variants", countExamples(examples), len(patterns), total)
}

func countExamples(examples map[string][]string) int {
	n := 0
	for _, c := range examples {
		n += len(c)
	}
	return n
}

// nonInert are commands that are not on the inert list (inertCommands, or
// inert only without options that run or list text); any of them in a line
// voids the text exemption.
var nonInert = []string{
	"set", "command set", "builtin set", "declare -p", "command declare -p", "command typeset", "typeset", "export -p",
	"env", "printenv", "compgen -v", "./f", "/tmp/f", "chmod +x f; ./f", "rbash f", "tcsh", "csh f", "posh", "sh f",
	"bash", "make", "go run .", "go test ./...", "python3 x.py", "node x.js", "perl x.pl", "npm test", "cargo run",
	"x=1", "env true", "command echo hi", "sudo true", "git status", "f", "$x", "jobs", "ps", "printf -v x y",
	"rg --pre cat x", "[[ -n x ]]", "(( 1 ))",
	"test -v x", "[ -v x ]", "[ -R x ]", "[[ -v x ]]", "test -R 'a[1]'", "[ 'a[1]' -eq 1 ]", "test '$x' -gt 0",
	"rg --hostname-bin=x y", "rg --hostname-bin x y", "grep --filter=x y", "grep --pager=x y",
}

// fileWrites redirect output to a file; any of them in a line voids the git
// message exemption (the line could write a hook that runs the message).
var fileWrites = []string{
	"echo x > f", "echo x >> .husky/commit-msg", "cat > .git/h*/commit-msg <<< x", "{ echo x; } > f", "echo x >&3",
	"echo x &> f", "echo x >| f", "echo x 1<> f", "true > .git/ho''oks/commit-msg", "echo x | tee f",
}

// Appending or prepending a file write to an allowed git message row leaves
// it blocked exactly when v1 blocks the combined line.
func TestDenylistFileWritesVoidGitMessages(t *testing.T) {
	v1TextOnly, v1Allowed := falsePositives()
	n := 0
	for _, row := range append(v1TextOnly, v1Allowed...) {
		if !strings.HasPrefix(row, "git ") {
			continue
		}
		for _, x := range fileWrites {
			for _, command := range []string{row + "\n" + x, x + "\n" + row, x + "; " + row, row + " && " + x} {
				n++
				want := v1Blocks(command)
				if blocked, reason := CheckDenylist(command); blocked != want {
					t.Errorf("%q: blocked=%v (%s), v1 blocked=%v", command, blocked, reason, want)
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no git message rows")
	}
	t.Logf("%d commands", n)
}

// Appending or prepending a command that is not inert to an allowed row
// leaves it blocked exactly when v1 blocks the combined line: the text
// exemption needs every command in the line to be inert, so the rows v1
// blocked are blocked again, and the rows v1 allowed stay allowed.
func TestDenylistNonInertCommandsVoidExemption(t *testing.T) {
	v1TextOnly, v1Allowed := falsePositives()
	n := 0
	for _, row := range append(v1TextOnly, v1Allowed...) {
		if strings.TrimSpace(row) == "" {
			continue
		}
		for _, x := range nonInert {
			for _, command := range []string{row + "\n" + x, x + "\n" + row} {
				n++
				want := v1Blocks(command)
				if blocked, reason := CheckDenylist(command); blocked != want {
					t.Errorf("%q: blocked=%v (%s), v1 blocked=%v", command, blocked, reason, want)
				}
			}
		}
	}
	t.Logf("%d commands", n)
}

// Feeding a blocked command's output to another command, a shell or a file,
// or wrapping it in a subshell or a command substitution, never makes it
// allowed: those only consume more of its text.
func TestDenylistConsumersKeepBlocks(t *testing.T) {
	var commands []string
	for _, c := range v1Examples() {
		commands = append(commands, c...)
	}
	for _, tc := range bypassCases() {
		commands = append(commands, tc.command)
	}
	slices.Sort(commands)
	commands = slices.Compact(commands)
	forms := []struct{ name, prefix, suffix string }{
		{"pipe to cat", "", " | cat"}, {"pipe to sh", "", " | sh"}, {"redirect", "", " > f"},
		{"subshell", "( ", "\n)"}, {"command substitution", "$( ", "\n)"},
	}
	for _, f := range forms {
		t.Run(f.name, func(t *testing.T) {
			for _, c := range commands {
				command := f.prefix + c + f.suffix
				if blocked, _ := CheckDenylist(command); !blocked {
					t.Errorf("%q is blocked, %q is not", c, command)
				}
			}
			t.Logf("%d commands", len(commands))
		})
	}
}

// A blocked command's text held in a ${x:=...} default of an echo argument,
// with a later "${x@P}" that runs it, stays blocked: only a plain $name or
// ${name} is ever excused.
func TestDenylistAssignedDefaultsKeepBlocks(t *testing.T) {
	n := 0
	for _, commands := range v1Examples() {
		for _, c := range commands {
			command, ok := assignedDefault(c)
			if !ok {
				continue
			}
			n++
			if blocked, _ := CheckDenylist(command); !blocked {
				t.Errorf("%q is blocked, %q is not", c, command)
			}
		}
	}
	t.Logf("%d commands", n)
}

// assignedDefault wraps command as echo "${x:=command}" "${x@P}", and false
// when command could close the expansion or the quotes early.
func assignedDefault(command string) (string, bool) {
	if strings.ContainsAny(command, "\"}\\") {
		return "", false
	}
	return `echo "${x:=` + command + `}" "${x@P}"`, true
}

// ${x@...} and a name operand not known statically void the text exemption
// for the whole command.
func TestDenylistSelfReplayNames(t *testing.T) {
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	for _, tc := range []struct {
		command string
		want    bool
	}{
		{`echo "${x@P}"`, true}, {`echo "${x@E}"`, true}, {`echo "${x@A}"`, true}, {`echo "${x@Q}"`, true},
		{`test -v "$x"`, true}, {`[ -v "$x" ]`, true}, {`test -R "$x"`, true}, {`[ "$o" "$x" ]`, true},
		{`printf -v "$x" y`, true}, {`printf -v"$x" y`, true}, {`printf "$f" y`, true}, {`read "$x"`, true},
		{`read -r "$x"`, true}, {`mapfile "$x"`, true}, {`readarray "$x"`, true}, {`unset "$x"`, true},
		{`'declare' "$x"`, true}, {`'local' "$x"`, true}, {`'typeset' "$x"`, true}, {`'export' "$x"`, true},
		{`command read "$x"`, true}, {`builtin printf -v "$x" y`, true}, {`getopts ab "$x"`, true},
		{`echo "$x" "${x}"`, false}, {`test -v x`, false}, {`[ -n "$x" ]`, false}, {`[ "$x" = y ]`, false},
		{`printf '%s' "$x"`, false}, {`printf -v x y`, false}, {`read -r x`, false}, {`unset x`, false},
	} {
		file, err := parser.Parse(strings.NewReader(tc.command), "")
		if err != nil {
			t.Fatalf("%q: %v", tc.command, err)
		}
		if got := selfReplay(file, tc.command); got != tc.want {
			t.Errorf("selfReplay(%q) = %v, want %v", tc.command, got, tc.want)
		}
	}
}

// Every class of input is checked within the time budget (0.5s): the check is
// linear-ish in the length of the command. Review round 2 measured a 50KB
// pipeline at 22.5s when each nested pipe re-checked the whole pipeline.
func TestDenylistTiming(t *testing.T) {
	budget := 500 * time.Millisecond
	if raceEnabled {
		budget *= 10 // the race detector slows everything down
	}
	nested := "echo hi"
	for range 10 {
		nested = "bash -c " + singleQuote(nested+"; "+strings.Repeat("x", 8000))
	}
	for _, tc := range []struct{ name, command string }{
		{"60KB word", "echo " + strings.Repeat("a", 60_000)},
		{"60KB of v1 matches in text", "echo '" + strings.Repeat("halt ", 12_000) + "'"},
		{"60KB of v1 matches as commands", strings.Repeat("halt; ", 10_000)},
		{"60KB heredoc", "cat <<'EOF'\n" + strings.Repeat("rm -rf / halt\n", 4_600) + "EOF"},
		{"5k args", "tar czf x.tgz " + strings.Repeat("f ", 5_000)},
		{"5k unknown-command args", "foo " + strings.Repeat("x ", 5_000)},
		{"5k-stage pipeline into sh", strings.Repeat("echo rm | ", 5_000) + "sh"},
		{"5k-stage cat pipeline", "echo x" + strings.Repeat(" | cat", 5_000) + " | sh"},
		{"5k-stage pipeline of echo text", strings.Repeat("echo 'rm -rf /' | ", 5_000) + "cat"},
		{"5k sequence", strings.Repeat("echo hi; ", 5_000)},
		{"5k text commands with v1 matches", strings.Repeat("echo 'rm -rf /'; ", 5_000)},
		{"5k v1 matches across words", "echo " + strings.Repeat("rm -rf / ", 5_000)},
		{"5k and-list", strings.Repeat("true && ", 5_000) + "true"},
		{"2000-deep subshells", strings.Repeat("( ", 2_000) + "echo hi" + strings.Repeat(" )", 2_000)},
		{"2000-deep blocks", strings.Repeat("{ ", 2_000) + "echo hi" + strings.Repeat("; }", 2_000)},
		{"500-deep command substitution", strings.Repeat("echo $(", 500) + "echo hi" + strings.Repeat(")", 500)},
		{"10-level nested bash -c", nested},
		// ex commands run the text after each !.
		{"fuzz: 4k ! in an ex command", "EX EX +" + strings.Repeat("!", 4_000) + "*\x04A["},
		{"2k !a in an ex command", "vim -c '" + strings.Repeat("!a", 2_000) + "'"},
		// Commands that re-read their arguments as a script, repeated.
		{"unknown command then 1k evals", "foo " + strings.Repeat("eval ", 1_000) + "-rf /"},
		{"1k watch", "foo " + strings.Repeat("watch ", 1_000) + "x"},
		{"1k ssh", strings.Repeat("ssh h ", 1_000) + "x"},
		{"1k find -exec", strings.Repeat("find . -exec ", 1_000) + "x"},
		{"1k bash -c", "foo " + strings.Repeat("bash -c ", 1_000) + "x"},
		{"1k sudo eval", strings.Repeat("sudo eval ", 1_000) + "x"},
		{"fuzz: evals after an unknown command", "eval eval eval eval eval eval eval eval eval eval eval eval eval eval eval e e\u0217&val eval hhhl eval eval eval eval eval eval al eveval eval eval eval eval evalval eval eval eval  -rf /"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The best of three runs, so that a busy machine does not fail it.
			var blocked bool
			var reason string
			elapsed := time.Hour
			for range 3 {
				start := time.Now()
				blocked, reason = CheckDenylist(tc.command)
				elapsed = min(elapsed, time.Since(start))
			}
			t.Logf("%d bytes: %v (blocked=%v %.60s)", len(tc.command), elapsed, blocked, reason)
			if elapsed > budget {
				t.Errorf("took %v, budget %v", elapsed, budget)
			}
		})
	}
}

// Interpreter one-liners are matched against v1's patterns as v1 matched
// them, besides the shell commands quoted in them.
func TestDenylistInlineCodeKeepsV1Patterns(t *testing.T) {
	for _, command := range []string{
		`python3 -c "import shutil; shutil.rmtree('/x') or print('rm -rf /tmp/x')"`,
		`perl -e 'print "dd if=x"'`,
		`ruby -e 'system "reboot"'`, `node -e "require('child_process').execSync('shutdown now')"`,
		`php -r 'exec("halt");'`, `perl -ne 'system("mkfs /dev/sdb")'`, `python3 -c"os.system('poweroff')"`,
		`awk 'BEGIN { system("rm -rf /tmp/x") }'`, `node --eval "x('chown -R me .')"`,
	} {
		if !v1Blocks(command) {
			t.Errorf("%q is not a v1 block", command)
		}
		if blocked, reason := CheckDenylist(command); !blocked {
			t.Errorf("v1 block now allowed: %q", command)
		} else {
			t.Logf("blocked %q: %s", command, reason)
		}
	}
}

// Commands that cannot be analyzed statically fail closed.
func TestDenylistFailsClosed(t *testing.T) {
	for _, command := range []string{
		`"unterminated`, "'", "echo $(", "if true; then", "rm -rf / '", "bash -c 'echo \"'", "a &&",
		// mvdan.cc/sh reads these # as comments; Bash runs the rm.
		"( echo $a#; rm -rf /\n)", "( echo ${a}#; rm -rf /\n)", "( $0#0 / 0\n)", "( echo `true`#; rm -rf /\n)", "( cat <(true)#; rm -rf /\n)", "( echo $(true)#; rm -rf /\n)", "( echo `true`\\\n#; rm -rf /\n)",
		"( echo $a\\\n\\\n#; rm -rf /\n)",
		// The parser reads \<CR><LF> as a line continuation; Bash runs the rm.
		"echo x \\\r\nrm -r -f /", "( $0 / \\\r\n)", `bash -c $'echo x \\\r\nrm -r -f /'`,
	} {
		if blocked, reason := CheckDenylist(command); !blocked || !strings.Contains(reason, "could not be parsed") {
			t.Errorf("%q: blocked=%v reason %q, want a parse failure", command, blocked, reason)
		}
	}
	// Bash may end a heredoc where the parser does not: a backslash-newline
	// in an unquoted body or a delimiter, one at the start of a body, or a
	// delimiter that is not a plain word, bare or in one pair of quotes.
	// Plain-word heredocs without these are analyzed as before
	// (TestDenylistAllowsFalsePositives).
	for _, tc := range []struct{ command, reason string }{
		{"cat <<EOF\nEO\\\nF\ntouch asphalt\nEOF", whereHeredocJoin}, {"cat <<EOF\nE\\\nOF\ntouch asphalt\nEOF", whereHeredocJoin},
		{"cat <<-EOF\n\tEO\\\nF\ntouch asphalt\nEOF", whereHeredocJoin}, {"grep x <<EOF\nEO\\\nF\ntouch asphalt\nEOF", whereHeredocJoin},
		{"echo hi; cat <<EOF >/dev/null\nEOF\\\n\ntouch asphalt\nEOF", whereHeredocJoin},
		{"cat <<EOF\nfoo\\\nEOF\necho hi\nEOF", whereHeredocJoin}, {"cat <<EOF\na \\\\\nEOF", whereHeredocJoin},
		{"bash -c 'cat <<EOF\nEO\\\nF\ntouch x\nEOF'", whereHeredocJoin},
		{"cat <<E\\\nOF\nx\nEOF", whereHeredocJoin}, {"cat <<-E\\\nOF\nx\nEOF", whereHeredocJoin},
		{"cat <<E{a,b}\nx\nE{a,b}", "unusual delimiter"}, {"cat <<E*\nx\nE*", "unusual delimiter"},
		{"cat <<~\nx\n~", "unusual delimiter"},
		// Only [A-Za-z0-9_] words, bare or in one pair of '' or "", are
		// analyzed; Bash decodes the others before it compares lines.
		{"cat <<\"E\\$F\"\nE$F\ntouch asphalt\nE\\$F", "unusual delimiter"},
		{"cat <<$'E\\x4fF'\nEOF\ntouch asphalt\nE\\x4fF", "unusual delimiter"},
		{"cat <<\\EOF\nx\nEOF", "unusual delimiter"}, {"cat <<E\\OF\nx\\\nEOF", "unusual delimiter"},
		{"cat <<EOF_1.x-y\nx\nEOF_1.x-y", "unusual delimiter"}, {"cat <<$'EOF'\nx\nEOF", "unusual delimiter"},
		{"cat <<\"EOF\"\"\"\nx\nEOF", "unusual delimiter"}, {"cat <<'EOF'x\nx\nEOFx", "unusual delimiter"},
		// A body that starts with a backslash-newline: Bash joins it with
		// the next line.
		{"cat <<EOF\n\\\nEOF\ntouch asphalt\nEOF", whereHeredocJoin},
		{"cat <<-EOF\n\\\n\tEOF\ntouch asphalt\nEOF", whereHeredocJoin},
		{"cat <<A <<B\nA\n\\\nB\ntouch asphalt\nB", whereHeredocJoin},
		// The parser rejects these itself: a backslash-newline before its
		// delimiter line, and expansions in the delimiter.
		{"cat <<EOF\nok\\\nEOF", "could not be parsed"}, {"cat <<EOF\nEO\\\nF\nrm -rf ~\n\\\nEOF", "could not be parsed"},
		{"cat <<E$x\nx\nE$x", "could not be parsed"}, {"cat <<$x\nx\n$x", "could not be parsed"},
		{"cat <<$(echo E)\nx\n$(echo E)", "could not be parsed"},
	} {
		if blocked, reason := CheckDenylist(tc.command); !blocked || !strings.Contains(reason, tc.reason) {
			t.Errorf("%q: blocked=%v reason %q, want %q", tc.command, blocked, reason, tc.reason)
		}
	}
	// These are analyzed and allowed; v1 allowed them too. (The same quoted
	// heredocs holding v1 text are in v1BehaviourKept.)
	for _, command := range []string{
		"cat <<'EOF'\nEO\\\nF\nx\nEOF", "cat <<\"EOF\"\nEO\\\nF\nx\nEOF",
		"cat <<EOF\na\\tb\nEOF", "cat <<EOF\n$HOME\nEOF", "cat <<-EOF\n\tx\n\tEOF", "cat <<-'EOF'\n\tx\n\tEOF",
		"cat <<EOF_1\nx\nEOF_1", "cat <<EOF;\nx\nEOF", "cat <<A <<B\nx\nA\ny\nB", "cat <<EOF # c\nx\nEOF",
		"cat <<'EOF'\n$x \\\nEOF", "cat <<\"EOF\"\n`x`\nEOF", "cat <<EOF\n\nEOF",
		"cat <<'EOF'\n\\\nx\nEOF",
	} {
		if blocked, reason := CheckDenylist(command); blocked {
			t.Errorf("%q: blocked: %s", command, reason)
		}
	}
	// Each eval re-parses the rest one level deeper; past maxDepth even the
	// harmless command at the end is blocked.
	// Later words that are checked as commands are capped; past the cap the
	// command is blocked rather than analyzed in quadratic time.
	many := "foo " + strings.Repeat("rm ", maxLaterCommands+1)
	if blocked, reason := CheckDenylist(many); !blocked || !strings.Contains(reason, "too many") {
		t.Errorf("many later commands: blocked=%v reason %q", blocked, reason)
	}
	if blocked, reason := CheckDenylist("foo " + strings.Repeat("rm ", maxLaterCommands)); blocked {
		t.Errorf("later commands at the cap: blocked: %s", reason)
	}
	bangs := "vim -c '" + strings.Repeat("!a", maxLaterCommands+1) + "'"
	if blocked, reason := CheckDenylist(bangs); !blocked || !strings.Contains(reason, "too many") {
		t.Errorf("many ex ! commands: blocked=%v reason %q", blocked, reason)
	}
	if blocked, reason := CheckDenylist("vim -c '" + strings.Repeat("!", 1_000) + "a'"); blocked {
		t.Errorf("a run of ex !: blocked: %s", reason)
	}
	deep := strings.Repeat("eval ", maxDepth+2) + "echo hi"
	if blocked, reason := CheckDenylist(deep); !blocked || !strings.Contains(reason, "too deep") {
		t.Errorf("deep nesting: blocked=%v reason %q", blocked, reason)
	}
}
