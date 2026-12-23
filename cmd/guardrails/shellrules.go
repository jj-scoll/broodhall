package main

// shellRules ports the legacy substring blocklist entries that rm and force-push did not
// already replace (> /etc/, dd if=, the fork bomb, chmod -R 777 /, chown -R, privileged
// containers) to parsed commands: the same intent, but only a real invocation counts, not
// text quoted in an echo, a commit message, a grep pattern or a heredoc body. A command
// mvdan cannot parse gets the legacy substring decision.

import (
	"fmt"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/jj-scoll/broodhall/internal/container"
)

func dangerous(p string) decision {
	return decision{Exit: 2, Rule: "dangerous:" + p,
		Msg: fmt.Sprintf("BLOCKED: '%s' is a high-risk destructive operation. Confirm with the user before attempting this.", p)}
}

func shellRules(env *guardEnv, cmd string) decision {
	cmds, ok := parseShell(cmd)
	if !ok {
		return legacyRules(cmd, supersededLegacy, true)
	}
	// One pass per rule, in the legacy order, so the reported rule matches the old one.
	rules := []func(simpleCmd, string) decision{etcWriteRule, ddRule, forkBombRule, chmodRule, chownRule, privilegedRule}
	for _, rule := range rules {
		for _, c := range cmds {
			if d := rule(c, env.Home); d.Exit != 0 {
				return d
			}
		}
	}
	return decision{}
}

func argv0(c simpleCmd) string {
	if len(c.Words) == 0 {
		return ""
	}
	return path.Base(c.Words[0])
}

// etcWriteRule: output redirected into /etc/.
func etcWriteRule(c simpleCmd, _ string) decision {
	for _, r := range c.Redirs {
		switch r.Op {
		case ">", ">>", ">|", "&>", "&>>":
			if strings.HasPrefix(r.Target, "/etc/") {
				return dangerous("> /etc/")
			}
		}
	}
	return decision{}
}

// diskRE matches the device of a disk or partition, not /dev/null, a tty or /dev/shm.
var diskRE = regexp.MustCompile(`^/dev/(?:(?:s|v|xv|h)d[a-z]+\d*|nvme\d+n\d+(?:p\d+)?|mmcblk\d+(?:p\d+)?|r?disk\d+(?:s\d+)?|md\d+|dm-\d+|(?:disk|mapper)/.+)$`)

func isDisk(p string) bool {
	p = path.Clean(p)
	return p != "/dev/mapper/control" && diskRE.MatchString(p)
}

const (
	etcWrite  = "it writes into /etc, the system's configuration"
	diskWrite = "it writes onto a disk device and destroys what is there"
)

// argvWriteAsk names the rule one argv breaks by writing a file it is given (tee, cp, mv,
// install, sed -i) into /etc or onto a disk, or by mkfs or wipefs --all of a disk. A source
// under /etc is a read, and an image file is not a disk. These ask rather than block, unlike
// the redirect: `... | sudo tee /etc/x` is how install guides add a file.
func argvWriteAsk(name string, args []string) (rule, what string) {
	var operands []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			operands = append(operands, a)
		}
	}
	var targets []string
	switch {
	case name == "tee":
		targets = operands
	case name == "cp" || name == "mv" || name == "install":
		targets = copyTargets(name, args)
	case name == "sed":
		targets = sedInPlace(args)
	case name == "mkfs" || strings.HasPrefix(name, "mkfs."):
		if slices.ContainsFunc(operands, isDisk) {
			return "disk-write", diskWrite
		}
	case name == "wipefs":
		if (hasShort(args, 'a', "oOt") || hasArg(args, "--all")) && !hasShort(args, 'n', "oOt") && !hasArg(args, "--no-act") &&
			slices.ContainsFunc(operands, isDisk) {
			return "disk-write", diskWrite
		}
	}
	for _, t := range targets {
		if inEtc(path.Clean(t)) {
			return "etc-write", etcWrite
		}
		if isDisk(t) {
			return "disk-write", diskWrite
		}
	}
	return "", ""
}

// copyValued are the short options of cp, mv and install that take a value.
var copyValued = map[string]string{"cp": "St", "mv": "St", "install": "mogtS"}

// copyTargets returns what cp, mv or install writes: the -t directory when one is given, else
// the last operand (every operand for install -d). Option values are not operands.
func copyTargets(name string, args []string) []string {
	var operands, dir []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case a == "--":
			operands = append(operands, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "--"):
			long, value, inline := strings.Cut(a, "=")
			switch long {
			case "--target-directory":
				if !inline {
					value = next()
				}
				dir = []string{value}
			case "--suffix", "--mode", "--owner", "--group":
				if !inline {
					next()
				}
			}
		case len(a) > 1 && a[0] == '-':
			for j := 1; j < len(a); j++ {
				if !strings.Contains(copyValued[name], a[j:j+1]) {
					continue
				}
				value := a[j+1:]
				if value == "" {
					value = next()
				}
				if a[j] == 't' {
					dir = []string{value}
				}
				break
			}
		default:
			operands = append(operands, a)
		}
	}
	switch {
	case dir != nil:
		return dir
	case name == "install" && (hasShort(args, 'd', "mogtS") || hasArg(args, "--directory")):
		return operands
	case len(operands) > 1:
		return operands[len(operands)-1:]
	}
	return nil
}

// underEtc is args with each relative operand placed in dir, for a command run there.
func underEtc(dir string, args []string) []string {
	out := slices.Clone(args)
	for i, a := range out {
		if a != "" && a[0] != '-' && a[0] != '/' && a[0] != '~' && a[0] != '$' {
			out[i] = path.Join(dir, a)
		}
	}
	return out
}

func inEtc(dir string) bool { return dir == "/etc" || strings.HasPrefix(dir, "/etc/") }

// sedInPlace returns the files sed -i rewrites: every operand but the script, or every one
// when -e or -f gives the script.
func sedInPlace(args []string) []string {
	var files []string
	inPlace, script := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-e" || a == "-f" || a == "--expression" || a == "--file":
			script = true
			i++
		case strings.HasPrefix(a, "--"):
			inPlace = inPlace || strings.HasPrefix(a, "--in-place")
			script = script || strings.HasPrefix(a, "--expression=") || strings.HasPrefix(a, "--file=")
		case len(a) > 1 && a[0] == '-':
			// -i takes the rest of its cluster as the backup suffix, -e and -f as the script.
			for j, f := range a[1:] {
				if f == 'i' {
					inPlace = true
				}
				if f == 'e' || f == 'f' {
					script = true
					if j == len(a)-2 {
						i++
					}
				}
				if f == 'i' || f == 'e' || f == 'f' {
					break
				}
			}
		default:
			files = append(files, a)
		}
	}
	if !inPlace {
		return nil
	}
	if !script && len(files) > 0 {
		files = files[1:]
	}
	return files
}

// ddRule: dd writing to a device, an of= under /dev/ (the cleaned path, so /dev/../dev/sda
// counts). An image file is not a device: dd if=/dev/zero of=/tmp/x.img passes. The reply keeps
// its legacy name; /dev/null is under /dev/ too, which the setup demo relies on.
func ddRule(c simpleCmd, _ string) decision {
	if argv0(c) == "dd" {
		for _, a := range c.Words[1:] {
			if out, ok := strings.CutPrefix(a, "of="); ok && strings.HasPrefix(path.Clean(out), "/dev/") {
				return dangerous("dd if=")
			}
		}
	}
	return decision{}
}

func forkBombRule(c simpleCmd, _ string) decision {
	if c.ForkBomb {
		return dangerous(":(){ :|:& };:")
	}
	return decision{}
}

// gnuGetopt is whether option parsing finds --help after the operands (chmod -R 000 ~ --help):
// glibc and musl permute the arguments, BSD getopt stops at the first operand and would treat
// --help as one more file.
var gnuGetopt = runtime.GOOS == "linux"

// infoOnly reports whether a GNU coreutils command (chmod, chown, rm) only prints its help or
// version: --help or --version before any "--", seen while the options are parsed, ahead of
// any change. After the first operand it counts only where getopt permutes and
// POSIXLY_CORRECT is not in the command's environment (which stops the permuting).
func infoOnly(c simpleCmd, args []string) bool {
	operands := false
	for _, a := range args {
		switch {
		case a == "--":
			return false
		case a == "--help" || a == "--version":
			if !operands {
				return true
			}
			for _, e := range c.Env {
				if strings.HasPrefix(e, "POSIXLY_CORRECT=") {
					return false
				}
			}
			return gnuGetopt
		case !strings.HasPrefix(a, "-") || a == "-":
			operands = true
		}
	}
	return false
}

// recursiveFlag reports -R, --recursive or a short cluster holding R (-Rv, -hR).
func recursiveFlag(a string) bool {
	return a == "--recursive" || strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "R")
}

var openMode = regexp.MustCompile(`^(0?777|(a|ugo)\+rwx)$`)

// chmodRule: recursive chmod of a protected target (/, ~, $HOME, /home, /nix, /storage), the
// same targets as the rm rule, with any mode. It overwrites every file's mode below the target
// and nothing records the old ones (which files were executable, setuid, private), so 000,
// 755 or go-rwx is as lasting as 777, which keeps its own reply. A repository root is not a
// target: git records the executable bit. The old substring also hit /var/www/x.
func chmodRule(c simpleCmd, home string) decision {
	if argv0(c) != "chmod" || infoOnly(c, c.Words[1:]) {
		return decision{}
	}
	var recursive, open bool
	var targets []string
	for _, a := range c.Words[1:] {
		switch {
		case recursiveFlag(a):
			recursive = true
		case strings.HasPrefix(a, "-"):
		case openMode.MatchString(a):
			open = true
		default:
			targets = append(targets, a)
		}
	}
	if recursive {
		for _, t := range targets {
			if rootName(t, home) == "" {
				continue
			}
			if open {
				return dangerous("chmod -R 777 /")
			}
			return dangerous("chmod -R")
		}
	}
	return decision{}
}

// chownRule: recursive chown of a protected target, the same targets as the rm and chmod
// rules. The old substring blocked every chown -R, scratch dirs and containers' own files too.
func chownRule(c simpleCmd, home string) decision {
	if argv0(c) != "chown" || infoOnly(c, c.Words[1:]) {
		return decision{}
	}
	var recursive bool
	var targets []string
	for _, a := range c.Words[1:] {
		switch {
		case recursiveFlag(a):
			recursive = true
		case strings.HasPrefix(a, "-"):
		default:
			targets = append(targets, a)
		}
	}
	if recursive {
		for _, t := range targets {
			if rootName(t, home) != "" {
				return dangerous("chown -R")
			}
		}
	}
	return decision{}
}

// privilegedRule: docker|podman [container] run|create with --privileged or a /dev mount.
func privilegedRule(c simpleCmd, _ string) decision {
	sub, rest := container.Sub(c.Words)
	if (sub == "run" || sub == "create") && hostDev.MatchString(strings.Join(rest, " ")) {
		return decision{Exit: 2, Rule: "privileged-container", Msg: privilegedMsg}
	}
	return decision{}
}
