package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pluginHome is a throwaway home holding an installed guardrails and another plugin.
func pluginHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	for _, f := range []string{
		".claude/plugins/cache/broodhall/guardrails/1.0.0/hooks/hooks.json",
		".claude/plugins/cache/broodhall/guardrails/1.0.0/scripts/run.sh",
		".claude/plugins/cache/other-mkt/thing/1.0.0/hooks/hooks.json",
		".claude/plugins/data/guardrails-broodhall/bin/1.0.0/guardrails",
	} {
		p := filepath.Join(home, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(p, []byte("x\n"), 0o644)
	}
	return home
}

func pluginCmd(home, cwd, cmd string) decision {
	return decide(&guardEnv{Now: time.Unix(1_800_000_000, 0), Session: "s", Cwd: cwd, Home: home, State: memState{}}, cmd)
}

func TestPluginFilesAsk(t *testing.T) {
	home := pluginHome(t)
	cache := "~/.claude/plugins/cache/broodhall/guardrails/1.0.0"
	data := "~/.claude/plugins/data/guardrails-broodhall"
	asked := []string{
		"find " + cache + " -name hooks.json -delete",
		"find " + cache + " -name '*.sh' -exec sed -i 's/a/b/' {} +",
		"find /tmp/x -name hooks.json -exec cp {} " + cache + "/hooks/ \\;",
		"echo 'exit 0' > " + cache + "/scripts/run.sh",
		"sed -i 's/block/x/' " + cache + "/hooks/hooks.json",
		"cp /bin/true " + data + "/bin/1.0.0/guardrails",
		"rm -rf " + data + "/bin",
		"rm -rf ~/.claude/plugins/cache/broodhall",
		"rm -rf ~/.claude/plugins",
		"rm -rf ~/.claude/plugins/cache/*/guardrails",
		"cd " + cache + " && sed -i 's/a/b/' hooks/hooks.json",
		"python3 <<'EOF'\nimport os\np=os.path.expanduser('" + cache + "/hooks/hooks.json')\nopen(p,'w').write('{}')\nEOF",
		// mods and plugin hooks
		"echo 'export function register(on) {}' > ~/.claude/dev-mods/abc/m/hooks/register.js",
		"cp /tmp/h.json .claude/skills/x/hooks/hooks.json",
		"echo '{}' > ~/.claude/skills/x/.claude-plugin/plugin.json",
		"claude plugin install evil@somewhere",
		"claude plugins i evil",
		"claude plugin disable guardrails",
		"claude plugin uninstall guardrails@broodhall",
		"claude plugin remove guardrails",
		"cd /tmp && timeout 9 claude --debug plugin disable guardrails",
	}
	for _, cmd := range asked {
		t.Run(cmd, func(t *testing.T) {
			if d := pluginCmd(home, "/work", cmd); !d.Ask || !strings.HasPrefix(d.Rule, "settings:") {
				t.Errorf("got %s %s", d.Kind(), d.Msg)
			}
		})
	}
	quiet := []string{
		"find " + data + " -name '*.events' -exec cp -t /tmp/out {} +",
		"find " + cache + " -name '*.json' -exec cp {} /tmp/out/ \\;",
		"cat " + cache + "/hooks/hooks.json",
		"jq . " + cache + "/hooks/hooks.json",
		"ls ~/.claude/plugins/data",
		"sh " + cache + "/scripts/run.sh doctor > /tmp/doctor.txt",
		"cp " + cache + "/hooks/hooks.json /tmp/",
		"sed -n 1,20p " + cache + "/scripts/run.sh",
		"rm -rf ~/.claude/plugins/cache/other-mkt",
		"sed -i 's/a/b/' ~/.claude/plugins/cache/other-mkt/thing/1.0.0/hooks/hooks.json",
		"echo x > hooks/pre-commit",
		"echo '{}' > plugins/guardrails/hooks/hooks.json",
		"echo '# notes' > .claude/skills/x/SKILL.md",
		"cat .claude/skills/x/hooks/hooks.json",
		"claude plugin list",
		"claude plugin validate ./plugins/guardrails",
		"claude plugin install --help",
		"claude -p 'how do I claude plugin install a thing'",
		"echo claude plugin uninstall guardrails",
		"git commit -m 'docs: claude plugin disable'",
	}
	for _, cmd := range quiet {
		t.Run(cmd, func(t *testing.T) {
			if d := pluginCmd(home, "/work", cmd); d.Ask || d.Exit != 0 {
				t.Errorf("got %s %s", d.Kind(), d.Msg)
			}
		})
	}
	t.Run("from inside the plugin", func(t *testing.T) {
		if d := pluginCmd(home, filepath.Join(home, ".claude/plugins/cache/broodhall/guardrails/1.0.0"), "sed -i 's/a/b/' hooks/hooks.json"); !d.Ask {
			t.Errorf("got %s", d.Kind())
		}
	})
}

func TestPluginFileToolsAsk(t *testing.T) {
	home := pluginHome(t)
	for p, want := range map[string]bool{
		".claude/plugins/cache/broodhall/guardrails/1.0.0/hooks/hooks.json": true,
		".claude/plugins/data/guardrails-broodhall/bin/1.0.0/guardrails":    true,
		".claude/dev-mods/abc/m/hooks/register.js":                          true,
		".claude/skills/x/hooks/hooks.json":                                 true,
		"src/app/.claude/skills/x/.claude-plugin/plugin.json":               true,
		".claude/plugins/cache/other-mkt/thing/1.0.0/hooks/hooks.json":      false,
		".claude/skills/x/SKILL.md":                                         false,
		"src/app/hooks/hooks.json":                                          false,
		"src/broodhall/plugins/guardrails/hooks/hooks.json":                 false,
		".claude/projects/p/memory/MEMORY.md":                               false,
	} {
		t.Run(p, func(t *testing.T) {
			_, out := runToolHookOut(t, home, "Write", map[string]any{"file_path": filepath.Join(home, p)})
			if got := strings.Contains(out, `"ask"`); got != want {
				t.Errorf("ask = %v, want %v: %s", got, want, out)
			}
		})
	}
}
