package main

// When a forced `git worktree remove` may pass without asking: only when the guard can prove
// that the worktree has nothing to lose. That takes a command made of steps that are known to
// write nothing before the removal, literal paths, and a repository it can look at without
// running any program the repository names. Everything else asks.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"mvdan.cc/sh/v3/syntax"
)

var worktreeTimeout = 2 * time.Second // a test shortens it

// quietCmds write nothing, so they may run before a removal without making the look stale.
var quietCmds = map[string]bool{"ls": true, "echo": true, "pwd": true, "true": true, "test": true, "[": true,
	"grep": true, "head": true, "tail": true, "cat": true, "wc": true, "du": true}

// quietGitSubs are the git subcommands that leave every worktree's files as they were.
var quietGitSubs = map[string]bool{"status": true, "log": true, "show": true, "diff": true, "rev-parse": true, "branch": true}

type worktreeProof struct {
	home   string
	proven int  // forced removals shown to lose nothing
	stale  bool // something ran that the look cannot account for
}

// provenWorktreeRemovals counts the forced worktree removals in cmd, in order, that are
// shown to lose nothing. It stops counting at the first step it cannot account for.
func provenWorktreeRemovals(cmd, cwd, home string) int {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(cmd), "")
	if err != nil {
		return 0
	}
	p := &worktreeProof{home: home}
	for _, s := range f.Stmts {
		p.stmt(s, &cwd)
	}
	return p.proven
}

// stmt accounts for one statement run in *dir ("" when unknown).
func (p *worktreeProof) stmt(s *syntax.Stmt, dir *string) {
	if s.Background || s.Coprocess || slices.ContainsFunc(s.Redirs, redirWrites) || slices.ContainsFunc(s.Redirs, redirRuns) {
		p.stale = true
	}
	switch c := s.Cmd.(type) {
	case nil:
	case *syntax.CallExpr:
		p.call(c, dir)
	case *syntax.BinaryCmd:
		x, y := *dir, *dir
		switch c.Op {
		case syntax.AndStmt:
			p.stmt(c.X, dir)
			p.stmt(c.Y, dir)
		case syntax.OrStmt: // Y runs when X failed: a cd in either leaves the directory open
			p.stmt(c.X, &x)
			if x != *dir {
				y = ""
			}
			p.stmt(c.Y, &y)
			if x != *dir || y != *dir {
				*dir = ""
			}
		default: // a pipe: each side is a subshell
			p.stmt(c.X, &x)
			p.stmt(c.Y, &y)
		}
	case *syntax.Subshell:
		inner := *dir
		for _, s := range c.Stmts {
			p.stmt(s, &inner)
		}
	case *syntax.Block:
		for _, s := range c.Stmts {
			p.stmt(s, dir)
		}
	default:
		p.stale = true
	}
}

// redirRuns reports whether a redirect's word or heredoc body runs a command.
func redirRuns(r *syntax.Redirect) bool {
	found := false
	for _, w := range []*syntax.Word{r.Word, r.Hdoc} {
		if w != nil {
			syntax.Walk(w, func(n syntax.Node) bool {
				switch n.(type) {
				case *syntax.CmdSubst, *syntax.ProcSubst:
					found = true
				}
				return !found
			})
		}
	}
	return found
}

// redirWrites reports whether a redirect may write a file.
func redirWrites(r *syntax.Redirect) bool {
	switch r.Op {
	case syntax.RdrIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
		return false
	case syntax.DplOut:
		w := wordText(r.Word)
		return w != "1" && w != "2" && w != "-"
	}
	return wordText(r.Word) != "/dev/null"
}

// literalArg is w as the command gets it, when the shell cannot make it anything else.
func literalArg(w *syntax.Word) (string, bool) {
	for _, part := range w.Parts {
		switch q := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(q.Value, `*?[{\`) {
				return "", false
			}
		case *syntax.SglQuoted:
			if q.Dollar {
				return "", false
			}
		case *syntax.DblQuoted:
			if q.Dollar || slices.ContainsFunc(q.Parts, func(p syntax.WordPart) bool { _, lit := p.(*syntax.Lit); return !lit }) {
				return "", false
			}
		default:
			return "", false
		}
	}
	return wordText(w), true
}

func (p *worktreeProof) call(c *syntax.CallExpr, dir *string) {
	words := make([]string, len(c.Args))
	for i, a := range c.Args {
		w, ok := literalArg(a)
		if !ok {
			p.stale = true
			return
		}
		words[i] = w
	}
	if len(c.Assigns) > 0 || len(words) == 0 {
		p.stale = true
		return
	}
	switch name := words[0]; {
	case name == "cd" || name == "pushd" || name == "popd":
		next := ""
		if name != "popd" && len(words) == 2 {
			next = literalDir(*dir, words[1], p.home)
		}
		*dir = next
	case name == "git":
		p.git(words[1:], *dir)
	case !quietCmds[name]:
		p.stale = true
	}
}

func (p *worktreeProof) git(args []string, dir string) {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch {
		case args[0] == "-C" && len(args) > 1:
			dir = literalDir(dir, args[1], p.home)
			args = args[2:]
		case args[0] == "--no-pager" || args[0] == "-P":
			args = args[1:]
		default: // -c, --git-dir, --work-tree and the like change what git does
			p.stale = true
			return
		}
	}
	if len(args) == 0 || args[0] != "worktree" {
		if len(args) == 0 || !quietGitSubs[args[0]] || slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--output") }) {
			p.stale = true
		}
		return
	}
	switch args = args[1:]; {
	case len(args) > 0 && (args[0] == "list" || args[0] == "prune"):
	case len(args) > 0 && args[0] == "remove":
		if !hasLong(args, "--force") && !hasShort(args[1:], 'f', "") {
			return // git itself refuses a worktree with something to lose
		}
		var paths []string
		for _, a := range args[1:] {
			if !strings.HasPrefix(a, "-") {
				paths = append(paths, a)
			}
		}
		if !p.stale && len(paths) == 1 && worktreeClean(dir, paths[0], p.home) {
			p.proven++
			return
		}
		p.stale = true
	default:
		p.stale = true
	}
}

// gitLocationVars point git at another repository, index or configuration.
var gitLocationVars = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_NAMESPACE", "GIT_CONFIG_PARAMETERS"}

// repoProgramRE are the settings a repository must not have for the guard to look inside it:
// those that name a program git runs while reading files, pull in more settings, fetch, or
// change which files a status lists. core.fsmonitor and core.hooksPath are overridden
// instead.
var repoProgramRE = regexp.MustCompile(`^(filter|include|includeif|protocol)\.|^core\.(worktree|excludesfile|sshcommand|alternaterefscommand)$|` +
	`^diff\.(external|.*\.(textconv|command))$|^remote\..*\.(promisor|partialclonefilter)$|^extensions\.partialclone$`)

// worktreeGit is a git that looks only: no index lock, no fetch, no prompt, and nothing the
// repository could set to run a program while it reads.
func worktreeGit(ctx context.Context, dir string, a ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}, a...)...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0")
	c.WaitDelay = 200 * time.Millisecond
	return c
}

// worktreeClean reports whether the worktree `git worktree remove arg` run in dir would
// delete is shown to hold no change and no untracked file. It takes no index lock and runs no
// program the repository names; a repository that names one is not looked into.
func worktreeClean(dir, arg, home string) bool {
	if dir == "" || slices.ContainsFunc(gitLocationVars, func(v string) bool { return os.Getenv(v) != "" }) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), worktreeTimeout)
	defer cancel()
	git := func(wd string, a ...string) (string, error) {
		out, err := worktreeGit(ctx, wd, a...).Output()
		return string(out), err
	}
	list, err := git(dir, "worktree", "list", "--porcelain")
	if err != nil {
		return false
	}
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	// git takes a unique run of last path components before it takes the argument as a path.
	var all, bySuffix []string
	for _, l := range strings.Split(list, "\n") {
		if wt, ok := strings.CutPrefix(l, "worktree "); ok {
			all = append(all, wt)
			if strings.HasSuffix(wt, "/"+strings.TrimSuffix(arg, "/")) {
				bySuffix = append(bySuffix, wt)
			}
		}
	}
	if len(all) == 0 {
		return false
	}
	target := ""
	if len(bySuffix) == 1 {
		target = bySuffix[0]
	} else {
		p := literalDir(dir, arg, home)
		if p == "" {
			return false
		}
		if i := slices.IndexFunc(all, func(wt string) bool { return real(wt) == real(p) }); i >= 0 {
			target = all[i]
		} else {
			// Nothing there and no worktree of that name: nothing to delete. A "./" or "../"
			// path that is not there may mean dir is wrong, so it asks.
			_, err := os.Stat(p)
			return os.IsNotExist(err) && !strings.HasPrefix(arg, "./") && !strings.HasPrefix(arg, "../")
		}
	}
	if _, err := os.Stat(target); err != nil {
		return os.IsNotExist(err)
	}
	config, err := git(target, "config", "--list", "--show-scope", "--name-only", "-z")
	if err != nil {
		return false
	}
	for f := strings.Split(config, "\x00"); len(f) > 1; f = f[2:] {
		if (f[0] == "local" || f[0] == "worktree") && repoProgramRE.MatchString(f[1]) {
			return false
		}
	}
	// A status does not list a change to an assume-unchanged (lower-case tag) or
	// skip-worktree (S) file, and it runs a status inside a submodule (mode 160000).
	files, err := git(target, "ls-files", "-z", "-v", "--stage")
	if err != nil {
		return false
	}
	for _, f := range strings.Split(files, "\x00") {
		if len(f) > 8 && (f[0] == 'S' || f[0] >= 'a' && f[0] <= 'z' || f[2:8] == "160000") {
			return false
		}
	}
	out, err := git(target, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
	return err == nil && out == ""
}
