package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jj-scoll/broodhall/cmd/guardrails/secretfiles"
)

// Agent config files hold MCP server tokens in env and headers (threat T06).
func TestAgentConfigFilesAreProtected(t *testing.T) {
	env := secretEnv(t)
	clear(searchWalkMemo)
	writeMCP(t, filepath.Join(env.Cwd, ".mcp.json"), heldMCP)
	writeMCP(t, filepath.Join(env.Cwd, "sub", ".mcp.json"), heldMCP)
	for cmd, want := range map[string]string{
		"cat ~/.claude.json":                 "wrap",
		"jq . ~/.claude.json":                "wrap",
		"cat $HOME/.claude/.claude.json":     "wrap",
		"cat .mcp.json":                      "wrap",
		"jq . sub/.mcp.json":                 "wrap",
		"jq .mcpServers .mcp.json":           "ask",
		"cp ~/.claude.json /tmp/c":           "ask",
		"git diff .mcp.json":                 "ask",
		"git show HEAD:.env":                 "ask",
		"git -C . show v1:.mcp.json":         "ask",
		"git cat-file -p main:.env":          "ask",
		"git show HEAD:sub/.env":             "ask",
		"git show HEAD:README.md":            "quiet",
		"git show HEAD:.env.example":         "quiet",
		"git show -s --format='%h: %s' HEAD": "quiet",
		"git add .mcp.json":                  "quiet",
		"git status --short .mcp.json":       "quiet",
		"git rm --cached .mcp.json":          "quiet",
		"git add .mcp.json .env":             "ask",
		"git status -vv .mcp.json":           "ask",
		"git add -p .mcp.json":               "ask",
		"cat ~/.claude.json.bak":             "quiet",
		"cat ~/.claude/settings.json":        "quiet",
		"ls -l .mcp.json ~/.claude.json":     "quiet",
		"claude mcp list":                    "quiet",
		"cat mcp.json":                       "quiet",
	} {
		s := newSecretGuard(env.Home, "", env.Cwd).scan(cmd)
		got := "quiet"
		switch {
		case s.ask != "":
			got = "ask"
		case len(s.wrap) > 0:
			got = "wrap"
		}
		if got != want {
			t.Errorf("%q = %s, want %s", cmd, got, want)
		}
	}
	for _, p := range []string{filepath.Join(env.Home, ".claude.json"), filepath.Join(env.Home, ".claude-work", ".claude.json"), filepath.Join(env.Cwd, ".mcp.json")} {
		if !secretfiles.Match(p, env.Home) {
			t.Errorf("secretfiles.Match(%s) = false", p)
		}
		if d, _ := secretFileToolDecision("Read", map[string]any{"file_path": p}, env.Cwd, env.Home, ""); d.Exit != 2 || !strings.Contains(d.Msg, "cat "+p) {
			t.Errorf("Read %s: exit %d %q, want the read-it-in-Bash redirect", p, d.Exit, d.Msg)
		}
	}
	if p := filepath.Join(env.Cwd, ".claude.json"); secretfiles.Match(p, env.Home) {
		t.Errorf("secretfiles.Match(%s) = true; only the config directories' file counts", p)
	}
}

// The mask must leave what is needed to repair a server entry and hide its credentials.
func TestMaskedMCPConfigStaysRepairable(t *testing.T) {
	ghp := "ghp_" + strings.Repeat("aB3dE5fG7h", 4)[:36]
	opaque := strings.Repeat("zQ9xK2mW7p", 3)
	in := `{
  "mcpServers": {
    "gh": {
      "command": "npxx",
      "args": ["-y", "@modelcontextprotocol/server-github", "--port", "8080"],
      "env": {"GITHUB_PERSONAL_ACCESS_TOKEN": "` + ghp + `", "API_KEY": "` + opaque + `"},
      "headers": {"Authorization": "Bearer ` + ghp + `"}
    }
  }
}
`
	var x redactor
	out := x.maskSecrets(in)
	for _, keep := range []string{`"command": "npxx"`, `"@modelcontextprotocol/server-github"`, `"8080"`, `"GITHUB_PERSONAL_ACCESS_TOKEN"`} {
		if !strings.Contains(out, keep) {
			t.Errorf("mask hid %s:\n%s", keep, out)
		}
	}
	for _, secret := range []string{ghp, opaque} {
		if bytes.Contains([]byte(out), []byte(secret)) {
			t.Errorf("mask left a credential:\n%s", out)
		}
	}
}

const (
	// heldMCP has a credential written out; namedMCP only names where one comes from.
	heldMCP  = `{"mcpServers":{"a":{"command":"npx","headers":{"Authorization":"Bearer q7Lm2Xc9Vb4Nn8Kp"}}}}`
	namedMCP = `{"mcpServers":{"a":{"command":"sh","args":["${CLAUDE_PLUGIN_ROOT}/run.sh","--token","${T}"],
		"env":{"API_KEY":"${API_KEY}","NODE_ENV":"production"},"headers":{"Authorization":"Bearer ${TOKEN}"}}}}`
)

func writeMCP(t *testing.T, p, body string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o700)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A project's committed .mcp.json is a protected file only when a credential is written in it.
func TestMCPConfigCountsOnlyWithALiteralCredential(t *testing.T) {
	kind := func(env *guardEnv, cmd string) string {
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
	named := []string{"claude --mcp-config .mcp.json -p hi", "find . -name .mcp.json", "find . -iname .mcp.json -print"}
	ordinary := append([]string{"grep -rn foo .", "rg -t go func", "rg -g '*.go' func", "rg --hidden -g '!.git' foo",
		"cat .mcp.json", "git diff", "git diff .mcp.json", "git log -p -- .mcp.json", "cp .mcp.json.example .mcp.json"}, named...)

	env := searchScopeEnv(t)
	p := filepath.Join(env.Cwd, ".mcp.json")
	writeMCP(t, p, namedMCP)
	for _, cmd := range ordinary {
		if got := kind(env, cmd); got != "quiet" {
			t.Errorf("harmless .mcp.json: %q = %s, want quiet", cmd, got)
		}
	}
	for _, tool := range []string{"Read", "Edit", "Write"} {
		if _, hit := secretFileToolDecision(tool, map[string]any{"file_path": p}, env.Cwd, env.Home, ""); hit {
			t.Errorf("harmless .mcp.json: %s stopped", tool)
		}
	}
	for name, body := range map[string]string{
		"bearer header": heldMCP,
		"env key":       `{"mcpServers":{"a":{"env":{"SLACK_BOT":"k3J9sLq0Pz"}}}}`,
		"token flag":    `{"mcpServers":{"a":{"args":["--token","k3J9sLq0Pz"]}}}`,
		"inline flag":   `{"mcpServers":{"a":{"args":["--api-key=k3J9sLq0Pz"]}}}`,
		"header flag":   `{"mcpServers":{"a":{"args":["--header","Cookie: s=k3J9sLq0Pz"]}}}`,
		"url password":  `{"mcpServers":{"a":{"url":"https://u:k3J9sLq0Pz@example.com/x"}}}`,
		"not json":      "// c\n{\"apiKey\": \"k3J9sLq0Pz\"}\n",
	} {
		writeMCP(t, p, body)
		for _, cmd := range []string{"cat .mcp.json", "grep -rn foo .", "rg --hidden foo"} {
			if got := kind(env, cmd); got != "mask" {
				t.Errorf("%s: %q = %s, want mask", name, cmd, got)
			}
		}
		for _, cmd := range named {
			if got := kind(env, cmd); got != "quiet" {
				t.Errorf("%s: %q = %s, want quiet", name, cmd, got)
			}
		}
	}
	if got := kind(env, `cd "$D" && cat .mcp.json`); got != "mask" {
		t.Errorf("unknown cd = %s, want mask", got)
	}
}
