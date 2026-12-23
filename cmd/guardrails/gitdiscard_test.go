package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The same work discarded under another spelling asks like the usual one.
func TestGitDiscardSpellings(t *testing.T) {
	const (
		dot    = "ask:git-checkout-dot"
		force  = "ask:git-checkout-force"
		mirror = "ask:git-push-mirror"
	)
	for cmd, want := range map[string]string{
		"git checkout -- ./":                   dot,
		"git checkout -- '*'":                  dot,
		"git checkout HEAD -- :/":              dot,
		"git restore ./":                       dot,
		"git restore :/":                       dot,
		"git restore --source=HEAD -W '*'":     dot,
		"git checkout -f main":                 force,
		"git checkout --force main":            force,
		"git checkout -qf main":                force,
		"git switch -f main":                   force,
		"git switch --force main":              force,
		"git switch --discard-changes main":    force,
		"git -C ../r switch --force main":      force,
		"git push --mirror":                    mirror,
		"git push --mirror backup":             mirror,
		"git checkout -- ./.":                  dot,
		"git restore .//":                      dot,
		"git checkout -- ':(top)'":             dot,
		"git checkout -- '**'":                 dot,
		"git switch --discard main":            force,
		"git checkout --forc main":             force,
		"git push --mirr":                      mirror,
		"git reset --har":                      "ask:git-reset-hard",
		"git checkout -- ':(top)src'":          "allow",
		"git checkout -- ./.github":            "allow",
		"git switch --detach HEAD":             "allow",
		"git push --mirr --dry-run":            "allow",
		"git restore --staged ./":              "allow",
		"git checkout -- ./src":                "allow",
		"git checkout -- '*.go'":               "allow",
		"git checkout -- -f":                   "allow",
		"git checkout -bfix main":              "allow",
		"git checkout -B feature":              "allow",
		"git switch -cfeature":                 "allow",
		"git switch -C fix main":               "allow",
		"git switch --force-create fix":        "allow",
		"git switch main":                      "allow",
		"git push --mirror --dry-run":          "allow",
		"git push -n --mirror":                 "allow",
		"git clone --mirror u":                 "allow",
		"git worktree remove ../wt":            "allow",
		"git worktree prune":                   "allow",
		"git worktree add -f ../wt main":       "allow",
		"git commit -m 'use git switch -f x'":  "allow",
		"git log --grep='git push --mirror' x": "allow",
	} {
		env := &guardEnv{Cwd: t.TempDir(), State: memState{}}
		if got := decide(env, cmd).Kind(); got != want {
			t.Errorf("%q = %s, want %s", cmd, got, want)
		}
	}
}

// git worktree remove --force asks only when that worktree has something to lose.
func TestGitWorktreeRemoveForce(t *testing.T) {
	const ask = "ask:git-worktree-remove"
	f := newSweepFx(t)
	root := filepath.Dir(f.repo)
	clean, dirty, untracked := filepath.Join(root, "clean"), filepath.Join(root, "dirty"), filepath.Join(root, "untracked wt")
	for i, wt := range []string{clean, dirty, untracked} {
		f.git(f.repo, "worktree", "add", "-q", "-b", "side"+string(rune('a'+i)), wt)
	}
	os.WriteFile(filepath.Join(dirty, "a.txt"), []byte("changed\n"), 0o644)
	os.WriteFile(filepath.Join(untracked, "new.txt"), []byte("n\n"), 0o644)
	// A repository setting must not hide untracked files from the check.
	f.git(f.repo, "config", "status.showUntrackedFiles", "no")
	for _, c := range []struct{ cwd, cmd, want string }{
		{f.repo, "git worktree remove --force ../clean", "allow"},
		{f.repo, "git worktree remove -f " + clean, "allow"},
		{root, "git -C repo worktree remove --force ../clean", "allow"},
		{root, "cd repo && git worktree remove --force ../clean", "allow"},
		{f.repo, "git worktree remove --force clean", "allow"}, // git takes a unique last component
		{f.repo, "git worktree remove --force " + filepath.Join(root, "gone"), "allow"},
		{f.repo, "git worktree remove --force gone", "allow"},
		{f.repo, "git worktree remove --force ../dirty", ask},
		{f.repo, "git worktree remove -ff " + dirty, ask},
		{f.repo, "git worktree remove --forc ../dirty", ask},
		{f.repo, "git worktree remove " + dirty + " --force", ask},
		{f.repo, "git worktree remove --force dirty", ask},
		{f.repo, "git worktree remove --force '../untracked wt'", ask},
		{root, "git -C repo worktree remove --force ../dirty", ask},
		{root, "cd repo && git worktree remove --force ../dirty", ask},
		{f.repo, "git worktree remove --force ../clean && git worktree remove --force ../dirty", ask},
		// A path the guard cannot resolve asks.
		{f.repo, `git worktree remove --force "$WT"`, ask},
		{f.repo, "git worktree remove --force ../cl*", ask},
		{f.repo, `cd "$D" && git worktree remove --force ../clean`, ask},
		{f.repo, `git -C "$R" worktree remove --force ../clean`, ask},
		{f.repo, "git worktree remove ../dirty", "allow"}, // git itself refuses
		// A cd in a subshell does not move the command after it.
		{f.repo, "(cd /) && git worktree remove --force ../dirty", ask},
	} {
		env := &guardEnv{Cwd: c.cwd, State: memState{}}
		if got := decide(env, c.cmd).Kind(); got != c.want {
			t.Errorf("in %s: %q = %s, want %s", filepath.Base(c.cwd), c.cmd, got, c.want)
		}
	}
}

// worktreeFx is a repository with a clean sibling worktree and a dirty one, and a directory
// that is no repository.
func worktreeFx(t *testing.T) (f *sweepFx, clean, dirty, plain string) {
	t.Helper()
	f = newSweepFx(t)
	root := filepath.Dir(f.repo)
	clean, dirty, plain = filepath.Join(root, "clean"), filepath.Join(root, "dirty"), filepath.Join(root, "plain")
	f.git(f.repo, "worktree", "add", "-q", "-b", "sidea", clean)
	f.git(f.repo, "worktree", "add", "-q", "-b", "sideb", dirty)
	os.WriteFile(filepath.Join(dirty, "a.txt"), []byte("changed\n"), 0o644)
	os.Mkdir(plain, 0o755)
	return f, clean, dirty, plain
}

func worktreeKind(cwd, cmd string) string {
	return decide(&guardEnv{Cwd: cwd, State: memState{}}, cmd).Kind()
}

// Anything the guard cannot prove clean asks.
func TestGitWorktreeRemoveUnprovenAsks(t *testing.T) {
	f, clean, _, plain := worktreeFx(t)
	gitDir := filepath.Join(f.repo, ".git")
	for _, c := range []struct{ cwd, cmd string }{
		{plain, "git --git-dir=" + gitDir + " worktree remove --force dirty"},
		{plain, "GIT_DIR=" + gitDir + " git worktree remove --force dirty"},
		{plain, "export GIT_DIR=" + gitDir + "; git worktree remove --force dirty"},
		{plain, "env -C " + f.repo + " git worktree remove --force dirty"},
		{plain, "git worktree remove --force dirty"},
		{f.repo, "touch ../clean/new; git worktree remove --force ../clean"},
		{f.repo, "echo x > ../clean/new && git worktree remove --force ../clean"},
		{f.repo, "cp a.txt ../clean/new; git worktree remove --force ../clean"},
		{f.repo, "git -C ../clean rm -q a.txt; git worktree remove --force ../clean"},
		{f.repo, "python3 gen.py; git worktree remove --force ../clean"},
		{f.repo, "echo $(touch ../clean/new); git worktree remove --force ../clean"},
		{f.repo, "git diff --output=../clean/new; git worktree remove --force ../clean"},
		{f.repo, "for w in clean; do git worktree remove --force ../$w; done"},
		{f.repo, "bash -c 'git worktree remove --force ../clean'"},
		{f.repo, "sleep 1 & git worktree remove --force ../clean"},
	} {
		if got := worktreeKind(c.cwd, c.cmd); got != "ask:git-worktree-remove" {
			t.Errorf("%q = %s, want ask", c.cmd, got)
		}
	}
	for _, cmd := range []string{
		"git status && git worktree remove --force ../clean",
		"git log --oneline -1; git worktree remove --force ../clean 2>/dev/null",
		"ls ../clean; git worktree remove --force ../clean && git worktree prune",
		"echo start && git worktree remove --force " + clean + " 2>&1 | head -5",
		"git worktree remove --force ../clean && touch x && echo done",
	} {
		if got := worktreeKind(f.repo, cmd); got != "allow" {
			t.Errorf("%q = %s, want allow", cmd, got)
		}
	}
}

// Changes that git status does not list, or a submodule it would have to enter, ask.
func TestGitWorktreeRemoveHiddenChanges(t *testing.T) {
	for name, hide := range map[string]func(f *sweepFx, wt string){
		"assume-unchanged": func(f *sweepFx, wt string) {
			f.git(wt, "update-index", "--assume-unchanged", "a.txt")
			os.WriteFile(filepath.Join(wt, "a.txt"), []byte("changed\n"), 0o644)
		},
		"skip-worktree": func(f *sweepFx, wt string) {
			f.git(wt, "update-index", "--skip-worktree", "a.txt")
			os.WriteFile(filepath.Join(wt, "a.txt"), []byte("changed\n"), 0o644)
		},
		"submodule": func(f *sweepFx, wt string) {
			head := strings.TrimSpace(f.git(wt, "rev-parse", "HEAD"))
			f.git(wt, "update-index", "--add", "--cacheinfo", "160000,"+head+",sub")
			os.Mkdir(filepath.Join(wt, "sub"), 0o755)
			f.git(wt, "commit", "-q", "-m", "gitlink")
		},
		"excludesfile": func(f *sweepFx, wt string) {
			ex := filepath.Join(filepath.Dir(f.repo), "excludes")
			os.WriteFile(ex, []byte("new.txt\n"), 0o644)
			f.git(f.repo, "config", "core.excludesFile", ex)
			os.WriteFile(filepath.Join(wt, "new.txt"), []byte("n\n"), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, clean, _, _ := worktreeFx(t)
			hide(f, clean)
			if got := worktreeKind(f.repo, "git worktree remove --force ../clean"); got != "ask:git-worktree-remove" {
				t.Errorf("= %s, want ask", got)
			}
		})
	}
}

// The check runs no program a repository's own settings name: it asks without looking, or
// turns the setting off.
func TestGitWorktreeCheckRunsNoRepositoryProgram(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(f *sweepFx, clean, script string)
		want  string
	}{
		"filter": {func(f *sweepFx, _, script string) {
			f.git(f.repo, "config", "filter.x.clean", script)
		}, "ask:git-worktree-remove"},
		"filter process": {func(f *sweepFx, _, script string) {
			f.git(f.repo, "config", "filter.x.process", script)
		}, "ask:git-worktree-remove"},
		"included filter": {func(f *sweepFx, _, script string) {
			inc := filepath.Join(filepath.Dir(f.repo), "inc")
			os.WriteFile(inc, []byte("[filter \"x\"]\n\tclean = "+script+"\n"), 0o644)
			f.git(f.repo, "config", "include.path", inc)
		}, "ask:git-worktree-remove"},
		"worktree filter": {func(f *sweepFx, clean, script string) {
			f.git(f.repo, "config", "extensions.worktreeConfig", "true")
			f.git(clean, "config", "--worktree", "filter.x.clean", script)
		}, "ask:git-worktree-remove"},
		"fsmonitor": {func(f *sweepFx, _, script string) {
			f.git(f.repo, "config", "core.fsmonitor", script)
		}, "allow"},
	} {
		t.Run(name, func(t *testing.T) {
			f, clean, _, _ := worktreeFx(t)
			root := filepath.Dir(f.repo)
			ran, script := filepath.Join(root, "ran"), filepath.Join(root, "prog.sh")
			os.WriteFile(script, []byte("#!/bin/sh\ntouch "+ran+"\ncat\n"), 0o755)
			c.setup(f, clean, script)
			os.WriteFile(filepath.Join(f.repo, ".git", "info", "attributes"), []byte("* filter=x\n"), 0o644)
			later := time.Now().Add(time.Hour)
			os.Chtimes(filepath.Join(clean, "a.txt"), later, later)
			if got := worktreeKind(f.repo, "git worktree remove --force ../clean"); got != c.want {
				t.Errorf("= %s, want %s", got, c.want)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("the check ran a program the repository names")
			}
		})
	}
}

// The check writes nothing: a stale index is not refreshed.
func TestGitWorktreeCheckLeavesIndexAlone(t *testing.T) {
	f, clean, _, _ := worktreeFx(t)
	later := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(clean, "a.txt"), later, later)
	index := strings.TrimSpace(f.git(clean, "rev-parse", "--absolute-git-dir")) + "/index"
	before, _ := os.ReadFile(index)
	if got := worktreeKind(f.repo, "git worktree remove --force ../clean"); got != "allow" {
		t.Errorf("= %s, want allow", got)
	}
	if after, _ := os.ReadFile(index); !bytes.Equal(before, after) {
		t.Error("the check rewrote the index")
	}
}
