package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Fixtures are synthetic.

func exclCapture(t *testing.T, off, names []string) {
	t.Helper()
	old := captureCfg
	t.Cleanup(func() { captureCfg = old })
	captureCfg = captureSettings{Tools: true, Home: "/home/u", ExcludeDirs: off, NamesOnlyDirs: names}
}

// exclTurn is one whole turn in cwd: prompt, tool call, result and a closing reply with usage.
func exclTurn(sess, cwd, tag string, sec int) string {
	ts := func(n int) string { return tailTS(10, 0, sec+n) }
	return fmt.Sprintf(`{"type":"user","uuid":"u%[1]s","sessionId":%[2]q,"cwd":%[3]q,"entrypoint":"cli","timestamp":%[4]q,"message":{"role":"user","content":"prompt %[1]s"}}`, tag, sess, cwd, ts(0)) + "\n" +
		fmt.Sprintf(`{"type":"assistant","uuid":"a%[1]s","sessionId":%[2]q,"cwd":%[3]q,"entrypoint":"cli","timestamp":%[4]q,"message":{"role":"assistant","content":[{"type":"tool_use","id":"tool%[1]s","name":"Bash","input":{"command":"echo %[1]s"}}]}}`, tag, sess, cwd, ts(1)) + "\n" +
		fmt.Sprintf(`{"type":"user","sessionId":%[2]q,"cwd":%[3]q,"entrypoint":"cli","timestamp":%[4]q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool%[1]s","content":"out %[1]s"}]}}`, tag, sess, cwd, ts(2)) + "\n" +
		fmt.Sprintf(`{"type":"assistant","uuid":"r%[1]s","sessionId":%[2]q,"cwd":%[3]q,"entrypoint":"cli","timestamp":%[4]q,"message":{"id":"msg%[1]s","role":"assistant","model":"claude-opus-5","stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5},"content":[{"type":"text","text":"reply %[1]s"}]}}`, tag, sess, cwd, ts(3)) + "\n"
}

// exclStored is every place a turn's text, project or counts can land, as "table=n" for the
// tables that are not empty.
func exclStored(t *testing.T, db *sql.DB) string {
	t.Helper()
	var out []string
	for _, tbl := range []string{"sessions", "prompts", "tool_uses", "replies", "queue", "summary_requests", "api_usage", "summaries", "observations", "work_state", "project_aliases"} {
		if n := tailCount(t, db, "SELECT count(*) FROM "+tbl); n > 0 {
			out = append(out, fmt.Sprintf("%s=%d", tbl, n))
		}
	}
	return strings.Join(out, " ")
}

func exclPrompts(t *testing.T, db *sql.DB) string {
	t.Helper()
	var s sql.NullString
	if err := db.QueryRow(`SELECT string_agg(text, ',' ORDER BY text) FROM prompts`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s.String
}

func TestMemdExcludedDirStoresNothing(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.MkdirAll(filepath.Join(real, "clients", "acme"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		dir, cwd string
		off      bool
	}{
		"the directory":                {"/work/private", "/work/private", true},
		"under it":                     {"/work/private", "/work/private/a/b", true},
		"trailing slash on cwd":        {"/work/private", "/work/private/", true},
		"same prefix":                  {"/work/private", "/work/privateer", false},
		"symlinked cwd":                {filepath.Join(real, "clients"), filepath.Join(link, "clients", "acme"), true},
		"symlinked setting":            {filepath.Join(link, "clients"), filepath.Join(real, "clients", "acme"), true},
		"symlinked, directory removed": {filepath.Join(real, "clients"), filepath.Join(link, "clients", "gone"), true},
	} {
		t.Run(name, func(t *testing.T) {
			exclCapture(t, []string{tc.dir}, nil)
			e := newTailEnv(t, "")
			tailAppend(t, e.path("s.jsonl"), exclTurn("s", tc.cwd, "A", 0))
			tailScan(t, e.tailer())
			if got := exclStored(t, e.db); (got == "") != tc.off {
				t.Errorf("stored %q, want off=%v", got, tc.off)
			}
		})
	}
}

func TestMemdNamesOnlyDirKeepsPrompts(t *testing.T) {
	exclCapture(t, nil, []string{"/work/private"})
	e := newTailEnv(t, "")
	tailAppend(t, e.path("s.jsonl"), exclTurn("s", "/work/private", "A", 0))
	tailScan(t, e.tailer())
	if got := exclPrompts(t, e.db); got != "prompt A" {
		t.Errorf("prompts = %q", got)
	}
	if n := tailCount(t, e.db, `SELECT count(*) FROM tool_uses WHERE tool_name = 'Bash' AND coalesce(input,'') = '' AND coalesce(output,'') = ''`); n != 1 {
		t.Errorf("name-only tool rows = %d, want 1", n)
	}
	if n := tailCount(t, e.db, `SELECT count(*) FROM queue`); n != 0 {
		t.Errorf("queued = %d, want 0", n)
	}
}

// A session that enters an excluded directory stores nothing from then on, also after it
// leaves, across batches, daemon restarts and a file the tailer had skipped as old.
func TestMemdExcludedSessionStaysOff(t *testing.T) {
	exclCapture(t, []string{"/work/private"}, nil)
	t.Run("changes directory partway", func(t *testing.T) {
		e := newTailEnv(t, "")
		tl := e.tailer()
		p := e.path("s.jsonl")
		tailAppend(t, p, exclTurn("s", "/work/app", "A", 0))
		tailScan(t, tl)
		tailAppend(t, p, exclTurn("s", "/work/private", "B", 10))
		tailScan(t, tl)
		tailAppend(t, p, exclTurn("s", "/work/app", "C", 20))
		tailScan(t, tl)
		if got := exclPrompts(t, e.db); got != "prompt A" {
			t.Errorf("prompts = %q, want only prompt A", got)
		}
	})
	t.Run("result arrives from an excluded directory", func(t *testing.T) {
		e := newTailEnv(t, "")
		turn := strings.SplitAfter(exclTurn("s", "/work/app", "A", 0), "\n")
		turn[2] = strings.Replace(turn[2], "/work/app", "/work/private", 1)
		tailAppend(t, e.path("s.jsonl"), strings.Join(turn, ""))
		tailScan(t, e.tailer())
		if n := tailCount(t, e.db, `SELECT count(*) FROM tool_uses`); n != 0 {
			t.Errorf("tool rows = %d, want 0", n)
		}
	})
	t.Run("daemon restart", func(t *testing.T) {
		e := newTailEnv(t, "")
		p := e.path("s.jsonl")
		tailAppend(t, p, exclTurn("s", "/work/private", "A", 0))
		tailScan(t, e.tailer())
		tailAppend(t, p, exclTurn("s", "/work/app", "B", 10))
		tailScan(t, e.tailer())
		if got := exclStored(t, e.db); got != "" {
			t.Errorf("stored %q, want nothing", got)
		}
	})
	t.Run("old file the tailer skipped", func(t *testing.T) {
		e := newTailEnv(t, "")
		p := e.path("s.jsonl")
		impOld(t, p, exclTurn("s", "/work/private", "A", 0))
		tl := e.tailer()
		tailScan(t, tl)
		tailAppend(t, p, exclTurn("s", "/work/app", "B", 10))
		tailScan(t, tl)
		if got := exclStored(t, e.db); got != "" {
			t.Errorf("stored %q, want nothing", got)
		}
	})
	t.Run("subagent of an excluded session", func(t *testing.T) {
		e := newTailEnv(t, "")
		tailAppend(t, e.path("s.jsonl"), exclTurn("s", "/work/private", "A", 0))
		sub := e.path(filepath.Join("s", "subagents", "agent-1.jsonl"))
		if err := os.MkdirAll(filepath.Dir(sub), 0o755); err != nil {
			t.Fatal(err)
		}
		tailAppend(t, sub, exclTurn("s", "/work/app", "B", 10))
		tailScan(t, e.tailer())
		if got := exclStored(t, e.db); got != "" {
			t.Errorf("stored %q, want nothing", got)
		}
	})
}

func TestMemdExcludedImport(t *testing.T) {
	exclCapture(t, []string{"/work/private"}, nil)
	forbidClaude(t)
	e := newTailEnv(t, "")
	impOld(t, e.path("s.jsonl"), exclTurn("s", "/work/private", "A", 0)+exclTurn("s", "/work/app", "B", 10))
	impOld(t, e.path(filepath.Join("s", "subagents", "agent-1.jsonl")), exclTurn("s", "/work/app", "C", 20))
	runImport(t, e.importer(nil), false)
	if got := exclStored(t, e.db); got != "" {
		t.Errorf("import stored %q, want nothing", got)
	}
	if err := e.tailer().BackfillUsage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := tailCount(t, e.db, `SELECT count(*) FROM api_usage`); n != 0 {
		t.Errorf("usage backfill stored %d rows", n)
	}
}

func TestMemdExcludedCompaction(t *testing.T) {
	exclCapture(t, []string{"/work/private"}, nil)
	db, _ := openTestMemd(t)
	transcript := filepath.Join(t.TempDir(), "s.jsonl")
	tailAppend(t, transcript, exclTurn("s", "/work/private", "A", 0))
	payload := func(cwd, path string) string {
		return fmt.Sprintf(`{"session_id":"s","cwd":%q,"transcript_path":%q,"trigger":"manual","compact_summary":"the client plan"}`, cwd, path)
	}
	for name, in := range map[string]string{
		"excluded cwd":                payload("/work/private", ""),
		"left the excluded directory": payload("/work/app", transcript),
	} {
		spool := t.TempDir()
		if err := memCompactCapture(strings.NewReader(in), spool, time.Now()); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if m, _ := filepath.Glob(filepath.Join(spool, "*")); len(m) != 0 {
			t.Errorf("%s: hook wrote %v", name, m)
		}
		// The raw payload run.sh drops when there is no binary.
		if err := os.WriteFile(filepath.Join(spool, "raw-1.json"), []byte(in), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := drainCompactions(context.Background(), db, spool); err != nil {
			t.Fatal(err)
		}
		if m, _ := filepath.Glob(filepath.Join(spool, "*.json")); len(m) != 0 {
			t.Errorf("%s: drain left %v", name, m)
		}
		if got := exclStored(t, db); got != "" {
			t.Errorf("%s: drain stored %q", name, got)
		}
	}
}

func TestMemdExcludedWriteTools(t *testing.T) {
	exclCapture(t, []string{"/work/private"}, []string{"/work/names"})
	db, _ := openTestMemd(t)
	h := memdHandler(db)
	for tool, body := range map[string]string{
		"work_state_write":      `{"list":"handoff","fields":{"briefing":"the client plan"},"cwd":"/work/private/a"}`,
		"save_memory":           `{"text":"the client plan","cwd":"/work/private"}`,
		"session_start_context": `{"project":"private","cwd":"/work/private"}`,
	} {
		code, out, _ := httpDo(t, h, "POST", "/tool/"+tool, body)
		if tool != "session_start_context" && (code != 400 || !strings.Contains(out, "capture_exclude_dirs")) {
			t.Errorf("%s: %d %q, want a refusal naming the setting", tool, code, out)
		}
	}
	if got := exclStored(t, db); got != "" {
		t.Errorf("stored %q, want nothing", got)
	}
	if code, out, _ := httpDo(t, h, "POST", "/tool/work_state_write", `{"list":"facts","fields":{"k":"v"},"cwd":"/work/names"}`); code != 200 {
		t.Errorf("names-only write: %d %q", code, out)
	}
}

func TestMemdNamesOnlySettings(t *testing.T) {
	t.Setenv("MEMORY_CAPTURE_TOOLS", "")
	t.Setenv("MEMORY_CAPTURE_EXCLUDE_DIRS", "")
	t.Setenv("MEMORY_CAPTURE_NAMES_ONLY_DIRS", "")
	p := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(p, []byte(`{"capture_exclude_dirs":"/a","capture_names_only_dirs":["/b/","rel"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := loadCaptureSettings(p)
	if fmt.Sprint(c.ExcludeDirs, c.NamesOnlyDirs) != "[/a] [/b]" {
		t.Errorf("file = %v %v", c.ExcludeDirs, c.NamesOnlyDirs)
	}
	t.Setenv("MEMORY_CAPTURE_NAMES_ONLY_DIRS", "/c:/d")
	if c = loadCaptureSettings(p); fmt.Sprint(c.ExcludeDirs, c.NamesOnlyDirs) != "[/a] [/c /d]" {
		t.Errorf("env = %v %v", c.ExcludeDirs, c.NamesOnlyDirs)
	}
}

// A directory listed after its work was queued, then a restart: nothing queued for it is sent.
func TestMemdExcludedQueuedWorkIsDropped(t *testing.T) {
	// The transcript alone shows a later move; the session row alone outlives its transcript.
	moved := exclTurn("s", "/work/app", "A", 0) + exclTurn("s", "/work/private", "B", 10)
	for name, turns := range map[string]string{"session cwd, transcript gone": exclTurn("s", "/work/private", "A", 0), "moved in later": moved} {
		t.Run(name, func(t *testing.T) {
			exclCapture(t, nil, nil)
			e := newTailEnv(t, "")
			tailAppend(t, e.path("s.jsonl"), turns)
			tailScan(t, e.tailer())
			if tailCount(t, e.db, "SELECT count(*) FROM queue WHERE state = 'queued'") == 0 || tailCount(t, e.db, "SELECT count(*) FROM summary_requests") != 1 {
				t.Fatalf("nothing queued: %s", exclStored(t, e.db))
			}
			if name != "moved in later" {
				if err := os.Remove(e.path("s.jsonl")); err != nil {
					t.Fatal(err)
				}
			}
			exclCapture(t, []string{"/work/private"}, nil)
			model := newScripted(t, func(int, string) fakeReply { return fakeReply{} })
			it, err := claimNext(e.db, memdNow(), time.Minute)
			if err != nil || it != nil {
				t.Errorf("claimed %+v, %v", it, err)
			}
			if err := summarize(context.Background(), e.db, "s"); err != nil {
				t.Fatal(err)
			}
			if n := model.calls(); n != 0 {
				t.Errorf("model called %d times", n)
			}
			for _, q := range []string{
				"SELECT count(*) FROM queue WHERE state <> 'done' OR reason <> 'excluded'",
				"SELECT count(*) FROM summary_requests WHERE state = 'pending'",
			} {
				if n := tailCount(t, e.db, q); n != 0 {
					t.Errorf("%s = %d", q, n)
				}
			}
		})
	}
}

// A tool call still waiting for its result is forgotten when the session is latched off.
func TestMemdExcludedLatchClearsPendingCalls(t *testing.T) {
	exclCapture(t, []string{"/work/private"}, nil)
	call := strings.Split(exclTurn("s", "/work/app", "A", 0), "\n")[1]
	moved := strings.Split(exclTurn("s", "/work/private", "B", 10), "\n")[0]
	st := &memdFileState{}
	parseMemdLines("/x/s.jsonl", "", [][]byte{[]byte(call)}, st)
	if len(st.Pending) != 1 {
		t.Fatalf("pending = %d", len(st.Pending))
	}
	parseMemdLines("/x/s.jsonl", "", [][]byte{[]byte(moved)}, st)
	if len(st.Pending) != 0 {
		t.Errorf("pending = %d after the latch", len(st.Pending))
	}
}

// Listing a directory also stops the alias row that would name its repository.
func TestMemdExcludedNoProjectAlias(t *testing.T) {
	db, _ := openTestMemd(t)
	repo := filepath.Join(t.TempDir(), "clientrepo")
	for name, text := range map[string]string{
		".git/HEAD":   "ref: refs/heads/main\n",
		".git/config": "[remote \"origin\"]\n\turl = git@example.com:acme/clientrepo.git\n",
	} {
		p := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Join(repo, ".git", "objects"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO sessions (session_id, project, cwd) VALUES ('old', 'clientrepo', ?)`, repo); err != nil {
		t.Fatal(err)
	}
	aliases := func() int { return tailCount(t, db, "SELECT count(*) FROM project_aliases") }
	exclCapture(t, []string{repo}, nil)
	ensureProjectAlias(db, repo)
	if n := aliases(); n != 0 {
		t.Fatalf("excluded: %d alias rows", n)
	}
	exclCapture(t, nil, nil)
	ensureProjectAlias(db, repo)
	if n := aliases(); n != 1 {
		t.Fatalf("control: %d alias rows, want 1 (the fixture makes none)", n)
	}
}

// The compact-capture hook is its own process: it has to read the setting itself.
func TestMemdExcludedCompactHookReadsSettings(t *testing.T) {
	old := captureCfg
	t.Cleanup(func() { captureCfg = old })
	captureCfg = captureSettings{}
	dir := t.TempDir()
	t.Setenv("MEMORY_DIR", dir)
	t.Setenv("MEMORY_SETTINGS", filepath.Join(dir, "s.json"))
	t.Setenv("MEMORY_CAPTURE_EXCLUDE_DIRS", "")
	if err := os.WriteFile(filepath.Join(dir, "s.json"), []byte(`{"capture_exclude_dirs":["/work/private"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	in := `{"session_id":"s","cwd":"/work/private","trigger":"manual","compact_summary":"the client plan"}`
	var stderr strings.Builder
	memCompactCaptureCmd(strings.NewReader(in), &stderr)
	if m, _ := filepath.Glob(filepath.Join(dir, "compactions", "*")); len(m) != 0 {
		t.Errorf("hook wrote %v (%s)", m, stderr.String())
	}
}

// A subagent that ran in a listed directory takes only its own queued work with it.
func TestMemdExcludedSubagentKeepsParent(t *testing.T) {
	exclCapture(t, nil, nil)
	e := newTailEnv(t, "")
	tailAppend(t, e.path("s.jsonl"), exclTurn("s", "/work/app", "A", 0))
	tailScan(t, e.tailer()) // the parent is tailed before its subagent starts
	if err := os.MkdirAll(filepath.Dir(e.path("s/subagents/agent-1.jsonl")), 0o755); err != nil {
		t.Fatal(err)
	}
	tailAppend(t, e.path("s/subagents/agent-1.jsonl"), exclTurn("s", "/work/private", "S", 10))
	tailScan(t, e.tailer())
	if n := tailCount(t, e.db, "SELECT count(*) FROM transcript_offsets WHERE path LIKE '%/subagents/%' AND session_id = 's'"); n != 1 {
		t.Fatalf("subagent transcript rows = %d", n)
	}
	// Subagent calls are not queued today; a queued one must still go.
	if _, err := e.db.Exec(`INSERT INTO queue (session_id, tool_use_id, state) VALUES ('s', 'toolS', 'queued')`); err != nil {
		t.Fatal(err)
	}
	exclCapture(t, []string{"/work/private"}, nil)
	it, err := claimNext(e.db, memdNow(), time.Minute)
	if err != nil || it == nil || it.ToolUseID != "toolA" {
		t.Fatalf("parent's call: claimed %+v, %v", it, err)
	}
	if it, err = claimNext(e.db, memdNow(), time.Minute); err != nil || it != nil {
		t.Errorf("subagent's call: claimed %+v, %v", it, err)
	}
	if off, err := memdSessionOff(e.db, "s", ""); err != nil || off {
		t.Errorf("parent session off = %v, %v", off, err)
	}
}

// exclDrain claims every queued call and returns their tool ids.
func exclDrain(t *testing.T, e *tailEnv) (ids []string) {
	t.Helper()
	for {
		it, err := claimNext(e.db, memdNow(), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if it == nil {
			slices.Sort(ids)
			return ids
		}
		ids = append(ids, it.ToolUseID)
	}
}

// exclSub appends to a subagent transcript of session s.
func exclSub(t *testing.T, e *tailEnv, name, turns string) string {
	t.Helper()
	p := e.path("s/subagents/" + name + ".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	tailAppend(t, p, turns)
	return p
}

// A subagent's transcript read first names the session row's directory; the parent stays.
func TestMemdExcludedSubagentReadFirst(t *testing.T) {
	for _, imported := range []bool{false, true} {
		t.Run(fmt.Sprintf("imported=%v", imported), func(t *testing.T) {
			exclCapture(t, nil, nil)
			e := newTailEnv(t, "")
			var tl *memdTailer
			if imported {
				impOld(t, e.path("s.jsonl"), exclTurn("s", "/work/app", "A", 0))
				impOld(t, exclSub(t, e, "agent-1", ""), exclTurn("s", "/work/private", "S", 10))
				tl = e.tailer() // started after the files, so they are history
				tailScan(t, tl)
				runImport(t, e.importer(tl), false)
			} else {
				tailAppend(t, e.path("s.jsonl"), exclTurn("s", "/work/app", "A", 0))
				exclSub(t, e, "agent-1", exclTurn("s", "/work/private", "S", 10))
				tailScan(t, e.tailer())
			}
			exclCapture(t, []string{"/work/private"}, nil)
			tl = e.tailer()
			tailScan(t, tl)
			tailAppend(t, e.path("s.jsonl"), exclTurn("s", "/work/app", "B", 20))
			tailScan(t, tl)
			want := []string{"toolA", "toolB"}
			got := exclDrain(t, e)
			if imported {
				// Whether history is queued too is not this test's business.
				want = want[1:]
				got = slices.DeleteFunc(got, func(id string) bool { return id == "toolA" })
			}
			if !slices.Equal(got, want) {
				t.Errorf("sent %v, want %v", got, want)
			}
			if off, err := memdSessionOff(e.db, "s", ""); err != nil || off {
				t.Errorf("parent session off = %v, %v", off, err)
			}
		})
	}
}

// With a subagent transcript gone, a call that no transcript accounts for is not sent.
func TestMemdExcludedSubagentTranscriptGone(t *testing.T) {
	exclCapture(t, nil, nil)
	e := newTailEnv(t, "")
	tailAppend(t, e.path("s.jsonl"), exclTurn("s", "/work/app", "A", 0))
	tailScan(t, e.tailer())
	gone := exclSub(t, e, "agent-1", exclTurn("s", "/work/private", "S", 10))
	exclSub(t, e, "agent-2", exclTurn("s", "/work/app", "K", 20))
	tailScan(t, e.tailer())
	// A progress line in the parent that repeats the subagent's call is not the parent's call.
	tailAppend(t, e.path("s.jsonl"), `{"type":"progress","sessionId":"s","cwd":"/work/app","data":{"message":{"message":{"content":[{"type":"tool_use","id":"toolS"}]}}}}`+"\n")
	// Subagent calls are not queued today.
	for _, id := range []string{"toolS", "toolK"} {
		if _, err := e.db.Exec(`INSERT INTO queue (session_id, tool_use_id, state) VALUES ('s', ?, 'queued')`, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	exclCapture(t, []string{"/work/private"}, nil)
	if got, want := exclDrain(t, e), []string{"toolA", "toolK"}; !slices.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
}

// With one of a session's own transcripts gone, the session row's directory counts again and
// a call that no remaining transcript holds is not sent.
func TestMemdExcludedOwnTranscriptGone(t *testing.T) {
	for _, tc := range []struct {
		first string
		want  []string
	}{{"private", nil}, {"app", []string{"toolA"}}} {
		t.Run(tc.first+" read first", func(t *testing.T) {
			exclCapture(t, nil, nil)
			e := newTailEnv(t, "")
			put := func(dir string) {
				p := e.path("../-work-" + dir + "/s.jsonl")
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				tag := map[string]string{"app": "A", "private": "P"}[dir]
				tailAppend(t, p, exclTurn("s", "/work/"+dir, tag, 0))
				tailScan(t, e.tailer())
			}
			put(tc.first)
			put(map[string]string{"app": "private", "private": "app"}[tc.first])
			if n := tailCount(t, e.db, "SELECT count(*) FROM queue WHERE session_id = 's'"); n != 2 {
				t.Fatalf("queued = %d", n)
			}
			if err := os.Remove(e.path("../-work-private/s.jsonl")); err != nil {
				t.Fatal(err)
			}
			exclCapture(t, []string{"/work/private"}, nil)
			if got := exclDrain(t, e); !slices.Equal(got, tc.want) {
				t.Errorf("sent %v, want %v", got, tc.want)
			}
		})
	}
}

// The report a subagent hands back is queued like a parent's call. One from a subagent that
// ran in a listed directory is dropped, one from its sibling elsewhere still goes out.
func TestMemdExcludedSubagentReportIsDropped(t *testing.T) {
	exclCapture(t, nil, nil)
	e := newTailEnv(t, "")
	tailAppend(t, e.path("s.jsonl"), exclTurn("s", "/work/app", "A", 0))
	tailScan(t, e.tailer())
	if err := os.MkdirAll(filepath.Dir(e.path("s/subagents/agent-1.jsonl")), 0o755); err != nil {
		t.Fatal(err)
	}
	for file, turn := range map[string]string{"agent-1": exclTurn("s", "/work/private", "S", 10), "agent-2": exclTurn("s", "/work/app", "K", 20)} {
		tailAppend(t, e.path("s/subagents/"+file+".jsonl"), strings.ReplaceAll(turn, `"name":"Bash"`, `"name":"SubagentHandback"`))
	}
	tailScan(t, e.tailer())
	if n := tailCount(t, e.db, "SELECT count(*) FROM queue WHERE state = 'queued'"); n != 3 {
		t.Fatalf("queued = %d, want the parent's call and two reports: %s", n, exclStored(t, e.db))
	}
	exclCapture(t, []string{"/work/private"}, nil)
	var got []string
	for {
		it, err := claimNext(e.db, memdNow(), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if it == nil {
			break
		}
		got = append(got, it.ToolUseID)
	}
	slices.Sort(got)
	if strings.Join(got, ",") != "toolA,toolK" {
		t.Errorf("claimed %v, want toolA and toolK", got)
	}
}
