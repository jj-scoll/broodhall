package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func compactPayload(session, trigger string) string {
	return fmt.Sprintf(`{"session_id":%q,"trigger":%q}`, session, trigger)
}

func TestCompactGuardBlocksFirstManualCompactAfterOne(t *testing.T) {
	gateEnv(t)
	// First compaction of the session, manual or auto, is never blocked.
	if code, _, _ := runHook(t, compactGuard, compactPayload("s1", "manual")); code != 0 {
		t.Fatalf("first manual compact: exit %d, want 0", code)
	}
	// An auto-compact after that is never blocked either.
	if code, _, _ := runHook(t, compactGuard, compactPayload("s1", "auto")); code != 0 {
		t.Fatalf("auto compact: exit %d, want 0", code)
	}
	// The next manual compact is blocked once, with a pointer at the handoff skill.
	code, _, stderr := runHook(t, compactGuard, compactPayload("s1", "manual"))
	if code != 2 {
		t.Fatalf("third compact: exit %d, want 2", code)
	}
	for _, want := range []string{"memory:handoff", "/clear", "/compact again"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %s", want, stderr)
		}
	}
	// Asking again goes through.
	if code, _, _ := runHook(t, compactGuard, compactPayload("s1", "manual")); code != 0 {
		t.Errorf("repeat manual compact: exit %d, want 0", code)
	}
	// Another session starts from zero.
	if code, _, _ := runHook(t, compactGuard, compactPayload("s2", "manual")); code != 0 {
		t.Errorf("fresh session: exit %d, want 0", code)
	}
}

func TestCompactGuardNeverBlocksAuto(t *testing.T) {
	gateEnv(t)
	for i := 0; i < 3; i++ {
		if code, _, _ := runHook(t, compactGuard, compactPayload("s", "auto")); code != 0 {
			t.Fatalf("auto compact %d: exit %d, want 0", i, code)
		}
	}
}

func TestCompactGuardRearmsTheGate(t *testing.T) {
	gateEnv(t)
	tr := writeTranscript(t, usageLine(250_000))
	if _, out, _ := runHook(t, gate, stopPayload("s", tr, false)); out == "" {
		t.Fatal("gate did not fire")
	}
	if _, out, _ := runHook(t, gate, stopPayload("s", tr, false)); out != "" {
		t.Fatal("gate fired twice before a compaction")
	}
	runHook(t, compactGuard, compactPayload("s", "auto"))
	if _, out, _ := runHook(t, gate, stopPayload("s", tr, false)); out == "" {
		t.Error("gate did not re-arm after a compaction")
	}
}

func TestCompactGuardIgnoresBadInput(t *testing.T) {
	gateEnv(t)
	for _, in := range []string{"not json", compactPayload("../evil", "manual"), compactPayload("", "manual")} {
		if code, _, _ := runHook(t, compactGuard, in); code != 0 {
			t.Errorf("input %q: exit %d, want 0", in, code)
		}
	}
	// Nothing was written for them.
	if entries, _ := os.ReadDir(filepath.Join(os.Getenv("HANDOFF_STATE_DIR"), "claude-handoff")); len(entries) != 0 {
		t.Errorf("state written for bad input: %v", entries)
	}
}

func TestCompactGuardCountFileTolerance(t *testing.T) {
	gateEnv(t)
	dir := filepath.Join(os.Getenv("HANDOFF_STATE_DIR"), "claude-handoff")
	os.MkdirAll(dir, 0o755)
	// A garbled counter reads as zero, so a manual compact is allowed.
	os.WriteFile(filepath.Join(dir, "s.compacts"), []byte("banana\n"), 0o644)
	if code, _, _ := runHook(t, compactGuard, compactPayload("s", "manual")); code != 0 {
		t.Errorf("garbled counter: exit %d, want 0", code)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "s.compacts")); string(b) != "1\n" {
		t.Errorf("counter = %q, want 1", b)
	}
}

func TestCompactGuardForgetsReadDedupLedger(t *testing.T) {
	gateEnv(t)
	session := "compact-readdedup-test"
	ledger := "/tmp/claude-readcache-" + session
	t.Cleanup(func() { os.Remove(ledger) })
	file := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(file, []byte("hello\n"), 0o644)
	read := fmt.Sprintf(`{"session_id":%q,"tool_name":"Read","cwd":%q,"tool_input":{"file_path":%q}}`, session, filepath.Dir(file), file)

	runHook(t, readDedup, read)
	if _, out, _ := runHook(t, readDedup, read); !strings.Contains(out, "already read") {
		t.Fatalf("setup: second read gave no nudge: %q", out)
	}

	// A blocked manual compact does not compact, so the ledger stays.
	runHook(t, compactGuard, compactPayload(session, "auto"))
	runHook(t, readDedup, read)
	if code, _, _ := runHook(t, compactGuard, compactPayload(session, "manual")); code != 2 {
		t.Fatalf("manual compact: exit %d, want 2", code)
	}
	if _, err := os.Stat(ledger); err != nil {
		t.Error("blocked compact removed the read ledger")
	}

	// A compaction that goes through leaves the conversation without the earlier read.
	runHook(t, compactGuard, compactPayload(session, "auto"))
	runHook(t, readDedup, read)
	if _, out, _ := runHook(t, readDedup, read); !strings.Contains(out, "already read") {
		t.Fatalf("read after compaction should record again, then nudge: %q", out)
	}
	runHook(t, compactGuard, compactPayload(session, "auto"))
	if _, out, _ := runHook(t, readDedup, read); strings.Contains(out, "already read") {
		t.Errorf("nudge after compaction: %q", out)
	}
}

func TestReadDedupSkipsUnsafeSessionIDs(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(file, []byte("hello\n"), 0o644)
	tests := []struct{ name, session, ledger string }{
		{"slash", "../tmp/rd-x", "/tmp/claude-readcache-../tmp/rd-x"},
		{"dotdot", "..", "/tmp/claude-readcache-.."},
		{"underscore", "ver_under_1", "/tmp/claude-readcache-ver_under_1"},
		{"missing", "", "/tmp/claude-readcache-nosession"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			os.Remove(tt.ledger)
			t.Cleanup(func() { os.Remove(tt.ledger) })
			sid := ""
			if tt.session != "" {
				sid = fmt.Sprintf(`"session_id":%q,`, tt.session)
			}
			read := fmt.Sprintf(`{%s"tool_name":"Read","cwd":%q,"tool_input":{"file_path":%q}}`, sid, filepath.Dir(file), file)
			for i := 0; i < 2; i++ {
				if code, out, _ := runHook(t, readDedup, read); code != 0 || out != "" {
					t.Fatalf("read %d: exit %d, output %q; want silent", i, code, out)
				}
			}
			if _, err := os.Stat(tt.ledger); err == nil {
				t.Errorf("ledger %s was written", tt.ledger)
			}
		})
	}
}

func TestReadDedupUUIDSessionClearedByCompaction(t *testing.T) {
	gateEnv(t)
	session := "7c04244b-7e74-4b7f-91cd-632add8d565b"
	t.Cleanup(func() { os.Remove(readCachePath(session)) })
	file := filepath.Join(t.TempDir(), "f.txt")
	os.WriteFile(file, []byte("hello\n"), 0o644)
	read := fmt.Sprintf(`{"session_id":%q,"tool_name":"Read","cwd":%q,"tool_input":{"file_path":%q}}`, session, filepath.Dir(file), file)
	runHook(t, readDedup, read)
	if _, out, _ := runHook(t, readDedup, read); !strings.Contains(out, "already read") {
		t.Fatalf("no nudge for a UUID session: %q", out)
	}
	runHook(t, compactGuard, compactPayload(session, "auto"))
	if _, out, _ := runHook(t, readDedup, read); out != "" {
		t.Errorf("nudge after compaction: %q", out)
	}
}

// A compaction window set by /autocompact, a setting or a flag is invisible to gate, so the
// miss is what gets reported: an automatic compaction below the threshold in a session gate
// never fired in. The text waits for the receipt.
func TestCompactGuardReportsACompactionBeforeTheGate(t *testing.T) {
	payload := func(trigger, transcript, agent string) string {
		b, _ := json.Marshal(map[string]any{"session_id": "s", "trigger": trigger, "transcript_path": transcript, "agent_id": agent})
		return string(b)
	}
	told := func(t *testing.T) string {
		t.Helper()
		_, out, _ := runHook(t, receipt, `{"hook_event_name":"Stop","session_id":"s"}`)
		return out
	}
	t.Run("says it once", func(t *testing.T) {
		gateEnv(t)
		tr := writeTranscript(t, usageLine(160_000))
		if code, out, errOut := runHook(t, compactGuard, payload("auto", tr, "")); code != 0 || out != "" || errOut != "" {
			t.Fatalf("auto compact: exit %d stdout %q stderr %q, want a silent 0", code, out, errOut)
		}
		out := told(t)
		for _, want := range []string{"160000 tokens", "240000", "handoff_tokens"} {
			if !strings.Contains(out, want) {
				t.Errorf("receipt %q lacks %q", out, want)
			}
		}
		runHook(t, compactGuard, payload("auto", tr, ""))
		if out := told(t); out != "" {
			t.Errorf("second compaction: want silence, got %q", out)
		}
	})
	quiet := []struct {
		name, trigger, agent string
		tokens               int
		env                  string // HANDOFF_TOKENS
	}{
		{"manual", "manual", "", 160_000, ""},
		{"a subagent compacting", "auto", "a1", 160_000, ""},
		{"at or past the threshold: one long turn", "auto", "", 250_000, ""},
		{"a lowered threshold already covers it", "auto", "", 160_000, "150000"},
	}
	for _, tt := range quiet {
		t.Run(tt.name, func(t *testing.T) {
			gateEnv(t)
			t.Setenv("HANDOFF_TOKENS", tt.env)
			runHook(t, compactGuard, payload(tt.trigger, writeTranscript(t, usageLine(tt.tokens)), tt.agent))
			if out := told(t); out != "" {
				t.Errorf("want silence, got %q", out)
			}
		})
	}
	t.Run("no transcript", func(t *testing.T) {
		gateEnv(t)
		runHook(t, compactGuard, payload("auto", filepath.Join(t.TempDir(), "none.jsonl"), ""))
		if out := told(t); out != "" {
			t.Errorf("want silence, got %q", out)
		}
	})
	// An API error is written as a <synthetic> assistant entry whose usage is all zeros.
	t.Run("zero usage entries are skipped", func(t *testing.T) {
		gateEnv(t)
		runHook(t, compactGuard, payload("auto", writeTranscript(t, usageLine(160_000), usageLine(0)), ""))
		if out := told(t); !strings.Contains(out, "160000 tokens") {
			t.Errorf("receipt %q, want the last real usage", out)
		}
	})
	t.Run("only zero usage", func(t *testing.T) {
		gateEnv(t)
		runHook(t, compactGuard, payload("auto", writeTranscript(t, usageLine(0)), ""))
		if out := told(t); out != "" {
			t.Errorf("want silence, got %q", out)
		}
	})
	// Gated once, compacted, and compacted again before the next gate: the gate works.
	t.Run("gated earlier in the session", func(t *testing.T) {
		gateEnv(t)
		if _, out, _ := runHook(t, gate, stopPayload("s", writeTranscript(t, usageLine(250_000)), false)); out == "" {
			t.Fatal("gate did not fire")
		}
		small := writeTranscript(t, usageLine(160_000))
		runHook(t, compactGuard, payload("auto", small, ""))
		runHook(t, compactGuard, payload("auto", small, ""))
		if out := told(t); out != "" {
			t.Errorf("want silence, got %q", out)
		}
	})
}
