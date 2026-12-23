package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hookIn sends one raw hook input through pre-tool-use, with cwd holding a .env file.
func hookIn(t *testing.T, extra map[string]any, cmd string) (int, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	os.WriteFile(filepath.Join(dir, ".env"), []byte("API_KEY=example\n"), 0o600)
	m := map[string]any{"hook_event_name": "PreToolUse", "session_id": "s", "tool_use_id": "u", "cwd": dir, "tool_name": "Bash", "tool_input": map[string]any{"command": cmd, "timeout": 9}}
	for k, v := range extra {
		m[k] = v
	}
	in, _ := json.Marshal(m)
	var out, errb bytes.Buffer
	code := preToolUseRun(in, "guardrails", func([]byte) ([]byte, []byte, int) { return nil, nil, 0 }, &out, &errb)
	return code, out.String()
}

// An ask keeps the mask: approving it must not print what would otherwise be masked.
func TestAskKeepsMask(t *testing.T) {
	heads := []string{
		"claude plugin install foo@bar",
		"python3 <<'EOF'\np='.claude/settings.json'\nopen(p,'w')\nEOF",
		"echo '{}' > .claude/settings.json",
		"rm -rf ~/.claude/plugins/data/guardrails-x",
		"echo x > ~/.claude/dev-mods/s/a",
		"git reset --hard",
	}
	for _, h := range heads {
		for _, tail := range []string{"cat .env", "psql -c 'select email from users'"} {
			cmd := h + "\n" + tail
			t.Run(cmd, func(t *testing.T) {
				_, out := hookIn(t, nil, cmd)
				for _, want := range []string{`"permissionDecision":"ask"`, `"updatedInput"`, "guardrails redact", `"timeout":9`} {
					if !strings.Contains(out, want) {
						t.Errorf("missing %s: %s", want, out)
					}
				}
			})
		}
	}
	if _, out := hookIn(t, nil, "git reset --hard"); strings.Contains(out, "updatedInput") {
		t.Errorf("an ask with nothing to mask rewrites: %s", out)
	}
}

func TestOddEventFieldStillGuarded(t *testing.T) {
	for _, ev := range []any{5, map[string]any{}, []any{"x"}, true, nil} {
		if code, _ := hookIn(t, map[string]any{"hook_event_name": ev}, "git push --force"); code != 2 {
			t.Errorf("hook_event_name=%v: exit %d, want 2", ev, code)
		}
	}
}
