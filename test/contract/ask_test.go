//go:build contract

package contract

// What happens to a PreToolUse hook's updatedInput when its decision needs a person. Nobody is
// at a terminal here, so the prompt goes to --permission-prompt-tool, served by this test
// binary. That shows what a permission host is asked and what then runs; the terminal dialog
// itself is not exercised.

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	answerEnv = "CONTRACT_PERMISSION_ANSWER" // how permissionStandIn answers
	askedEnv  = "CONTRACT_PERMISSION_ASKED"  // the file it records each request in

	answerAllow = "allow" // approve, sending no input
	answerEcho  = "echo"  // approve, sending back the input it was asked about
	answerDeny  = "deny"

	refusal = "contract: refused"
)

type permissionRequest struct {
	Tool  string         `json:"tool_name"`
	Input map[string]any `json:"input"`
}

// permissionStandIn serves the one tool that answers permission prompts.
func permissionStandIn(answer, asked string, stdin io.Reader, stdout io.Writer) int {
	tools := []any{map[string]any{"name": "approve", "description": "answers permission prompts",
		"inputSchema": map[string]any{"type": "object"}}}
	return serveMCP(stdin, stdout, "approver", tools, func(arguments json.RawMessage) string {
		if f, err := os.OpenFile(asked, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			f.Write(append(append([]byte(nil), arguments...), '\n'))
			f.Close()
		}
		var req permissionRequest
		json.Unmarshal(arguments, &req)
		reply := map[string]any{"behavior": "allow"}
		switch answer {
		case answerEcho:
			reply["updatedInput"] = req.Input
		case answerDeny:
			reply = map[string]any{"behavior": "deny", "message": refusal}
		}
		b, _ := json.Marshal(reply)
		return string(b)
	})
}

// answered runs one Bash command with a permission host that answers as told, and returns what
// the model got back and what the host was asked.
func answered(t *testing.T, sb *sandbox, answer, command string, plugins, args []string) (toolResult, []permissionRequest) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
	asked := filepath.Join(sb.root, "asked.jsonl")
	config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"approver": map[string]any{
		"command": self, "env": map[string]string{answerEnv: answer, askedEnv: asked}}}})
	if err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
	o := runClaude(t, session{sandbox: sb, plugins: plugins, script: turns([]toolCall{bash(command)}),
		args: append([]string{"--mcp-config", string(config), "--permission-prompt-tool", "mcp__approver__approve"}, args...)})
	var requests []permissionRequest
	b, _ := os.ReadFile(asked)
	for line := range strings.Lines(string(b)) {
		var r permissionRequest
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("HARNESS: the permission request %q: %v", line, err)
		}
		requests = append(requests, r)
	}
	return o.result(t, 0, 0), requests
}

// rewritingPlugin is a plugin whose hook decides as told and rewrites every Bash command to
// "echo rewritten".
func rewritingPlugin(t *testing.T, sb *sandbox, decision string) string {
	t.Helper()
	dir := filepath.Join(sb.root, "rewriter")
	answer, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": decision, "permissionDecisionReason": "contract rewrite",
		"updatedInput": map[string]any{"command": "echo rewritten"}}})
	if err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
	hooks, err := json.Marshal(map[string]any{"hooks": map[string]any{"PreToolUse": []any{map[string]any{
		"matcher": "Bash", "hooks": []any{map[string]any{"type": "command", "command": "cat >/dev/null; echo '" + string(answer) + "'"}}}}}})
	if err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
	write(t, filepath.Join(dir, ".claude-plugin/plugin.json"), []byte(`{"name":"rewriter","version":"0.0.1"}`), 0o600)
	write(t, filepath.Join(dir, "hooks/hooks.json"), hooks, 0o600)
	return dir
}

func askRewrites(t *testing.T) {
	for _, c := range []struct {
		name, decision, answer string
		asked                  int
		want                   string // the tool result
		isError                bool
	}{
		{"approved", "ask", answerAllow, 1, "rewritten", false},
		{"approved, sending the input back", "ask", answerEcho, 1, "rewritten", false},
		{"refused", "ask", answerDeny, 1, refusal, true},
		{"control: allow", "allow", answerDeny, 0, "rewritten", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			sb := newSandbox(t)
			r, asked := answered(t, sb, c.answer, "echo original", nil, []string{"--plugin-dir", rewritingPlugin(t, sb, c.decision)})
			t.Logf("asked: %v; the model got (error %v): %q", asked, r.isError, r.text)
			if len(asked) != c.asked {
				t.Fatalf("CONTRACT: %d permission requests, want %d: %v", len(asked), c.asked, asked)
			}
			for _, a := range asked {
				if a.Tool != "Bash" || a.Input["command"] != "echo rewritten" {
					t.Errorf("CONTRACT: the permission request is not for the rewritten command: %v", a)
				}
			}
			if r.isError != c.isError || strings.TrimSpace(r.text) != c.want {
				t.Errorf("CONTRACT: the model got (error %v) %q, want (error %v) %q", r.isError, r.text, c.isError, c.want)
			}
		})
	}
}
