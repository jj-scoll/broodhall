package main

import (
	"os"
	"path/filepath"
	"testing"
)

// searchScopeEnv is secretEnv with a project in the cwd: a hidden .env, notes, a clean dir.
func searchScopeEnv(t *testing.T, files ...string) *guardEnv {
	t.Helper()
	env := secretEnv(t)
	t.Setenv("RIPGREP_CONFIG_PATH", "")
	for _, p := range files {
		full := filepath.Join(env.Cwd, p)
		os.MkdirAll(filepath.Dir(full), 0o700)
		os.WriteFile(full, []byte("x\n"), 0o600)
	}
	clear(searchWalkMemo)
	return env
}

func byFileWrapped(t *testing.T, env *guardEnv, cmd string) bool {
	t.Helper()
	clear(searchWalkMemo)
	_, ok := secretRewrite(env, cmd, "/bin/guardrails")
	return ok
}

// A search that reads only named files or its stdin cannot open any other file.
func TestSearchOfNamedFilesOrStdinIsNotMasked(t *testing.T) {
	// The .pem is not hidden, so a tree search of the cwd would have to be masked.
	env := searchScopeEnv(t, ".env", "key.pem", "other.md", "sub/a.go", "-dash.md")
	for _, cmd := range []string{
		"rg STRIPE notes.md",
		"rg -n -i STRIPE notes.md other.md",
		"rg -e STRIPE -e PAYPAL notes.md",
		"rg -m 3 -A2 STRIPE notes.md",
		"rg --max-count 3 --context=2 STRIPE notes.md",
		"rg STRIPE *.md",
		"rg -- STRIPE notes.md",
		"git log --oneline | rg STRIPE",
		"git log | rg -i STRIPE | head",
		"git log |& rg STRIPE",
		"echo x | rg STRIPE -",
		"rg STRIPE <<< \"$x\"",
		"rg STRIPE < notes.md",
		"rg STRIPE <<EOF\nabc\nEOF",
		"go test ./... > out.log 2>&1; rg FAIL out.log",
		"go test ./... | tee run.log; grep -rn FAIL run.log",
		"grep -rn STRIPE notes.md",
		"grep -r --include=*.md STRIPE notes.md other.md",
		"cd sub && rg STRIPE a.go",
		"rg src notes.md",
	} {
		if byFileWrapped(t, env, cmd) {
			t.Errorf("%q: masked, but it reads only named files or stdin", cmd)
		}
	}
}

// Anything that can still reach the tree stays masked.
func TestSearchThatReachesTheTreeStaysMasked(t *testing.T) {
	env := searchScopeEnv(t, "key.pem", "sub/a.go", "src/b.go")
	for _, cmd := range []string{
		"rg STRIPE",
		"rg STRIPE .",
		"rg STRIPE sub .",
		"rg STRIPE notes.md .",
		"rg STRIPE </dev/null",
		"git log | rg STRIPE .",
		"git log | grep -r STRIPE",
		"rg STRIPE $DIR",
		"rg STRIPE \"$(pwd)\"",
		"rg STRIPE **/*.go",
		"rg STRIPE missing.md",
		"rg --max-count 3 STRIPE",
		"rg --some-new-flag STRIPE notes.md",
		"rg -e STRIPE",
		"rg src",
		"grep -r src",
		"cd \"$D\" && rg STRIPE notes.md",
		"git log | { rg STRIPE; }",
	} {
		if !byFileWrapped(t, env, cmd) {
			t.Errorf("%q: not masked, but it can reach key.pem", cmd)
		}
	}
}

// Plain rg skips hidden files, so a tree whose only protected files are hidden holds nothing
// it can print. The flags and settings that make rg open hidden files keep the mask.
func TestPlainRgDoesNotReachHiddenFiles(t *testing.T) {
	env := searchScopeEnv(t, ".env", ".cache/x.tfvars", "sub/.env.local", "sub/a.go")
	for _, cmd := range []string{
		"rg STRIPE", "rg -n STRIPE .", "rg -u STRIPE", "rg --no-ignore STRIPE", "rg -g '!*.md' STRIPE", "rg -T js STRIPE",
		"rg -L STRIPE sub",
	} {
		if byFileWrapped(t, env, cmd) {
			t.Errorf("%q: masked, but rg skips every protected file here", cmd)
		}
	}
	for _, cmd := range []string{
		"rg --hidden STRIPE", "rg -. STRIPE", "rg -uu STRIPE", "rg -n -uuu STRIPE", "rg --unrestricted --unrestricted STRIPE",
		"rg -g '*' STRIPE", "rg --glob='.env*' STRIPE", "rg --iglob .ENV STRIPE", "rg -t sh STRIPE", "rg -tall STRIPE",
		"RIPGREP_CONFIG_PATH=rc rg STRIPE", "export RIPGREP_CONFIG_PATH=rc; rg STRIPE", "rg --ignore-file rc STRIPE",
		"rg --some-new-flag STRIPE", "grep -r STRIPE .", "git grep STRIPE",
	} {
		if !byFileWrapped(t, env, cmd) {
			t.Errorf("%q: not masked, but it can open a hidden protected file", cmd)
		}
	}
}

func TestRgConfigAndIgnoreRulesThatOpenHiddenFiles(t *testing.T) {
	env := searchScopeEnv(t, ".env", "sub/a.go")
	rc := filepath.Join(env.Home, "rgrc")
	for _, c := range []struct {
		conf string
		want bool
	}{
		{"--smart-case\n# a comment\n--max-columns=200\n", false},
		{"--smart-case\n--hidden\n", true},
		{"--glob\n!.git/*\n", false},
		{"--glob=*\n", true},
		{"-uu\n", true},
	} {
		os.WriteFile(rc, []byte(c.conf), 0o600)
		t.Setenv("RIPGREP_CONFIG_PATH", rc)
		if got := byFileWrapped(t, env, "rg STRIPE"); got != c.want {
			t.Errorf("RIPGREP_CONFIG_PATH %q: masked=%v, want %v", c.conf, got, c.want)
		}
		if c.want && byFileWrapped(t, env, "rg --no-config STRIPE") {
			t.Errorf("--no-config ignores the config %q", c.conf)
		}
	}
	t.Setenv("RIPGREP_CONFIG_PATH", filepath.Join(env.Home, "gone"))
	if !byFileWrapped(t, env, "rg STRIPE") {
		t.Error("an unreadable rg config must be taken to open hidden files")
	}
	t.Setenv("RIPGREP_CONFIG_PATH", "")

	// A "!" line in an ignore file makes rg open the hidden file it names.
	for name, c := range map[string]struct {
		file, rules string
		want        bool
	}{
		"template only": {".gitignore", ".env*\n!.env.example\n", false},
		"the .env":      {".gitignore", ".env*\n!.env\n", true},
		"rgignore":      {".rgignore", "!.env\n", true},
		"everything":    {".ignore", "*\n!*\n", true},
		"suffix":        {".gitignore", "!*.go\n", false},
	} {
		p := filepath.Join(env.Cwd, c.file)
		os.WriteFile(p, []byte(c.rules), 0o600)
		if got := byFileWrapped(t, env, "rg STRIPE"); got != c.want {
			t.Errorf("%s: masked=%v, want %v", name, got, c.want)
		}
		os.Remove(p)
	}
}

// Patterns read from stdin leave nothing on it to search. (-f is never wrapped by file, so
// this is the classification alone.)
func TestSearchPatternsFromStdinReachTheTree(t *testing.T) {
	env := searchScopeEnv(t)
	g := newSecretGuard(env.Home, "", env.Cwd)
	for _, args := range [][]string{{"-f", "-"}, {"--file=/dev/stdin"}} {
		if g.searchConfined("rg", args, true) {
			t.Errorf("rg %q fed by a pipe: confined", args)
		}
	}
}

// Plain rg's habit of skipping hidden files is relied on only when every word of the call is
// known as written: a word the shell may turn into a hidden file or a flag is not.
func TestUnknownWordsDoNotCountOnRgSkippingHiddenFiles(t *testing.T) {
	env := searchScopeEnv(t, ".env", "notes.md", "sub/a.go")
	for _, cmd := range []string{
		`rg API {.env,notes.md}`,
		`rg API $PWD/.env`,
		`f=.env; rg API "$f"`,
		`rg API $(ls -d .env*)`,
		"rg API `ls -d .env*`",
		`rg API ./**/.e*`,
		`rg API ~+/.env`,
		`rg API \.env`,
		`rg API $'.env'`,
		`rg API .[e]nv`,
		`rg API [.]env`,
		`rg $RGFLAGS API`,
		`h=--hidden; rg $h API`,
		`rg $X notes.md`,
		`rg "$@"`,
		`rg {--hidden,API}`,
		`rg -{u,u} API`,
		`shopt -s dotglob; rg API *`,
		`setopt globdots; rg API *`,
		`GLOBIGNORE=x; rg API *`,
		`for f in .*; do rg API $f; done`,
		`source ./env.sh; rg API`,
		`. ./env.sh && rg API`,
		`eval "$opts"; rg API`,
		`alias rg='rg --hidden'; rg API`,
		`rg(){ command rg --hidden "$@"; }; rg API`,
		`cd "$D"; rg API`,
		`export RIPGREP_CONFIG_PATH=/x/rc; rg API`,
	} {
		if !byFileWrapped(t, env, cmd) && !decide(env, cmd).Ask {
			t.Errorf("%q: neither masked nor asked, but it may read .env", cmd)
		}
	}
	for _, cmd := range []string{
		`rg API`,
		`rg -n 'foo.bar|baz$' .`,
		`rg "two words" sub`,
		`rg API *`,
		`rg API sub/*`,
		`rg API **/*.md`,
		`rg API ./*.md`,
		`rg API; echo "$?"`,
		`x=1; rg API | head -n "$x"`,
		`set -euo pipefail; rg API`,
		`cd sub && rg API`,
		`git log | rg -e "$pattern"`,
		`git log | rg -n STRIPE`,
	} {
		if byFileWrapped(t, env, cmd) {
			t.Errorf("%q: masked, but plain rg does not open .env", cmd)
		}
	}
}
