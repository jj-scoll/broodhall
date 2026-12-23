package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func scanKind(env *guardEnv, cmd string) string {
	clear(searchWalkMemo)
	s := newSecretGuard(env.Home, "", env.Cwd).scan(cmd)
	switch {
	case s.ask != "":
		return "ask"
	case len(s.wrap)+len(s.byFile) > 0:
		return "mask"
	}
	return "quiet"
}

// A .mcp.json passes unmasked only when it parses and every value is known to be harmless.
func TestMCPConfigIsHeldUnlessEveryValueIsHarmless(t *testing.T) {
	env := searchScopeEnv(t)
	p := filepath.Join(env.Cwd, ".mcp.json")
	const v = "zq9Kd83hLmQ2pXv7TnR4"
	server := func(body string) string { return `{"mcpServers":{"a":{` + body + `}}}` }
	for name, body := range map[string]string{
		"query api_key":     server(`"url":"https://h.example/sse?api_key=` + v + `"`),
		"query token":       server(`"url":"https://h.example/sse?token=` + v + `"`),
		"query key":         server(`"url":"https://h.example/sse?key=abc"`),
		"url path token":    server(`"url":"https://h.example/s/` + v + `/sse"`),
		"url userinfo":      server(`"url":"https://` + v + `@h.example/sse"`),
		"env arg":           server(`"args":["run","-e","GITHUB_TOKEN=hunter2","img"]`),
		"command string":    server(`"args":["-c","API_KEY=hunter2 srv"]`),
		"access key flag":   server(`"args":["--access-key","hunter2"]`),
		"key flag":          server(`"args":["--key","hunter2"]`),
		"APIKEY":            server(`"env":{"APIKEY":"hunter2"}`),
		"DB_PWD":            server(`"env":{"DB_PWD":"hunter2"}`),
		"odd env name":      server(`"env":{"THING":"` + v + `"}`),
		"odd header":        server(`"headers":{"x-thing":"` + v + `"}`),
		"positional":        server(`"args":["srv","` + v + `"]`),
		"short flag":        server(`"args":["-t","` + v + `"]`),
		"ref with literal":  server(`"env":{"A":"${A:-` + v + `}"}`),
		"uuid":              server(`"env":{"A":"3f2a9c1e-4b7d-4e2a-9c1e-3f2a9c1e4b7d"}`),
		"token as a key":    server(`"env":{"AKIA` + "ABCDEFGHIJKLMNOP" + `":""}`),
		"shape in args":     server(`"args":["AKIA` + "ABCDEFGHIJKLMNOP" + `"]`),
		"comments":          "// c\n" + server(`"headers":{"Authorization":"Bearer hunter2"}`),
		"comments, no keys": "// c\n{\"mcpServers\":{}}",
	} {
		writeMCP(t, p, body)
		if got := scanKind(env, "cat .mcp.json"); got != "mask" {
			t.Errorf("%s: cat = %s, want mask", name, got)
		}
	}
	for name, body := range map[string]string{
		"plugin":   namedMCP,
		"npx":      server(`"command":"npx","args":["-y","@modelcontextprotocol/server-filesystem","/home/u/projects"]`),
		"docker":   server(`"command":"docker","args":["run","-i","--rm","-e","GITHUB_TOKEN","ghcr.io/github/github-mcp-server"]`),
		"refs":     server(`"args":["-e","GITHUB_TOKEN=${GITHUB_TOKEN}","--header","Authorization:${AUTH}"],"headers":{"Authorization":"Bearer ${T}","Content-Type":"application/json"}`),
		"url":      server(`"type":"sse","url":"https://mcp.example.com/sse"`),
		"env":      server(`"command":"uvx","args":["mcp-server-fetch==1.2.3","--port=8080"],"env":{"AWS_REGION":"ap-southeast-2","AWS_PROFILE":"dev","LOG_LEVEL":"info","N":"4096","D":""}`),
		"no value": `{"mcpServers":{},"a":[1,true,null]}`,
	} {
		writeMCP(t, p, body)
		if got := scanKind(env, "cat .mcp.json"); got != "quiet" {
			t.Errorf("%s: cat = %s, want quiet", name, got)
		}
	}
}

// When a command's output says which .mcp.json is read, the guard cannot tell: it counts.
func TestMCPConfigNamedForAnotherCommandCounts(t *testing.T) {
	env := searchScopeEnv(t)
	writeMCP(t, filepath.Join(env.Cwd, "sub", ".mcp.json"), heldMCP)
	for _, cmd := range []string{
		"find . -name .mcp.json | xargs cat",
		"find . -name .mcp.json -print0 | xargs -0 cat",
		"cat $(find . -name .mcp.json)",
		`for f in $(find . -name .mcp.json); do cat "$f"; done`,
		`while read f; do cat "$f"; done < <(find . -name .mcp.json)`,
		`find . -name .mcp.json | while read f; do cat "$f"; done`,
		"{ find . -name .mcp.json; } | xargs cat",
		"find . -name .mcp.json > list; xargs cat < list",
		"find . -name .mcp.json | head -1 | xargs cat",
	} {
		if got := scanKind(env, cmd); got == "quiet" {
			t.Errorf("%q = quiet, want ask or mask", cmd)
		}
	}
	for _, cmd := range []string{"find . -name .mcp.json", "find . -name .mcp.json 2>/dev/null",
		"find . -name .mcp.json | wc -l", "find . -name .mcp.json | sort | head -5", "claude --mcp-config .mcp.json -p hi"} {
		if got := scanKind(env, cmd); got != "quiet" {
			t.Errorf("%q = %s, want quiet", cmd, got)
		}
	}
}

// An unknown cd or input file leaves open what is read.
func TestUnknownPlaceOrInputIsNotTrusted(t *testing.T) {
	env := searchScopeEnv(t)
	writeMCP(t, filepath.Join(env.Cwd, ".mcp.json"), namedMCP)
	if got := scanKind(env, `cd "$D" && cat .mcp.json`); got != "mask" {
		t.Errorf("unknown cd = %s, want mask", got)
	}
	os.Remove(filepath.Join(env.Cwd, ".mcp.json"))
	os.WriteFile(filepath.Join(env.Cwd, ".env"), []byte("A=b\n"), 0o600)
	for cmd, want := range map[string]string{
		`rg API < notes.md`:       "quiet",
		`rg API < "$f"`:           "mask",
		`rg -e "$f"`:              "quiet",
		`rg -- -e "$f"`:           "mask",
		`export $(cat v); rg API`: "mask",
		`export A="$B"; rg API`:   "quiet",
	} {
		if got := scanKind(env, cmd); got != want {
			t.Errorf("%q = %s, want %s", cmd, got, want)
		}
	}
}

// The look into a worktree turns off what a repository could use to run a program.
func TestWorktreeGitTurnsProgramsOff(t *testing.T) {
	c := worktreeGit(context.Background(), ".", "status")
	for _, a := range []string{"core.fsmonitor=false", "core.hooksPath=/dev/null"} {
		if !slices.Contains(c.Args, a) {
			t.Errorf("missing -c %s", a)
		}
	}
	for _, e := range []string{"GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0"} {
		if !slices.Contains(c.Env, e) {
			t.Errorf("missing %s", e)
		}
	}
}

func TestGitWorktreeProofRefusals(t *testing.T) {
	const remove = "git worktree remove --force ../clean"
	f, _, _, _ := worktreeFx(t)
	for _, cmd := range []string{
		"git -c core.pager=x log -1; " + remove,
		"git --git-dir=.git status; " + remove,
		"cat < <(touch ../clean/new); " + remove,
		"cat <<E\n$(touch ../clean/new)\nE\n" + remove,
		`cat <<< "$(touch ../clean/new)"; ` + remove,
		`cat < "$(touch ../clean/new; echo a.txt)" && ` + remove,
	} {
		if got := worktreeKind(f.repo, cmd); got != "ask:git-worktree-remove" {
			t.Errorf("%q = %s, want ask", cmd, got)
		}
	}
	if got := worktreeKind(f.repo, "cat <<E\n$HOME\nE\n"+remove); got != "allow" {
		t.Errorf("plain heredoc = %s, want allow", got)
	}
	for v, val := range map[string]string{"GIT_NAMESPACE": "n", "GIT_CONFIG_PARAMETERS": "'a.b=c'"} {
		t.Run(v, func(t *testing.T) {
			t.Setenv(v, val)
			if got := worktreeKind(f.repo, remove); got != "ask:git-worktree-remove" {
				t.Errorf("= %s, want ask", got)
			}
		})
	}
}

// A git that fails, says nothing or stalls proves nothing.
func TestGitWorktreeCheckNeedsAnAnswerInTime(t *testing.T) {
	if worktreeTimeout != 2*time.Second {
		t.Errorf("worktreeTimeout = %s", worktreeTimeout)
	}
	old := worktreeTimeout
	t.Cleanup(func() { worktreeTimeout = old })
	dir := t.TempDir()
	wt := filepath.Join(dir, "wt")
	os.Mkdir(wt, 0o700)
	list := `case "$*" in *"worktree list"*) echo "worktree ` + wt + `";; esac`
	for name, c := range map[string]struct {
		script, arg string
		want        bool
	}{
		"answers":       {list, "wt", true},
		"list fails":    {list + "\ncase \"$*\" in *\"worktree list\"*) exit 1;; esac", "wt", false},
		"list is empty": {":", "gone", false},
		"stalls":        {"exec sleep 30", "wt", false},
	} {
		t.Run(name, func(t *testing.T) {
			worktreeTimeout = old
			if name == "stalls" {
				worktreeTimeout = 200 * time.Millisecond
			}
			bin := t.TempDir()
			os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+c.script+"\n"), 0o755)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			start := time.Now()
			if got := worktreeClean(dir, c.arg, dir); got != c.want {
				t.Errorf("= %v, want %v", got, c.want)
			}
			if d := time.Since(start); d > 15*time.Second {
				t.Errorf("took %s", d)
			}
		})
	}
}

// Image uploads and local tools are not text that leaves the machine.
func TestEgressSkipsImagesAndLocalTools(t *testing.T) {
	saved := egressOwn
	egressOwn = func() ([]string, string) { return nil, "corp.example" }
	defer func() { egressOwn = saved }()
	dir := t.TempDir()
	var images []any
	for name, magic := range map[string]string{"a.png": "\x89PNG\r\n\x1a\n", "b.jpg": "\xff\xd8\xff\xe0", "c.gif": "GIF89a", "d.webp": "RIFF\x00\x00\x00\x00WEBP"} {
		p := filepath.Join(dir, name)
		os.WriteFile(p, append([]byte(magic), make([]byte, egressMaxFile+1)...), 0o600)
		images = append(images, map[string]any{"path": p})
	}
	big := filepath.Join(dir, "big.log")
	os.WriteFile(big, []byte(strings.Repeat("x\n", egressMaxFile/2+1)), 0o600)
	d, _ := egressToolDecision("mcp__claude-artifacts__publish_files", map[string]any{"files": images}, dir)
	if d.Kind() != "allow" {
		t.Errorf("images = %s, want allow", d.Kind())
	}
	if d, ok := egressToolDecision("mcp__plugin_memory_memory__smart_outline", map[string]any{"file_path": big}, dir); ok {
		t.Errorf("a local tool = %s, want the rule not to apply", d.Kind())
	}
}

// A file over the size limit asks even when the call's budget would hold it.
func TestEgressFileOverTheSizeLimitAsks(t *testing.T) {
	old := egressMaxTotal
	egressMaxTotal = 4 * egressMaxFile
	defer func() { egressMaxTotal = old }()
	p := filepath.Join(t.TempDir(), "big.log")
	os.WriteFile(p, make([]byte, egressMaxFile+1), 0o600)
	d, _ := egressToolDecision("mcp__x__publish_files", map[string]any{"file_path": p}, filepath.Dir(p))
	if d.Kind() != "ask:egress:unscanned" || !strings.Contains(d.Msg, "too large") {
		t.Errorf("= %s %s", d.Kind(), d.Msg)
	}
}
