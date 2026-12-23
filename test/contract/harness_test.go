//go:build contract

package contract

// Runs the real claude CLI against the stand-in API, with this checkout's plugins, in a
// throwaway home. Nothing of the user's setup is read or written, and no request leaves
// loopback: the CLI's environment is built from nothing, and its proxy settings point every
// other destination at a listener that fails the test.
//
// A failure starting with "HARNESS:" means the test itself could not run or could not talk to
// the CLI. One starting with "CONTRACT:" means Claude Code, or a plugin, did not behave as
// broodhall relies on.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// runLimit is per CLI run. A first start on a busy machine has taken more than 90 s.
const runLimit = 3 * time.Minute

var (
	claudeBin     string // the CLI under test: CLAUDE_BIN, else claude on PATH
	repoRoot      string
	guardrailsBin string // built from this checkout
	pluginVersion string
)

func TestMain(m *testing.M) {
	// The stand-ins for the permission prompt tool and the memory binary are this test binary:
	// see permissionStandIn and memoryStandIn. The first is checked first, because it inherits
	// the CLI's environment, which names the second.
	if answer := os.Getenv(answerEnv); answer != "" {
		os.Exit(permissionStandIn(answer, os.Getenv(askedEnv), os.Stdin, os.Stdout))
	}
	if os.Getenv(standInEnv) != "" {
		os.Exit(memoryStandIn(os.Args[1:], os.Stdin, os.Stdout))
	}
	os.Exit(run(m))
}

func run(m *testing.M) int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(os.Stderr, "HARNESS: "+format+"\n", args...)
		return 1
	}
	var err error
	name := os.Getenv("CLAUDE_BIN")
	if name == "" {
		name = "claude"
	}
	if claudeBin, err = exec.LookPath(name); err != nil {
		return fail("no Claude Code CLI (set CLAUDE_BIN or put claude on PATH): %v", err)
	}
	if claudeBin, err = filepath.Abs(claudeBin); err != nil {
		return fail("%v", err)
	}
	if repoRoot, err = filepath.Abs("../.."); err != nil {
		return fail("%v", err)
	}
	b, err := os.ReadFile(filepath.Join(repoRoot, "plugins/guardrails/.claude-plugin/plugin.json"))
	if err != nil {
		return fail("%v", err)
	}
	var manifest struct{ Version string }
	if err := json.Unmarshal(b, &manifest); err != nil || manifest.Version == "" {
		return fail("no version in the guardrails plugin.json: %v", err)
	}
	pluginVersion = manifest.Version

	dir, err := os.MkdirTemp("", "contract-bin-")
	if err != nil {
		return fail("%v", err)
	}
	defer os.RemoveAll(dir)
	guardrailsBin = filepath.Join(dir, "guardrails")
	build := exec.Command("go", "build", "-buildvcs=false",
		"-ldflags", "-X main.stampVersion=v"+pluginVersion, "-o", guardrailsBin, "./cmd/guardrails")
	build.Dir = repoRoot
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		return fail("build guardrails: %v\n%s", err, out)
	}
	return m.Run()
}

// sandbox is one run's throwaway home, config, state and project directories.
type sandbox struct {
	root, home, config, state, project string
}

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
	s := &sandbox{root: root}
	s.home = s.dir(t, "home")
	s.config = s.dir(t, "config")
	s.state = s.dir(t, "state")
	s.project = s.dir(t, "project")
	for _, d := range []string{"runtime", "memory", "tmp", "cache", "data", "xdg-config"} {
		s.dir(t, d)
	}
	return s
}

func (s *sandbox) dir(t *testing.T, name string) string {
	t.Helper()
	d := filepath.Join(s.root, name)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
	return d
}

func write(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
}

// installGuardrails puts the binary built from this checkout where the plugin's launcher looks
// for this version's, so the launcher runs it and downloads nothing. Claude Code keeps a
// --plugin-dir plugin's data in plugins/data/<name>-inline; were that to change, the
// launcher's download would hit the stand-in and fail the run.
func (s *sandbox) installGuardrails(t *testing.T) {
	t.Helper()
	b, err := os.ReadFile(guardrailsBin)
	if err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
	write(t, filepath.Join(s.config, "plugins/data/guardrails-inline/bin", pluginVersion, "guardrails"), b, 0o700)
}

// env is the CLI's whole environment. Nothing is inherited but PATH.
func (s *sandbox) env(t *testing.T, api, sink string) []string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("HARNESS: %v", err)
	}
	in := func(d string) string { return filepath.Join(s.root, d) }
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + s.home,
		"SHELL=" + shell,
		"USER=contract",
		"LANG=C.UTF-8",
		"TERM=dumb",
		"TMPDIR=" + in("tmp"),
		"CLAUDE_CODE_TMPDIR=" + in("tmp"),
		"CLAUDE_CONFIG_DIR=" + s.config,
		"XDG_CONFIG_HOME=" + in("xdg-config"),
		"XDG_CACHE_HOME=" + in("cache"),
		"XDG_DATA_HOME=" + in("data"),
		"XDG_STATE_HOME=" + s.state,
		"XDG_RUNTIME_DIR=" + in("runtime"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CEILING_DIRECTORIES=" + s.root,
		// The Bash tool starts a login shell. These keep a machine's own /etc/profile (NixOS
		// guards it with them) from printing into the command output.
		"__ETC_PROFILE_DONE=1",
		"__ETC_PROFILE_SOURCED=1",
		"__ETC_BASHRC_SOURCED=1",

		"ANTHROPIC_API_KEY=" + dummyKey,
		"ANTHROPIC_BASE_URL=" + api,
		// Both spellings: curl reads only the lower-case http_proxy.
		"HTTP_PROXY=" + sink,
		"HTTPS_PROXY=" + sink,
		"NO_PROXY=127.0.0.1,localhost",
		"http_proxy=" + sink,
		"https_proxy=" + sink,
		"no_proxy=127.0.0.1,localhost",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1",
		"DISABLE_AUTOUPDATER=1",
		"DISABLE_TELEMETRY=1",
		"DISABLE_ERROR_REPORTING=1",
		"ENABLE_TOOL_SEARCH=false",

		"GUARDRAILS_RELEASE_URL=" + api + "/no-release",
		"MEMORY_RELEASE_URL=" + api + "/no-release",
		// The memory plugin runs with a stand-in binary, so no daemon can start and neither
		// of its ports or its socket is ever opened.
		"MEMORY_BIN=" + self,
		"MEMORY_NO_DAEMON=1",
		"MEMORY_DIR=" + in("memory"),
		standInEnv + "=" + in("memory-calls"),
	}
}

type outcome struct {
	api      *standIn
	debug    string // the CLI's --debug-file
	output   string // its stream-json stdout
	stderr   string
	finalErr error
}

type session struct {
	sandbox *sandbox
	plugins []string // plugin names under plugins/
	script  script
	allowed string              // --allowedTools
	mode    string              // --permission-mode; "default" when empty
	started func(apiURL string) // called, when set, before the CLI starts
	args    []string            // further CLI arguments
}

var allPlugins = []string{"guardrails", "context-guard", "memory"}

// runClaude runs one non-interactive session and returns what happened. It fails the test on
// anything that makes the result untrustworthy.
func runClaude(t *testing.T, sn session) outcome {
	t.Helper()
	s := sn.sandbox
	api := newStandIn(t, sn.script)
	if sn.started != nil {
		sn.started(api.URL)
	}

	var mu sync.Mutex
	var outside []string
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		outside = append(outside, r.Method+" "+r.Host)
		mu.Unlock()
		http.Error(w, "the contract test allows loopback only", http.StatusForbidden)
	}))
	t.Cleanup(sink.Close)

	debugLog := filepath.Join(s.root, "debug.log")
	mode := sn.mode
	if mode == "" {
		mode = "default"
	}
	args := []string{"-p", "go", "--output-format", "stream-json", "--verbose", "--include-hook-events",
		"--permission-mode", mode, "--debug-file", debugLog}
	for _, p := range sn.plugins {
		args = append(args, "--plugin-dir", filepath.Join(repoRoot, "plugins", p))
		if p == "guardrails" {
			s.installGuardrails(t)
		}
	}
	if sn.allowed != "" {
		args = append(args, "--allowedTools", sn.allowed)
	}
	args = append(args, sn.args...)
	var stdout, stderr bytes.Buffer
	err := runCLI(t, s, s.env(t, api.URL, sink.URL), &stdout, &stderr, args...)
	debug, _ := os.ReadFile(debugLog)
	o := outcome{api: api, debug: string(debug), output: stdout.String(), stderr: stderr.String(), finalErr: err}

	api.mu.Lock()
	problems, requests := append([]string(nil), api.problems...), len(api.bodies)
	api.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	if len(outside) > 0 {
		t.Errorf("HARNESS: the CLI or a hook tried to reach something other than loopback (refused): %q", outside)
	}
	for _, p := range problems {
		t.Errorf("HARNESS: %s", p)
	}
	if err != nil || requests == 0 {
		t.Fatalf("HARNESS: claude made %d API requests and ended with: %v\nstderr: %s\nstdout: %s\ndebug log tail: %s",
			requests, err, tail(o.stderr), tail(o.output), tail(o.debug))
	}
	return o
}

// runCLI runs the claude binary with a time limit, and kills its whole process group.
func runCLI(t *testing.T, s *sandbox, env []string, stdout, stderr io.Writer, args ...string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, claudeBin, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = s.project, env, stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("no result within %s: %w", runLimit, ctx.Err())
	}
	return err
}

// result is what the model got back for the nth call of turn.
func (o outcome) result(t *testing.T, turn, n int) toolResult {
	t.Helper()
	o.api.mu.Lock()
	defer o.api.mu.Unlock()
	r, ok := o.api.results[id(turn, n)]
	if !ok {
		t.Fatalf("CONTRACT: the model got no result for its call %s\nstdout: %s", id(turn, n), tail(o.output))
	}
	return r
}

// events are the CLI's stream-json lines of one type.
func (o outcome) events(kind string) []map[string]any {
	var out []map[string]any
	for line := range strings.Lines(o.output) {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		if e["type"] == kind || e["subtype"] == kind {
			out = append(out, e)
		}
	}
	return out
}

func tail(s string) string {
	if len(s) > 3000 {
		return "..." + s[len(s)-3000:]
	}
	return s
}

// The memory stand-in answers the plugin's launcher and MCP config without a database, a
// daemon, a port or a socket. It appends each call to the file named by standInEnv.
const standInEnv = "CONTRACT_MEMORY_CALLS"

func memoryStandIn(args []string, stdin io.Reader, stdout io.Writer) int {
	if f, err := os.OpenFile(os.Getenv(standInEnv), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintln(f, strings.Join(args, " "))
		f.Close()
	}
	if len(args) == 0 || args[0] != "mcp" {
		return 0
	}
	return serveMCP(stdin, stdout, "memory-stand-in", []any{}, nil)
}

// serveMCP is as much of an MCP server over stdio as the CLI needs from a stand-in.
func serveMCP(stdin io.Reader, stdout io.Writer, name string, tools []any, call func(arguments json.RawMessage) string) int {
	dec, enc := json.NewDecoder(stdin), json.NewEncoder(stdout)
	for {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ProtocolVersion string          `json:"protocolVersion"`
				Arguments       json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if dec.Decode(&req) != nil {
			return 0
		}
		if req.ID == nil {
			continue // a notification
		}
		var result any = map[string]any{}
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": req.Params.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{"name": name, "version": "0"}}
		case "tools/list":
			result = map[string]any{"tools": tools}
		case "tools/call":
			if call != nil {
				result = map[string]any{"content": []any{map[string]any{"type": "text", "text": call(req.Params.Arguments)}}}
			}
		}
		enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}
}
