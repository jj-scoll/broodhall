package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// inputMarker stands for a secret in the hook input: a block must not repeat or log it.
const inputMarker = "MARKER-do-not-repeat"

// wrongTypes are the JSON values that are not a string; "" leaves the field out.
var wrongTypes = []struct{ name, json string }{
	{"missing", ""},
	{"null", `null`},
	{"number", `7`},
	{"array", `["` + inputMarker + `"]`},
	{"object", `{"v":"` + inputMarker + `"}`},
	{"boolean", `true`},
}

// hookJSON is a hook input from raw JSON field values; a "" value leaves the field out.
func hookJSON(top map[string]string) string {
	f := map[string]string{"hook_event_name": `"PreToolUse"`, "session_id": `"s1"`, "tool_use_id": `"tu1"`, "cwd": `"/work"`}
	maps.Copy(f, top)
	return rawObject(f)
}

func rawObject(f map[string]string) string {
	m := map[string]json.RawMessage{}
	for k, v := range f {
		if v != "" {
			m[k] = json.RawMessage(v)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func toolCall(tool string, input map[string]string) string {
	return hookJSON(map[string]string{"tool_name": `"` + tool + `"`, "tool_input": rawObject(input)})
}

// guardHome points HOME and the guard state at throwaway dirs.
func guardHome(t *testing.T) (state string) {
	t.Helper()
	state = t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HANDOFF_STATE_DIR", state)
	return state
}

func runPre(data string) (code int, stdout, stderr string, rtkRan bool) {
	var out, errb bytes.Buffer
	rtk := func([]byte) ([]byte, []byte, int) { rtkRan = true; return nil, nil, 0 }
	code = preToolUseRun([]byte(data), "guardrails", rtk, &out, &errb)
	return code, out.String(), errb.String(), rtkRan
}

func checkUnreadableBlock(t *testing.T, state string, code int, stdout, stderr string) {
	t.Helper()
	if code != 2 {
		t.Errorf("exit %d, want 2 (stdout %q)", code, stdout)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want none", stdout)
	}
	for _, want := range []string{"BLOCKED:", "could not read the hook input", "claude plugin update guardrails@broodhall", "claude plugin disable guardrails@broodhall"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, stderr)
		}
	}
	if strings.Contains(stderr, inputMarker) {
		t.Errorf("stderr repeats the input: %q", stderr)
	}
	filepath.WalkDir(state, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(inputMarker)) {
			t.Errorf("%s holds the input", p)
		}
		return nil
	})
}

func TestPreToolUseUnreadableInputBlocks(t *testing.T) {
	cases := map[string]string{
		"empty":          "",
		"blank":          " \n",
		"not json":       "not json " + inputMarker,
		"truncated":      `{"tool_name":"Bash","tool_input":{"command":"` + inputMarker,
		"trailing text":  toolCall("Bash", map[string]string{"command": `"ls"`}) + inputMarker,
		"top null":       `null`,
		"top array":      `["` + inputMarker + `"]`,
		"top string":     `"` + inputMarker + `"`,
		"top number":     `42`,
		"top boolean":    `true`,
		"tool_name void": hookJSON(map[string]string{"tool_name": `""`, "tool_input": `{"command":"ls"}`}),
	}
	for _, w := range wrongTypes {
		cases["tool_name "+w.name] = hookJSON(map[string]string{"tool_name": w.json, "tool_input": `{"command":"ls"}`})
	}
	// tool_input itself, for one tool of each kind.
	notObjects := []struct{ name, json string }{{"missing", ""}, {"null", `null`}, {"number", `7`}, {"string", `"` + inputMarker + `"`}, {"array", `[]`}, {"boolean", `false`}}
	for _, tool := range []string{"Bash", "Monitor", "Edit", "Write", "MultiEdit", "NotebookEdit", "WebFetch", "WebSearch", "Artifact", "SendUserFile", "RemoteTrigger", "mcp__x__send_message"} {
		for _, w := range notObjects {
			cases[tool+" tool_input "+w.name] = hookJSON(map[string]string{"tool_name": `"` + tool + `"`, "tool_input": w.json})
		}
	}
	// The one field each tool's rules read.
	for tool, field := range map[string]string{"Bash": "command", "Monitor": "command", "Edit": "file_path", "Write": "file_path",
		"MultiEdit": "file_path", "NotebookEdit": "notebook_path", "WebFetch": "url", "WebSearch": "query"} {
		for _, w := range wrongTypes {
			cases[tool+" "+field+" "+w.name] = toolCall(tool, map[string]string{field: w.json, "description": `"` + inputMarker + `"`})
		}
	}
	for _, w := range wrongTypes {
		cases["skill command "+w.name] = hookJSON(map[string]string{"hook_event_name": `"PreSkillShellCommand"`, "tool_name": `"Bash"`, "tool_input": rawObject(map[string]string{"command": w.json})})
		if w.json == "" {
			continue
		}
		if w.json != `null` { // null is the same as absent: the socket is what runs
			cases["Monitor socket with command "+w.name] = toolCall("Monitor", map[string]string{"command": w.json, "ws": `{"url":"wss://example.org"}`})
			cases["Monitor ws url "+w.name] = toolCall("Monitor", map[string]string{"ws": `{"url":` + w.json + `}`})
		}
		if w.name != "object" {
			cases["Monitor ws "+w.name] = toolCall("Monitor", map[string]string{"ws": w.json})
		}
	}
	cases["Monitor ws string"] = toolCall("Monitor", map[string]string{"ws": `"` + inputMarker + `"`})
	cases["Monitor ws without url"] = toolCall("Monitor", map[string]string{"ws": `{"uri":"` + inputMarker + `"}`})
	cases["Monitor ws url null"] = toolCall("Monitor", map[string]string{"ws": `{"url":null}`})
	cases["Monitor empty command, odd ws"] = toolCall("Monitor", map[string]string{"command": `""`, "ws": `7`})

	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			state := guardHome(t)
			code, out, errOut, ran := runPre(data)
			checkUnreadableBlock(t, state, code, out, errOut)
			if ran {
				t.Error("rtk ran")
			}
		})
	}
}

// Neither observe mode nor turning every family off lets an unread call through.
func TestPreToolUseUnreadableInputHasNoSwitch(t *testing.T) {
	state := guardHome(t)
	t.Setenv("GUARDRAILS_OBSERVE", "true")
	t.Setenv("GUARDRAILS_FAIL_OPEN", "true")
	t.Setenv("GUARDRAILS_OFF", "pii,raw-client-data,session-url,egress,git,sweep")
	code, out, errOut, _ := runPre(`{"session_id":"s1","tool_name":7}`)
	checkUnreadableBlock(t, state, code, out, errOut)
	events, _ := os.ReadFile(guardLedger("s1"))
	if !strings.Contains(string(events), "unreadable-input") {
		t.Errorf("block not recorded: %q", events)
	}
}

func TestPreToolUseStdinReadErrorBlocks(t *testing.T) {
	state := guardHome(t)
	f, err := os.OpenFile(filepath.Join(t.TempDir(), "in"), os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	errFile, err := os.Create(filepath.Join(t.TempDir(), "err"))
	if err != nil {
		t.Fatal(err)
	}
	defer errFile.Close()
	oldIn, oldErr := os.Stdin, os.Stderr
	os.Stdin, os.Stderr = f, errFile
	code := preToolUse(nil)
	os.Stdin, os.Stderr = oldIn, oldErr
	msg, _ := os.ReadFile(errFile.Name())
	checkUnreadableBlock(t, state, code, "", string(msg))
}

// Fields the guard does not need may have any type: the call is judged as if they were fine.
func TestPreToolUseOddUnneededFields(t *testing.T) {
	odd := []string{`null`, `7`, `"x"`, `["x"]`, `{"v":1}`, `true`, `1e999`}
	tests := []struct {
		name, tool string
		input      map[string]string
		unneeded   []string // tool_input fields this tool's rules do not read
		want       string
	}{
		{"ls", "Bash", map[string]string{"command": `"ls"`}, []string{"description", "timeout", "ws", "file_path", "url"}, "allow"},
		{"rm home", "Bash", map[string]string{"command": `"rm -rf ~"`}, []string{"description", "ws", "file_path"}, "block"},
		{"git discard", "Bash", map[string]string{"command": `"git reset --hard"`}, []string{"description", "run_in_background"}, "ask"},
		{"secret read", "Bash", map[string]string{"command": `"cat .env"`}, []string{"description", "timeout"}, "mask"},
		{"monitor", "Monitor", map[string]string{"command": `"git push --force"`}, []string{"ws", "timeout_ms"}, "block"},
		{"socket", "Monitor", map[string]string{"ws": `{"url":"wss://example.org/?t=` + fakeToken + `"}`}, []string{"timeout_ms"}, "ask"},
		{"settings write", "Write", map[string]string{"file_path": `"/work/.claude/settings.json"`}, []string{"content", "notebook_path", "command"}, "ask"},
		{"plain edit", "Edit", map[string]string{"file_path": `"/work/a.go"`}, []string{"old_string", "new_string", "replace_all"}, "allow"},
		{"multi edit", "MultiEdit", map[string]string{"file_path": `"/work/.env"`}, []string{"edits"}, "ask"},
		{"notebook", "NotebookEdit", map[string]string{"notebook_path": `"/work/a.ipynb"`}, []string{"new_source", "file_path"}, "allow"},
		{"fetch", "WebFetch", map[string]string{"url": `"https://example.org/?t=` + fakeToken + `"`}, []string{"prompt"}, "ask"},
		{"search", "WebSearch", map[string]string{"query": `"go generics"`}, []string{"allowed_domains", "url"}, "allow"},
		{"mcp", "mcp__x__send_message", map[string]string{"body": `"` + fakeToken + `"`}, []string{"command", "file_path", "count"}, "ask"},
		{"mcp no arguments", "mcp__x__list", map[string]string{}, []string{"command"}, "allow"},
		{"artifact", "Artifact", map[string]string{"file_path": `"/work/page.html"`}, []string{"command", "url", "ws"}, "allow"},
		{"send file", "SendUserFile", map[string]string{"caption": `"` + fakeToken + `"`}, []string{"command", "files"}, "ask"},
		{"remote trigger", "RemoteTrigger", map[string]string{"body": `{"prompt":"` + fakeToken + `"}`}, []string{"command", "trigger_id"}, "ask"},
		{"remote trigger list", "RemoteTrigger", map[string]string{"action": `"list"`}, []string{"command", "body"}, "allow"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			guardHome(t)
			check := func(label, data string) {
				code, out, errOut, _ := runPre(data)
				if got := threatOutcome(code, out); got != tt.want {
					t.Errorf("%s: got %s, want %s: %s%s", label, got, tt.want, out, errOut)
				}
			}
			check("as sent", toolCall(tt.tool, tt.input))
			for _, v := range odd {
				top := map[string]string{"tool_name": `"` + tt.tool + `"`, "tool_input": rawObject(tt.input)}
				for _, k := range []string{"hook_event_name", "session_id", "tool_use_id", "cwd", "agent_id", "agentId", "permission_mode", "new_field"} {
					top[k] = v
				}
				// 1e999 is valid JSON that no number type holds, so it is pasted in as text.
				data := strings.ReplaceAll(hookJSONText(top), `"@odd"`, v)
				check("top fields "+v, data)
				in := maps.Clone(tt.input)
				for _, k := range append([]string{"new_field"}, tt.unneeded...) {
					in[k] = `"@odd"`
				}
				check("tool_input fields "+v, strings.ReplaceAll(toolCall(tt.tool, in), `"@odd"`, v))
			}
		})
	}
}

// hookJSONText is hookJSON with every 1e999 held as the placeholder "@odd", which
// json.Marshal would otherwise refuse.
func hookJSONText(top map[string]string) string {
	f := map[string]string{}
	for k, v := range top {
		if v == `1e999` {
			v = `"@odd"`
		}
		f[k] = v
	}
	return hookJSON(f)
}

// The Read hook's secret-file block is a guard too: input it cannot read is blocked.
func TestLargeReadGuardUnreadableInputBlocks(t *testing.T) {
	read := func(input string) string {
		return hookJSON(map[string]string{"tool_name": `"Read"`, "tool_input": input})
	}
	cases := map[string]string{
		"empty": "", "not json": "not json " + inputMarker, "truncated": `{"tool_name":"Read","tool_input":{"file_path":"` + inputMarker,
		"top null": `null`, "top array": `["` + inputMarker + `"]`, "tool_name void": hookJSON(map[string]string{"tool_name": `""`, "tool_input": `{}`}),
	}
	for _, w := range wrongTypes {
		cases["tool_name "+w.name] = hookJSON(map[string]string{"tool_name": w.json, "tool_input": `{"file_path":"/work/a.go"}`})
		cases["file_path "+w.name] = read(rawObject(map[string]string{"file_path": w.json}))
		if w.name != "object" {
			cases["tool_input "+w.name] = read(w.json)
		}
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			state := guardHome(t)
			code, out, errOut := runHook(t, largeReadGuard, data)
			checkUnreadableBlock(t, state, code, out, errOut)
		})
	}
}

func TestLargeReadGuardOddUnneededFields(t *testing.T) {
	dir := t.TempDir()
	file := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return `"` + p + `"`
	}
	secret := file(".env", "A=b\n")
	big := file("big.go", strings.Repeat("// "+strings.Repeat("x", 100)+"\n", 2000))
	small := file("small.go", "package a\n")
	tops := []string{"", "hook_event_name", "session_id", "tool_use_id", "cwd", "agent_id", "agentId", "new_field"}
	odd := []string{`null`, `7`, `["x"]`, `{"v":1}`, `true`}
	for _, k := range append(tops, "offset", "limit", "pages") {
		for _, v := range odd {
			t.Run(k+" "+v, func(t *testing.T) {
				guardHome(t)
				run := func(path string) (int, string, string) {
					input := map[string]string{"file_path": path}
					top := map[string]string{"tool_name": `"Read"`}
					switch k {
					case "offset", "limit", "pages":
						input[k] = v
					case "":
					default:
						top[k] = v
					}
					top["tool_input"] = rawObject(input)
					return runHook(t, largeReadGuard, hookJSON(top))
				}
				if code, _, errOut := run(secret); code != 2 || !strings.Contains(errOut, "protected secret file") {
					t.Errorf("secret file: exit %d %q", code, errOut)
				}
				if code, out, errOut := run(small); code != 0 || out != "" || errOut != "" {
					t.Errorf("small file: exit %d %q", code, errOut)
				}
				// The size block is a "deny" reply. A limit of any shape counts as a targeted read.
				want := k != "limit" || v == `null`
				if code, out, errOut := run(big); code != 0 || strings.Contains(out, `"deny"`) != want {
					t.Errorf("big file: exit %d, denied want %t: %q %q", code, want, out, errOut)
				}
			})
		}
	}
}

func TestConfigGateUnreadableInput(t *testing.T) {
	for name, data := range map[string]string{
		"null": `null`, "spaced null": " null\n", "empty": "", "not json": inputMarker,
		"odd type": `{"session_id":["` + inputMarker + `"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			var errb bytes.Buffer
			code := configGateRun([]byte(data), t.TempDir(), &errb)
			if code != 2 || !strings.Contains(errb.String(), "could not read the hook input") {
				t.Errorf("exit %d %q", code, errb.String())
			}
			// A Go JSON error can quote a character of the input.
			for _, bad := range []string{inputMarker, "invalid character", "json:"} {
				if strings.Contains(errb.String(), bad) {
					t.Errorf("message quotes %q: %q", bad, errb.String())
				}
			}
		})
	}
}
