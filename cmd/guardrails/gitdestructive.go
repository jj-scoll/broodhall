package main

// Destructive git verbs that throw away work git cannot bring back (the CLAUDE.md
// destructive-command policy): branch -D, stash (bare, drop, clear), reset --hard,
// checkout/restore of ".", checkout/switch --force, clean -f, push --delete and --mirror, and
// worktree remove --force of a worktree with something to lose. They answer with PreToolUse "ask", so the user confirms each
// one; they never block and never pass silently. Commands the shell parser rejects are read
// as loose words instead (gitDestructiveText).

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// gitDestructive names the first destructive git invocation in cmds, the parse of cmd, as
// rule and what it loses.
func gitDestructive(cmds []simpleCmd, cmd, cwd, home string) (rule, what string) {
	proven := -1 // forced worktree removals shown to lose nothing, counted at the first one
	for _, c := range cmds {
		if len(c.Words) == 0 {
			continue
		}
		sub, args := gitSub(c.Words)
		r, w := gitDestructiveArgs(sub, args)
		if r == "git-worktree-remove" {
			if proven < 0 {
				proven = provenWorktreeRemovals(cmd, cwd, home)
			}
			if proven > 0 {
				proven--
				continue
			}
		}
		if r != "" {
			return r, w
		}
	}
	return "", ""
}

// literalDir resolves p against dir, or "" when the text does not fix where it leads.
func literalDir(dir, p, home string) string {
	if p == "-" || strings.ContainsAny(p, "$`*?[{") || strings.HasPrefix(p, "~") && p != "~" && !strings.HasPrefix(p, "~/") {
		return ""
	}
	if dir == "" && !filepath.IsAbs(p) && !strings.HasPrefix(p, "~") {
		return ""
	}
	return resolveDir(dir, p, home)
}

var segSplit = regexp.MustCompile(`[;&|()` + "`" + `\n]`)

// gitDestructiveText is the fallback for text the parser rejects: it cuts at separators and
// reads each `git ...` stretch as words, so it errs toward asking.
func gitDestructiveText(cmd string) (rule, what string) {
	cmd = strings.NewReplacer(`"`, " ", `'`, " ").Replace(cmd)
	for _, seg := range segSplit.Split(cmd, -1) {
		w := strings.Fields(seg)
		for i, word := range w {
			if word != "git" {
				continue
			}
			sub, args := gitSub(w[i:])
			if r, what := gitDestructiveArgs(sub, args); r != "" {
				return r, what
			}
		}
	}
	return "", ""
}

// shortFlags collects the letters of short-option clusters (-fd, -Rv) in args.
func shortFlags(args []string) string {
	var b strings.Builder
	for _, a := range args {
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") {
			b.WriteString(a[1:])
		}
	}
	return b.String()
}

func hasArg(args []string, want ...string) bool {
	for _, a := range args {
		for _, w := range want {
			if a == w {
				return true
			}
		}
	}
	return false
}

// hasLong reports whether args hold the long option full or a prefix of it, which git takes
// when no other option begins the same way; a prefix of one letter is left alone.
func hasLong(args []string, full ...string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if len(a) > 3 && strings.HasPrefix(a, "--") && slices.ContainsFunc(full, func(f string) bool { return strings.HasPrefix(f, a) }) {
			return true
		}
	}
	return false
}

// hasWholeTree reports whether a pathspec means every file: ".", "*" or "**" however the
// path is spelled, or the repository root by magic (":/", ":(top)").
func hasWholeTree(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		rest, magic := strings.CutPrefix(a, ":(top)")
		if !magic {
			rest, magic = strings.CutPrefix(a, ":/")
		}
		if magic && rest == "" {
			return true
		}
		if rest == "" {
			return false
		}
		p := path.Clean(rest)
		return p == "." || p == "*" || p == "**"
	})
}

// hasShort reports whether a short-option cluster before "--" holds flag; a letter in valued
// ends its cluster, the rest being its value (-bfix names a branch).
func hasShort(args []string, flag rune, valued string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if len(a) < 2 || a[0] != '-' || a[1] == '-' {
			continue
		}
		for _, c := range a[1:] {
			if c == flag {
				return true
			}
			if strings.ContainsRune(valued, c) {
				break
			}
		}
	}
	return false
}

func gitDestructiveArgs(sub string, args []string) (rule, what string) {
	flags := shortFlags(args)
	switch sub {
	case "branch":
		if strings.Contains(flags, "D") || (hasArg(args, "--delete") || strings.Contains(flags, "d")) && (hasArg(args, "--force") || strings.Contains(flags, "f")) {
			return "git-branch-D", "git branch -D force-deletes a branch, even one with unmerged commits"
		}
	case "stash":
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return "git-stash", "git stash moves all uncommitted changes out of the working tree"
		}
		if args[0] == "drop" || args[0] == "clear" {
			return "git-stash", "git stash " + args[0] + " deletes saved stashes for good"
		}
	case "reset":
		if hasLong(args, "--hard") {
			return "git-reset-hard", "git reset --hard discards uncommitted changes and moves the branch"
		}
	case "checkout":
		if hasWholeTree(args) {
			return "git-checkout-dot", "git checkout . overwrites every uncommitted change in the directory"
		}
		if hasLong(args, "--force") || hasShort(args, 'f', "bB") {
			return "git-checkout-force", "git checkout --force switches branches over uncommitted changes and discards them"
		}
	case "switch":
		if hasLong(args, "--force", "--discard-changes") || hasShort(args, 'f', "cC") {
			return "git-checkout-force", "git switch --force switches branches over uncommitted changes and discards them"
		}
	case "worktree":
		if len(args) > 0 && args[0] == "remove" && (hasLong(args, "--force") || hasShort(args[1:], 'f', "")) {
			return "git-worktree-remove", "git worktree remove --force deletes a worktree with its uncommitted and untracked files"
		}
	case "restore":
		// --staged alone only unstages; --worktree (or no --staged) overwrites files.
		staged := hasArg(args, "--staged") || strings.Contains(flags, "S")
		worktree := hasArg(args, "--worktree") || strings.Contains(flags, "W")
		if hasWholeTree(args) && (!staged || worktree) {
			return "git-checkout-dot", "git restore . overwrites every uncommitted change in the directory"
		}
	case "clean":
		if (hasArg(args, "--force") || strings.Contains(flags, "f")) && !hasArg(args, "--dry-run") && !strings.Contains(flags, "n") {
			return "git-clean-f", "git clean -f deletes untracked files for good"
		}
	case "push":
		// --delete, -d, or a refspec with an empty source (:branch) deletes the remote ref;
		// a dry run deletes nothing.
		if pushDryRun(args) {
			break
		}
		if hasLong(args, "--mirror") {
			return "git-push-mirror", "git push --mirror overwrites and deletes remote branches and tags to match this repository"
		}
		del := hasArg(args, "--delete") || strings.Contains(flags, "d")
		for _, a := range args {
			del = del || len(a) > 1 && a[0] == ':'
		}
		if del {
			return "git-push-delete", "git push --delete deletes the branch or tag on the remote, and with it any commits only it holds"
		}
	}
	return "", ""
}

func askDecision(rule, what string) decision {
	return decision{Ask: true, Rule: rule,
		Msg: "ASK: " + what + ". Confirm with the user before running it; prefer a reversible step (git stash push, a backup branch, git status first)."}
}
