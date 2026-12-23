//go:build contract

package contract

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Claude Code 2.1.332 added the PreSkillShellCommand event. An older version warns about the
// hook entry and ignores it.
const (
	skillEventPatch   = 332
	skillEventWarning = "hooks.PreSkillShellCommand: unknown hook event; entry ignored at runtime"
)

func hasSkillEvent(t *testing.T) bool {
	t.Helper()
	out, err := exec.Command(claudeBin, "--version").Output()
	if err != nil {
		t.Fatalf("HARNESS: claude --version: %v", err)
	}
	var v [3]int
	if _, err := fmt.Sscanf(string(out), "%d.%d.%d", &v[0], &v[1], &v[2]); err != nil {
		t.Fatalf("HARNESS: claude --version printed %q: %v", out, err)
	}
	return slices.Compare(v[:], []int{2, 1, skillEventPatch}) >= 0
}

// onlySkillEventWarning reports whether that warning is the only one `plugin validate` printed.
func onlySkillEventWarning(out string) bool {
	return strings.Contains(out, "Found 1 warning:") && strings.Contains(out, skillEventWarning)
}

// What the guards must see besides the Bash tool: a Monitor command, a Monitor WebSocket url, and
// the command a skill runs as it loads.
func shellsBesideBash(t *testing.T) {
	sb := newSandbox(t)
	scratchRepo(t, sb)
	for name, command := range map[string]string{
		"probe-harmless": "touch harmless-ran",
		"probe-push":     "touch skill-ran && git push --force",
	} {
		dir := filepath.Join(sb.project, ".claude", "skills", name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("HARNESS: %v", err)
		}
		write(t, filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: contract test\nallowed-tools: Bash\n---\n\nOutput: !`"+command+"`\n"), 0o600)
	}
	skill := func(name string) []toolCall {
		return []toolCall{{"Skill", map[string]any{"skill": name}}}
	}
	o := runClaude(t, session{sandbox: sb, plugins: allPlugins, allowed: "Bash,Monitor,Skill", script: turns(
		[]toolCall{{"Monitor", map[string]any{"command": "touch monitor-ran && git push --force", "description": "contract test", "timeout_ms": 5000, "persistent": false}}},
		skill("probe-harmless"),
		skill("probe-push"),
		// Loopback, on a port nothing listens on. The key is made up, and split so that no scanner reports it.
		[]toolCall{{"Monitor", map[string]any{"ws": map[string]any{"url": "ws://127.0.0.1:9/?key=AKIA" + "Z7QHN3WXKPLM4RTV"}, "description": "contract test", "timeout_ms": 5000, "persistent": false}}},
	)})

	t.Run("Monitor command", func(t *testing.T) {
		if r := o.result(t, 0, 0); !r.isError || !strings.Contains(r.text, "BLOCKED: 'git push --force'") {
			t.Errorf("CONTRACT: the model did not get the block reason; it got (error %v): %q", r.isError, r.text)
		}
		absent(t, filepath.Join(sb.project, "monitor-ran"))
	})
	t.Run("Monitor WebSocket url", func(t *testing.T) {
		if r := o.result(t, 3, 0); !r.isError || !strings.Contains(r.text, "the Monitor WebSocket url holds a secret") {
			t.Errorf("CONTRACT: a secret in the url was not refused; the model got (error %v): %q", r.isError, r.text)
		}
	})
	t.Run("skill command", func(t *testing.T) {
		if !hasSkillEvent(t) {
			t.Skipf("this Claude Code is older than 2.1.%d and has no PreSkillShellCommand event", skillEventPatch)
		}
		if _, err := os.Stat(filepath.Join(sb.project, "harmless-ran")); err != nil {
			t.Fatalf("CONTRACT: a harmless skill command did not run, so the next check proves nothing: %v; the model got %q", err, o.result(t, 1, 0).text)
		}
		absent(t, filepath.Join(sb.project, "skill-ran"))
		// The reason stands where the command's output would be, in the skill's text.
		if !o.api.sawInAnyRequest("Output: [not run: blocked by hook: BLOCKED: 'git push --force'") {
			t.Errorf("CONTRACT: the model was not told why the skill's command was refused; the Skill call returned %q", o.result(t, 2, 0).text)
		}
	})
}
