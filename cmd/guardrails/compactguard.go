package main

// compact-guard (PreCompact hook): block the first manual /compact once a session has
// already compacted (manual or auto), pointing at the memory plugin's handoff skill and
// /clear instead. Running /compact again goes through. Auto-compact is never blocked:
// blocking one that recovers from a context-limit error fails the request.
//
// Each compaction also re-arms gate (removes its once-per-session mark), so a session that
// keeps going writes a fresh handoff before its next compaction. It also deletes the
// session's read-dedup ledger, since the compacted conversation no longer holds those reads.
//
// The compaction window can be set in ways gate cannot read (/autocompact, settings, a
// flag). So the miss is reported instead: once, for an automatic compaction below the
// threshold in a session gate never fired in.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func compactGuard(args []string) int {
	var in struct {
		SessionID  string `json:"session_id"`
		Trigger    string `json:"trigger"`
		Transcript string `json:"transcript_path"`
		AgentID    string `json:"agent_id"`
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil || json.Unmarshal(data, &in) != nil || !safeSession.MatchString(in.SessionID) {
		return 0
	}
	state := stateDir()
	countFile := filepath.Join(state, in.SessionID+".compacts")
	blocked := filepath.Join(state, in.SessionID+".compact-blocked")
	os.MkdirAll(state, 0o755)

	// Anything but digits counts as 0.
	var count int64
	if b, err := os.ReadFile(countFile); err == nil {
		if s := strings.TrimRight(string(b), "\n"); digits.MatchString(s) {
			count, _ = strconv.ParseInt(s, 10, 64)
		}
	}

	if in.Trigger == "manual" && count >= 1 && !exists(blocked) {
		touch(blocked)
		fmt.Fprintln(os.Stderr, "This session has already compacted once; compacting again degrades context further. Run /memory:handoff, then /clear (the new session shows the handoff at its start). Run /compact again to compact anyway.")
		return 2
	}

	os.WriteFile(countFile, []byte(strconv.FormatInt(count+1, 10)+"\n"), 0o644)
	// .gated outlives the re-arm below, so a session gate has worked in is never reported.
	mark, gated := filepath.Join(state, in.SessionID+".gate"), filepath.Join(state, in.SessionID+".gated")
	if exists(mark) {
		touch(gated)
	} else if in.Trigger == "auto" && in.AgentID == "" && !exists(gated) {
		reportMissedGate(state, in.SessionID, in.Transcript)
	}
	os.Remove(mark)
	// Claude is about to lose its earlier reads, so read-dedup must not claim them.
	os.Remove(readCachePath(in.SessionID))
	return 0
}

// reportMissedGate queues the once-per-session notice. At or past the threshold it says
// nothing: the context crossed it within one turn, so no Stop saw it.
func reportMissedGate(state, session, transcript string) {
	told := filepath.Join(state, session+".gate-missed")
	tokens, found := lastContextTokens(transcript)
	threshold := handoffThreshold()
	if !found || tokens >= threshold || exists(told) || touch(told) != nil {
		return
	}
	queueNotice(session, fmt.Sprintf("handoff gate: Claude Code compacted this session at about %d tokens, before the handoff threshold of %d, so no handoff was written. To get one first, raise the compaction window or set the guardrails handoff_tokens option below it.", tokens, threshold))
}
