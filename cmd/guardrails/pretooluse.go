package main

// pre-tool-use (PreToolUse(Bash) hook): block dangerous Bash patterns, pass everything else.
// Exit 0 = allow | Exit 2 = block (stderr fed back to Claude as reasoning) | Exit 1 = warn.
// Input it cannot read is blocked.
// Port of ~/.claude/hooks/pre-tool-use.sh; test-pre-tool-use.sh is its suite. The rules live
// in decide() so guard-replay can run them over history.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"
)

const skillMaskMsg = "BLOCKED: this skill command would print a protected secret file or client data unmasked, and a skill's injected command cannot be masked. Run it with the Bash tool, which masks its output."

// supersededLegacy are the legacy substrings that decide() replaces with parsed rules.
var supersededLegacy = map[string]bool{"rm -rf /": true, "rm -rf ~": true, "rm -rf $HOME": true, "git push --force": true, "git push -f ": true}

// decide is the current rule set. guard-replay measures it against decideLegacy.
func decide(env *guardEnv, cmd string) decision {
	// The model must not loosen the PII rules (piirulesguard.go).
	if d := piiRulesGuard(env, cmd); d.Exit != 0 && !env.Off["pii"] && !env.observed(d) {
		return d
	}
	// rm of the filesystem root, home or system dirs: exact-target rule, not a substring.
	if t, ok := rmRootTarget(cmd, env.Home); ok {
		return decision{Exit: 2, Rule: "dangerous:rm -rf " + t,
			Msg: "BLOCKED: 'rm -rf " + t + "' is a high-risk destructive operation. Confirm with the user before attempting this."}
	}
	// Force pushes: a bare --force, -f or +refspec blocks; --force-with-lease / --force-if-includes pass.
	if f := forcePushFlag(cmd); f != "" {
		p := map[string]string{"--force": "git push --force", "-f": "git push -f ", "+": "git push +refspec"}[f]
		return decision{Exit: 2, Rule: "dangerous:" + p,
			Msg: "BLOCKED: '" + p + "' is a high-risk destructive operation. Confirm with the user before attempting this."}
	}
	if d := shellRules(env, cmd); d.Exit != 0 {
		return d
	}
	// Text the parser cannot read gets the rm and force-push rules on loose words (shellloose.go).
	if _, ok := parseShell(cmd); !ok {
		if what := looseDestructive(cmd, env.Home); what != "" {
			return decision{Ask: true, Rule: "unparsed-destructive",
				Msg: "ASK: " + what + ". Confirm with the user before running it; rewrite it as plain bash if it is safe."}
		}
	}
	// Session links must not leave the machine (git push, gh pr create|edit).
	if d := sessionURLRule(env, cmd); d.Exit != 0 && !env.Off["session-url"] && !env.observed(d) {
		return d
	}
	// duckdb dot-commands that would print around the PII mask.
	if d := duckdbDotRule(cmd); d.Exit != 0 && !env.Off["pii"] && !env.observed(d) {
		return d
	}
	// Claude Code settings files: the user confirms each model write (settingsguard.go).
	if d := settingsGuard(env, cmd); d.Ask {
		return d
	}
	// A sweeping git command that would take in another live session's uncommitted change.
	if !env.Off["sweep"] {
		if cmds, ok := parseShell(cmd); ok {
			if d := sweepGuard(env, cmds); d.Ask && !env.observed(d) {
				return d
			}
		}
	}
	// Destructive git verbs: the user confirms each one.
	var rule, what string
	if cmds, ok := parseShell(cmd); ok {
		rule, what = gitDestructive(cmds, cmd, env.Cwd, env.Home)
	} else {
		rule, what = gitDestructiveText(cmd)
	}
	if g := askDecision(rule, what); rule != "" && !env.Off["git"] && !env.observed(g) {
		return g
	}
	// Git commands that skip hooks or signing: the same confirmation, the same family.
	if !env.Off["git"] {
		var bRule, bWhat string
		if cmds, ok := parseShell(cmd); ok {
			bRule, bWhat = gitHookBypass(cmds, env.Cwd)
		} else {
			bRule, bWhat = gitHookBypassText(cmd, env.Cwd)
		}
		if bRule != "" {
			return decision{Ask: true, Rule: bRule,
				Msg: "ASK: " + bWhat + ". A failing hook or a signing error is the repository's own check; fix the cause, or confirm with the user before skipping it."}
		}
	}
	// Code that comes off the network and runs unread: the user confirms (downloadexec.go).
	if d := downloadExecRule(cmd); d.Ask {
		return d
	}
	// terraform destroy, aws s3 rm --recursive, find -delete: the user confirms (destructiveask.go).
	if d := destructiveAsk(cmd, env.Home); d.Ask {
		return d
	}
	// A computed command name with destructive arguments ("$c" -rf ~): the user confirms.
	if d := dynamicCommand(cmd, env.Home); d.Ask {
		return d
	}
	// Computed code piped into a shell (./gen | sh): the user confirms.
	if d := opaqueShell(cmd); d.Ask {
		return d
	}
	// A repository made public can be copied before it is made private again: the user confirms.
	if d := publicRepoRule(cmd); d.Ask {
		return d
	}
	// Python reading raw client data prints it unmasked: Claude is sent to duckdb, then the user confirms.
	if d := rawClientDataRule(cmd); d.Ask && !env.Off["raw-client-data"] && !env.observed(d) {
		return rawClientDataOnce(env, cmd, d)
	}
	// Secret files: masked reads, the user confirms anything else (secretguard.go).
	d := secretFileRule(env, cmd)
	if d.Ask {
		return d
	}
	// Data leaving the machine: the user confirms PII, secrets and payloads the guard can't read (egressguard.go).
	if e := egressRule(env, cmd); (e.Ask || e.Exit == 2) && !env.Off["egress"] && !env.observed(e) {
		return e
	}
	// Warnings that Claude can actually read: exit 0 + additionalContext.
	s := slowOpRule(env, cmd)
	if d.Context == "" {
		return s
	}
	if s.Context != "" {
		d.Context += "\n\n" + s.Context
	}
	return d
}

// emitAsk prints a permissionDecision "ask" reply: Claude Code shows the reason and prompts.
func emitAsk(w io.Writer, event, reason string) {
	type hookOut struct {
		HookEventName            string `json:"hookEventName"`
		PermissionDecision       string `json:"permissionDecision"`
		PermissionDecisionReason string `json:"permissionDecisionReason"`
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	enc.Encode(struct {
		HookSpecificOutput hookOut `json:"hookSpecificOutput"`
	}{hookOut{event, "ask", reason}})
}

// emitContext prints an additionalContext reply: model-visible, shown next to the tool
// result, never blocks.
func emitContext(w io.Writer, event, msg string) {
	type hookOut struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	enc.Encode(struct {
		HookSpecificOutput hookOut `json:"hookSpecificOutput"`
	}{hookOut{event, msg}})
}

// unreadableInputMsg answers a call whose input the guard cannot read. It never quotes the
// input, which can hold secrets.
const unreadableInputMsg = "BLOCKED: guardrails could not read the hook input for this tool call, so it was not checked and is blocked. " +
	"Update the plugin (claude plugin update guardrails@broodhall) and start a new session. " +
	"To turn guardrails off, the user can run claude plugin disable guardrails@broodhall in a terminal and start a new session."

// blockUnreadable refuses a call that could not be checked. Like the core blocks it has no
// switch, and fail_open does not apply: that option is for a missing binary.
func blockUnreadable(session string, stderr io.Writer) int {
	logGuardEvent(session, "block", "unreadable-input")
	fmt.Fprintln(stderr, unreadableInputMsg)
	return 2
}

// hookInput is what pre-tool-use reads from the hook's JSON.
type hookInput struct {
	Skill     bool // a PreSkillShellCommand event
	SessionID string
	ToolUseID string
	Cwd       string
	ToolName  string
	Subagent  bool
	Command   string         // Bash and Monitor
	WSURL     string         // a Monitor WebSocket watch
	Args      map[string]any // the whole tool_input
}

// jsonString is m[key] when it holds a string.
func jsonString(m map[string]json.RawMessage, key string) (string, bool) {
	var s *string
	if json.Unmarshal(m[key], &s) != nil || s == nil {
		return "", false
	}
	return *s, true
}

// jsonSet reports whether m[key] is there and not null.
func jsonSet(m map[string]json.RawMessage, key string) bool {
	v, ok := m[key]
	return ok && string(v) != "null"
}

// readHookInput reads the fields the guard uses, one at a time, so an odd type in a field a
// tool's rules do not read changes nothing. ok is false when the input is not a JSON object or
// a field those rules need is missing or has another type; SessionID is still set if readable.
func readHookInput(data []byte) (in hookInput, ok bool) {
	var top, input map[string]json.RawMessage
	if json.Unmarshal(data, &top) != nil {
		return in, false
	}
	in.SessionID, _ = jsonString(top, "session_id")
	in.ToolUseID, _ = jsonString(top, "tool_use_id")
	in.Cwd, _ = jsonString(top, "cwd")
	agent, _ := jsonString(top, "agent_id")
	agent2, _ := jsonString(top, "agentId")
	in.Subagent = agent != "" || agent2 != ""
	event, _ := jsonString(top, "hook_event_name")
	in.Skill = event == "PreSkillShellCommand"
	in.ToolName, _ = jsonString(top, "tool_name")
	if in.ToolName == "" || json.Unmarshal(top["tool_input"], &input) != nil || input == nil {
		return in, false
	}
	// A number too big for a float64 is skipped with an error; the other values still decode.
	json.Unmarshal(top["tool_input"], &in.Args)

	need := func(key string) bool {
		_, ok := jsonString(input, key)
		return ok
	}
	switch in.ToolName {
	case "Bash":
		in.Command, ok = jsonString(input, "command")
		return in, ok
	case "Monitor": // a command, or else a WebSocket watch
		var isCmd bool
		in.Command, isCmd = jsonString(input, "command")
		if !isCmd && jsonSet(input, "command") {
			return in, false
		}
		if in.Command != "" {
			return in, true
		}
		if !jsonSet(input, "ws") {
			return in, isCmd
		}
		var ws map[string]json.RawMessage
		if json.Unmarshal(input["ws"], &ws) != nil {
			return in, false
		}
		in.WSURL, ok = jsonString(ws, "url")
		return in, ok
	case "Read", "Edit", "Write", "MultiEdit":
		return in, need("file_path")
	case "NotebookEdit":
		return in, need("notebook_path")
	case "WebFetch":
		return in, need("url")
	case "WebSearch":
		return in, need("query")
	}
	return in, true // other tools: every value in tool_input is scanned, whatever its type
}

func preToolUse(args []string) int {
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return blockUnreadable("", os.Stderr)
	}
	self, _ := os.Executable()
	return preToolUseRun(data, self, rtkHook, os.Stdout, os.Stderr)
}

// preToolUseRun is the whole hook. It is also the only Bash rewriter: Claude Code runs the
// PreToolUse hooks in parallel on the original input and keeps the updatedInput of whichever
// finishes last (measured on 2.1.311), so this hook runs `rtk hook claude` itself instead of
// racing it, and SQL clients get the PII wrap rather than rtk's rewrite.
func preToolUseRun(data []byte, self string, rtk func([]byte) ([]byte, []byte, int), stdout, stderr io.Writer) int {
	in, ok := readHookInput(data)
	if !ok {
		return blockUnreadable(in.SessionID, stderr)
	}
	home, _ := os.UserHomeDir()
	xdg := os.Getenv("XDG_CONFIG_HOME")
	off := guardsOff(settingEnv("OFF"))
	observe := observeOn(settingEnv("OBSERVE"))
	// Monitor runs a shell command like Bash does. PreSkillShellCommand is the command a
	// skill injects as it loads: it arrives as Bash, and can be refused but never changed.
	monitor := in.ToolName == "Monitor" && in.Command != ""
	skill := in.Skill
	if in.ToolName != "Bash" && !monitor {
		if d, ok := rulesFileToolDeny(in.ToolName, in.Args, in.Cwd, home, xdg); ok && !off["pii"] {
			if observe {
				logGuardEvent(in.SessionID, wouldKind(d), d.Rule)
				emitContext(stdout, "PreToolUse", observeNote([]decision{d}))
				return 0
			}
			logGuardEvent(in.SessionID, "block", d.Rule)
			fmt.Fprintln(stderr, d.Msg)
			return d.Exit
		}
		if d, ok := settingsFileToolDecision(in.ToolName, in.Args, in.Cwd, home); ok {
			recordAsk(in.SessionID, in.ToolUseID, d.Rule)
			emitAsk(stdout, "PreToolUse", d.Msg)
			return 0
		}
		if d, ok := secretFileToolDecision(in.ToolName, in.Args, in.Cwd, home, xdg); ok {
			if d.Ask {
				recordAsk(in.SessionID, in.ToolUseID, d.Rule)
				emitAsk(stdout, "PreToolUse", d.Msg)
			} else {
				logGuardEvent(in.SessionID, "block", d.Rule)
				fmt.Fprintln(stderr, d.Msg)
			}
			return d.Exit
		}
		d, ok := egressToolDecision(in.ToolName, in.Args, in.Cwd)
		if in.WSURL != "" {
			d, ok = egressScan(in.WSURL, "the Monitor WebSocket url"), true
		}
		if ok && d.Ask && !off["egress"] {
			if observe && !enforcedAlways[d.Rule] {
				logGuardEvent(in.SessionID, wouldKind(d), d.Rule)
				emitContext(stdout, "PreToolUse", observeNote([]decision{d}))
				return 0
			}
			recordAsk(in.SessionID, in.ToolUseID, d.Rule)
			emitAsk(stdout, "PreToolUse", d.Msg)
			return 0
		}
		// Allowed: add what memory knows about the file. "" leaves the hook silent.
		if t := memdToolLookup(in.ToolName, in.Args, in.Cwd, in.Subagent); t != "" {
			emitContext(stdout, "PreToolUse", t)
		}
		return 0
	}
	env := &guardEnv{Now: time.Now(), Session: in.SessionID, Cwd: in.Cwd, Home: home, Self: self, XDGConfig: xdg, State: newFileState(in.SessionID), GitUnpushed: gitUnpushed, Off: off, Observe: observe,
		OtherEdits: func(self string, now time.Time) []otherSession { return liveOtherSessions(self, now, sweepWindow) }, GitStatus: gitStatusOf}
	d := decide(env, in.Command)
	switch {
	case d.Ask:
		if skill { // an ask refuses a skill's command: nothing is left pending
			logGuardEvent(in.SessionID, "block", d.Rule)
			emitAsk(stdout, "PreToolUse", d.Msg)
			return d.Exit
		}
		recordAsk(in.SessionID, in.ToolUseID, d.Rule)
		// An approved ask runs the command, so it is masked like any other: one command can
		// ask for one part and print a secret or client data in another.
		if cmd, masked, pii := maskCommand(env, in.Command, self, off); masked || pii {
			logMasks(in.SessionID, masked, pii)
			note := ""
			if masked {
				note = secretMaskNote
			}
			emitAskRewrite(stdout, data, cmd, d.Msg, note)
			return d.Exit
		}
		emitAsk(stdout, "PreToolUse", d.Msg)
		return d.Exit
	case d.Exit != 0:
		logGuardEvent(in.SessionID, "block", d.Rule)
		fmt.Fprintln(stderr, d.Msg)
		return d.Exit
	}
	// The call runs: only now do the observed decisions count.
	for _, w := range env.Would {
		logGuardEvent(in.SessionID, wouldKind(w), w.Rule)
	}
	// The mask note is part of the mask, not a nudge.
	if d.Context != "" && d.Rule != "secret-file:mask" {
		logGuardEvent(in.SessionID, "nudge", d.Rule)
	}
	ctxOut := d.Context
	if note := observeNote(env.Would); note != "" {
		if ctxOut != "" {
			ctxOut = note + "\n\n" + ctxOut
		} else {
			ctxOut = note
		}
	}
	if memdShellLookup() {
		if t := memdToolLookup("Bash", in.Args, in.Cwd, in.Subagent); t != "" {
			if ctxOut != "" {
				ctxOut += "\n\n"
			}
			ctxOut += t
		}
	}
	cmd, masked, pii := maskCommand(env, in.Command, self, off)
	if skill && (pii || masked) {
		logGuardEvent(in.SessionID, "block", "skill-shell:unmaskable")
		fmt.Fprintln(stderr, skillMaskMsg)
		return 2
	}
	if pii || masked {
		logMasks(in.SessionID, masked, pii)
		emitRewrite(stdout, data, cmd, ctxOut)
		return 0
	}
	// A command that retargets git (-C, --git-dir, --work-tree) stays as typed: rtk's
	// `rtk git -C ...` wrapper would hide the target from guards that look for it.
	var out, errOut []byte
	var code int
	// A skill's command cannot be rewritten, and rtk's condensed output would hold back a
	// Monitor command's lines, so neither goes to rtk.
	if !monitor && !skill && !gitRetargets(in.Command) {
		out, errOut, code = rtk(data)
	}
	stderr.Write(errOut) // exit 2: rtk's denial; exit 0: a note such as rtk missing
	if code == 2 {
		return 2
	}
	if out = bytes.TrimSpace(out); len(out) > 0 {
		stdout.Write(withContext(out, ctxOut))
		io.WriteString(stdout, "\n")
		return 0
	}
	if ctxOut != "" {
		emitContext(stdout, "PreToolUse", ctxOut)
	}
	return 0
}

// maskCommand is cmd with its secret-file readers and SQL clients run through the redactor.
func maskCommand(env *guardEnv, cmd, self string, off map[string]bool) (out string, secrets, pii bool) {
	out, secrets = secretRewrite(env, cmd, self)
	if !secrets {
		out = cmd
	}
	if wrapped, ok := piiRewrite(out, self); ok && !off["pii"] {
		return wrapped, secrets, true
	}
	return out, secrets, false
}

func logMasks(session string, secrets, pii bool) {
	if secrets {
		logGuardEvent(session, "mask", "secret-mask")
	}
	if pii {
		logGuardEvent(session, "mask", "pii-wrap")
	}
}

// emitAskRewrite asks about the masked command: Claude Code shows it and runs it if approved.
func emitAskRewrite(w io.Writer, data []byte, cmd, reason, context string) {
	var b bytes.Buffer
	emitRewrite(&b, data, cmd, context)
	var out map[string]map[string]any
	d := json.NewDecoder(&b)
	d.UseNumber()
	d.Decode(&out)
	out["hookSpecificOutput"]["permissionDecision"] = "ask"
	out["hookSpecificOutput"]["permissionDecisionReason"] = reason
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(out)
}

// emitRewrite replaces the command and keeps the other tool_input fields (description,
// timeout, run_in_background). No permissionDecision: the user's rules judge the new command.
func emitRewrite(w io.Writer, data []byte, cmd, context string) {
	var in struct {
		ToolInput map[string]any `json:"tool_input"`
	}
	json.Unmarshal(data, &in)
	in.ToolInput["command"] = cmd
	hso := map[string]any{"hookEventName": "PreToolUse", "updatedInput": in.ToolInput}
	if context != "" {
		hso["additionalContext"] = context
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(map[string]any{"hookSpecificOutput": hso})
}

// withContext adds the guard's additionalContext to rtk's reply; rtk's reply is kept as is
// when there is none or it is not the JSON expected.
func withContext(rtkOut []byte, context string) []byte {
	if context == "" {
		return rtkOut
	}
	var r map[string]map[string]any
	if json.Unmarshal(rtkOut, &r) != nil || r["hookSpecificOutput"] == nil {
		return rtkOut
	}
	r["hookSpecificOutput"]["additionalContext"] = context
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(r)
	return bytes.TrimSpace(b.Bytes())
}
