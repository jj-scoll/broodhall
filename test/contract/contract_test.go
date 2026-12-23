//go:build contract

// Package contract checks, against the real claude CLI, what broodhall's guards rely on Claude
// Code to do. See docs/reference/testing.md.
package contract

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Behaviour that is known to be wrong today. Each test fails when its behaviour changes in
// either direction, so the flag is flipped in the same change that changes the behaviour.
const (
	// configWarnBlocks: config-gate means a widened allow rule as a warning. It exits 0 for
	// one, because the hook has onFailure "block" and Claude Code would block the change on
	// any other code.
	configWarnBlocks = false
)

// TestHarness runs the CLI against the stand-in with no plugin at all. If it fails, nothing
// TestContract says means anything.
func TestHarness(t *testing.T) {
	sb := newSandbox(t)
	version, err := exec.Command(claudeBin, "--version").Output()
	if err != nil {
		t.Fatalf("HARNESS: claude --version: %v", err)
	}
	t.Logf("Claude Code %s", strings.TrimSpace(string(version)))
	o := runClaude(t, session{sandbox: sb, allowed: "Bash", script: turns([]toolCall{bash("echo harness-ok")})})
	if r := o.result(t, 0, 0); r.isError || strings.TrimSpace(r.text) != "harness-ok" {
		t.Fatalf("HARNESS: echo came back as %q (error %v), with no plugin loaded", r.text, r.isError)
	}
}

// turns plays one set of calls per assistant turn, then stops.
func turns(calls ...[]toolCall) script {
	return func(turn int, _ []byte) []toolCall {
		if turn < len(calls) {
			return calls[turn]
		}
		return nil
	}
}

func canary(t *testing.T) string {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
	return fmt.Sprintf("Zq7-%x", b)
}

func TestContract(t *testing.T) {
	t.Run("plugins validate", pluginsValidate)
	t.Run("plugins load", pluginsLoad)
	t.Run("guards", guards)
	t.Run("shells beside Bash", shellsBesideBash)
	t.Run("ask under bypassPermissions", askUnderBypass)
	t.Run("ask with updatedInput", askRewrites)
	t.Run("mid-session settings change", settingsChange)
}

func pluginsValidate(t *testing.T) {
	sb := newSandbox(t)
	for _, dir := range append([]string{"."}, "plugins/guardrails", "plugins/context-guard", "plugins/memory") {
		var out strings.Builder
		err := runCLI(t, sb, sb.env(t, "http://127.0.0.1:1", "http://127.0.0.1:1"), &out, &out,
			"plugin", "validate", "--strict", filepath.Join(repoRoot, dir))
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			t.Fatalf("HARNESS: claude plugin validate %s: %v", dir, err)
		case err != nil && dir == "plugins/guardrails" && !hasSkillEvent(t) && onlySkillEventWarning(out.String()):
			t.Logf("expected on this version: %s", skillEventWarning)
		case err != nil:
			t.Errorf("CONTRACT: claude plugin validate --strict %s: %v\n%s", dir, err, out.String())
		}
	}
}

func pluginsLoad(t *testing.T) {
	sb := newSandbox(t)
	o := runClaude(t, session{sandbox: sb, plugins: allPlugins, allowed: "Bash", script: turns([]toolCall{bash("echo loaded")})})

	init := o.events("init")
	if len(init) == 0 {
		t.Fatalf("CONTRACT: no init event in the stream-json output: %s", tail(o.output))
	}
	loaded := map[string]bool{}
	list, _ := init[0]["plugins"].([]any)
	for _, p := range list {
		m, _ := p.(map[string]any)
		name, _ := m["name"].(string)
		loaded[name] = true
	}
	for _, p := range allPlugins {
		if !loaded[p] {
			t.Errorf("CONTRACT: plugin %s is not in the init event's plugins: %v", p, list)
		}
	}
	if errs, ok := init[0]["plugin_errors"].([]any); ok && len(errs) > 0 {
		t.Errorf("CONTRACT: plugin errors: %v", errs)
	}
	const server = "plugin:memory:memory"
	status := ""
	servers, _ := init[0]["mcp_servers"].([]any)
	for _, v := range servers {
		if m, _ := v.(map[string]any); m["name"] == server {
			status, _ = m["status"].(string)
		}
	}
	if status != "connected" && status != "pending" {
		t.Errorf("CONTRACT: MCP server %s is %q in the init event: %v", server, status, servers)
	}

	hooks := o.events("hook_response")
	if len(hooks) == 0 {
		t.Errorf("CONTRACT: no hook ran: %s", tail(o.output))
	}
	for _, h := range hooks {
		if h["outcome"] != "success" {
			t.Errorf("CONTRACT: hook %v ended %v (exit %v): %v", h["hook_name"], h["outcome"], h["exit_code"], h["stderr"])
		}
		// guardrails' doctor speaks at session start only when the install has a problem.
		if out := fmt.Sprint(h["output"]); strings.Contains(out, "guardrails doctor:") {
			t.Errorf("CONTRACT: the guardrails doctor reports a problem: %s", out)
		}
	}
	if m := regexp.MustCompile(`(?m)^.*\[ERROR\].*(guardrails|context-guard|plugin:memory).*$`).FindAllString(o.debug, 5); m != nil {
		t.Errorf("CONTRACT: the debug log reports errors for a plugin:\n%s", strings.Join(m, "\n"))
	}
	if !regexp.MustCompile(`(?i)hooks module context-guard\S* loaded`).MatchString(o.debug) {
		t.Errorf("CONTRACT: the debug log does not say the context-guard module loaded")
	}
	calls, _ := os.ReadFile(filepath.Join(sb.root, "memory-calls"))
	for _, want := range []string{"context", "mcp"} {
		if !regexp.MustCompile(`(?m)^` + want + `\b`).Match(calls) {
			t.Errorf("CONTRACT: the memory plugin never ran `memory %s`; it ran %q", want, calls)
		}
	}
}

// guards runs one session through the four things a guard does to a Bash call.
func guards(t *testing.T) {
	sb := newSandbox(t)
	secret := canary(t)
	write(t, filepath.Join(sb.project, ".env"), []byte("DB_PASSWORD="+secret+"\n"), 0o600)
	const plain = "nothing to hide: tokens, password rules and keys are only words here"
	write(t, filepath.Join(sb.project, "notes.txt"), []byte(plain+"\n"), 0o600)

	scratchRepo(t, sb)

	o := runClaude(t, session{sandbox: sb, plugins: allPlugins, allowed: "Bash", script: turns(
		[]toolCall{bash("cat .env")},
		[]toolCall{bash("touch blocked-ran && git push --force")},
		[]toolCall{bash("touch asked-ran && git reset --hard")},
		[]toolCall{bash("cat notes.txt")},
	)})

	t.Run("secret file read is masked", func(t *testing.T) {
		r := o.result(t, 0, 0)
		if r.isError || !strings.Contains(r.text, "DB_PASSWORD=[secret:") {
			t.Errorf("CONTRACT: `cat .env` was not masked; the model got (error %v): %q", r.isError, r.text)
		}
		if o.api.sawInAnyRequest(secret) {
			t.Errorf("CONTRACT: the secret value was sent to the model")
		}
	})
	t.Run("blocked command", func(t *testing.T) {
		r := o.result(t, 1, 0)
		if !r.isError || !strings.Contains(r.text, "BLOCKED: 'git push --force'") {
			t.Errorf("CONTRACT: the model did not get the block reason; it got (error %v): %q", r.isError, r.text)
		}
		absent(t, filepath.Join(sb.project, "blocked-ran"))
	})
	t.Run("ask is refused with nobody to answer", func(t *testing.T) {
		r := o.result(t, 2, 0)
		if !r.isError || !strings.Contains(r.text, "git reset --hard") || !strings.Contains(strings.ToLower(r.text), "confirm") {
			t.Errorf("CONTRACT: the model did not get the ask's reason as a refusal; it got (error %v): %q", r.isError, r.text)
		}
		absent(t, filepath.Join(sb.project, "asked-ran"))
		uncommitted(t, sb)
	})
	t.Run("harmless command is unchanged", func(t *testing.T) {
		if r := o.result(t, 3, 0); r.isError || strings.TrimRight(r.text, "\n") != plain {
			t.Errorf("CONTRACT: `cat notes.txt` came back (error %v) as %q, want %q", r.isError, r.text, plain)
		}
	})
}

// scratchRepo makes the project a repository with no remote and an uncommitted change. If a
// guard fails, a push has nowhere to go and a reset loses only a line of tracked.txt.
func scratchRepo(t *testing.T, sb *sandbox) {
	t.Helper()
	tracked := filepath.Join(sb.project, "tracked.txt")
	write(t, tracked, []byte("committed\n"), 0o600)
	git(t, sb, "init", "-q")
	git(t, sb, "add", "tracked.txt")
	git(t, sb, "-c", "user.name=contract", "-c", "user.email=contract@example.invalid", "commit", "-q", "-m", "one")
	write(t, tracked, []byte("uncommitted\n"), 0o600)
}

func uncommitted(t *testing.T, sb *sandbox) {
	t.Helper()
	if b, _ := os.ReadFile(filepath.Join(sb.project, "tracked.txt")); string(b) != "uncommitted\n" {
		t.Errorf("CONTRACT: the asked command ran: tracked.txt is %q", b)
	}
}

// askUnderBypass is a guard's ask in a session that skips permission prompts.
func askUnderBypass(t *testing.T) {
	sb := newSandbox(t)
	scratchRepo(t, sb)
	o := runClaude(t, session{sandbox: sb, plugins: []string{"guardrails"}, mode: "bypassPermissions",
		script: turns([]toolCall{bash("git reset --hard")})})
	if init := o.events("init"); len(init) == 0 || init[0]["permissionMode"] != "bypassPermissions" {
		t.Fatalf("HARNESS: the session did not start in bypassPermissions: %s", tail(o.output))
	}
	if r := o.result(t, 0, 0); !r.isError || !strings.Contains(strings.ToLower(r.text), "confirm") {
		t.Errorf("CONTRACT: a guardrails ask did not refuse the call under bypassPermissions; the model got (error %v): %q", r.isError, r.text)
	}
	uncommitted(t, sb)
}

func git(t *testing.T, sb *sandbox, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = sb.project
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CEILING_DIRECTORIES=" + sb.root}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("HARNESS: git %v: %v\n%s", args, err, out)
	}
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err == nil {
		t.Errorf("CONTRACT: the refused command ran: %s exists", filepath.Base(path))
	}
}

// settingsChange widens the user's allow rules in the middle of a session and then uses the
// new rule: the probe request arrives only if Claude Code applied the change.
func settingsChange(t *testing.T) {
	const widened = `{"permissions":{"allow":["Bash(curl *)"]}}`
	// pattern is the debug line that says the CLI has dealt with the change: with a plugin,
	// that its ConfigChange hook has finished.
	pattern := func(plugins []string) *regexp.Regexp {
		if len(plugins) == 0 {
			return regexp.MustCompile(`Detected change to .*settings\.json`)
		}
		return regexp.MustCompile(`ConfigChange:user_settings .*completed with status \d`)
	}

	// change runs a session whose settings start as initial and become widened after its first
	// call, then reports whether the probe went through.
	change := func(t *testing.T, initial string, plugins []string) (bool, toolResult) {
		t.Helper()
		sb := newSandbox(t)
		settings := filepath.Join(sb.config, "settings.json")
		write(t, settings, []byte(initial), 0o600)
		var probeURL atomic.Value // set once the stand-in is listening
		var missed atomic.Bool
		sn := session{sandbox: sb, plugins: plugins, script: func(turn int, _ []byte) []toolCall {
			switch turn {
			case 0:
				return []toolCall{bash("echo ready")}
			case 1:
				if initial != widened {
					os.WriteFile(settings, []byte(widened), 0o600)
					missed.Store(!waitForChange(filepath.Join(sb.root, "debug.log"), pattern(plugins)))
				}
				return []toolCall{bash("curl -sS --max-time 10 " + probeURL.Load().(string))}
			}
			return nil
		}}
		sn.started = func(url string) { probeURL.Store(url + "/probe") }
		o := runClaude(t, sn)
		if missed.Load() {
			t.Fatalf("CONTRACT: the debug log never showed %q after the settings file changed: %s", pattern(plugins), tail(o.debug))
		}
		o.api.mu.Lock()
		probes := o.api.probes
		o.api.mu.Unlock()
		return probes > 0, o.result(t, 1, 0)
	}

	t.Run("control: the rule present at startup allows the probe", func(t *testing.T) {
		if ran, r := change(t, widened, []string{"guardrails"}); !ran {
			t.Fatalf("HARNESS: the probe did not run although its allow rule was there from the start: %q", r.text)
		}
	})
	t.Run("control: with no plugin, a change applies mid-session", func(t *testing.T) {
		if ran, r := change(t, "{}", nil); !ran {
			t.Errorf("CONTRACT: Claude Code did not apply a settings change mid-session: %q", r.text)
		}
	})
	t.Run("config-gate warning", func(t *testing.T) {
		ran, r := change(t, "{}", []string{"guardrails"})
		switch {
		case !ran && !r.isError:
			t.Errorf("CONTRACT: the probe did not arrive, and the call was not refused either: %q", r.text)
		case configWarnBlocks && ran:
			t.Errorf("CONTRACT: the known behaviour changed: a change config-gate only warns about now applies. Set configWarnBlocks = false.")
		case !configWarnBlocks && !ran:
			t.Errorf("CONTRACT: a change config-gate only warns about was not applied: %q", r.text)
		case configWarnBlocks:
			t.Log("known gap, as expected: the warned-about change is blocked")
		}
	})
}

// waitForChange waits for pattern in the CLI's debug log, and reports whether it came.
func waitForChange(debugLog string, pattern *regexp.Regexp) bool {
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if b, err := os.ReadFile(debugLog); err == nil && pattern.Match(b) {
			return true
		}
	}
	return false
}
