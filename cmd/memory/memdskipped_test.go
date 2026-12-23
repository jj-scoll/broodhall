package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Three sessions written during a five day outage: the daemon reaches back 24 hours, so two
// are skipped and must be counted.
func TestMemdCountsSessionsSkippedAfterAnOutage(t *testing.T) {
	e := newTailEnv(t, "")
	start := time.Now()
	covered := start.Add(-5 * 24 * time.Hour)
	if _, err := e.db.Exec(`INSERT INTO transcript_offsets (path, session_id, updated_at) VALUES (?, 'seen', CAST(? AS TIMESTAMP))`,
		e.path("seen.jsonl"), memdTS(covered)); err != nil {
		t.Fatal(err)
	}
	roots := map[string]string{e.root: "acct"}
	write := func(path string, age time.Duration) {
		t.Helper()
		os.MkdirAll(filepath.Dir(path), 0o700)
		tailAppend(t, path, tailPrompt("s", "hi", tailTS(10, 0, 0), "cli"))
		at := start.Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write(e.path("seen.jsonl"), 2*24*time.Hour)                // known: read on from its offset
	write(e.path("four-days.jsonl"), 4*24*time.Hour)           // skipped
	write(e.path("thirty-hours.jsonl"), 30*time.Hour)          // skipped
	write(e.path("twelve-hours.jsonl"), 12*time.Hour)          // within reach
	write(e.path("before.jsonl"), 9*24*time.Hour)              // older than the outage
	write(e.path("x/subagents/agent-1.jsonl"), 3*24*time.Hour) // not a session of its own

	got, err := countSkippedSessions(e.db, roots, start)
	if err != nil {
		t.Fatal(err)
	}
	if got.Count != 2 {
		t.Fatalf("skipped = %+v, want 2", got)
	}

	dir := t.TempDir()
	saveSkipped(dir, got)
	note := skippedNotice(dir)
	for _, w := range []string{"skipped 2", `scripts/run.sh" import`} {
		if !strings.Contains(note, w) {
			t.Errorf("notice %q lacks %q", note, w)
		}
	}
	skippedSaid(dir)
	if again := skippedNotice(dir); again != "" {
		t.Errorf("said twice: %q", again)
	}
}

func TestMemdNothingSkippedOnAFreshInstallOrShortBreak(t *testing.T) {
	e := newTailEnv(t, "")
	p := e.path("old.jsonl")
	tailAppend(t, p, "x\n")
	at := time.Now().Add(-4 * 24 * time.Hour)
	os.Chtimes(p, at, at)
	got, err := countSkippedSessions(e.db, map[string]string{e.root: "a"}, time.Now())
	if err != nil || got.Count != 0 {
		t.Fatalf("fresh database: %+v %v", got, err)
	}
}

// The daemon counts at start and the next session start says it once.
func TestMemdSkippedNoticeAtSessionStart(t *testing.T) {
	db, dir := openTestMemd(t)
	saveSkipped(dir, skippedSessions{Count: 3, Oldest: time.Now(), Newest: time.Now()})
	srv := httptest.NewServer(memdHandler(db))
	defer srv.Close()
	get := func() string {
		resp, err := http.Get(srv.URL + "/context?project=p")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			SystemMessage      string `json:"systemMessage"`
			HookSpecificOutput struct{ AdditionalContext string }
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		if out.SystemMessage != "" && !strings.Contains(out.HookSpecificOutput.AdditionalContext, out.SystemMessage) {
			t.Error("notice missing from the context block")
		}
		return out.SystemMessage
	}
	if note := get(); !strings.Contains(note, "skipped 3") {
		t.Errorf("first session start: %q", note)
	}
	if note := get(); note != "" {
		t.Errorf("second session start: %q", note)
	}
}

// The notice has to fit in the start block, which the host cuts to a preview when too long.
func TestMemdSkippedNoticeFitsTheStartBlock(t *testing.T) {
	out := contextJSON(strings.Repeat("a line of the timeline\n", 400)[:8950])
	if len(out) > contextGuard || len(out) < 9300 {
		t.Fatalf("test block is %d bytes", len(out))
	}
	note := strings.Repeat("memory skipped sessions. ", 10)
	got := withUserNotice(out, note)
	if len(got) > contextGuard {
		t.Errorf("%d JSON bytes, over %d", len(got), contextGuard)
	}
	var m struct {
		SystemMessage      string
		HookSpecificOutput struct{ AdditionalContext string }
	}
	if err := json.Unmarshal(got, &m); err != nil || m.SystemMessage != note ||
		!strings.Contains(m.HookSpecificOutput.AdditionalContext, strings.TrimSpace(note)) {
		t.Errorf("notice lost: %v %q", err, m.SystemMessage)
	}
}

type deadWriter struct{ *httptest.ResponseRecorder }

func (deadWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// A reply that never arrived has not told anyone.
func TestMemdSkippedNoticeKeptUntilDelivered(t *testing.T) {
	db, dir := openTestMemd(t)
	saveSkipped(dir, skippedSessions{Count: 3, Oldest: time.Now(), Newest: time.Now()})
	memdHandler(db).ServeHTTP(deadWriter{httptest.NewRecorder()}, httptest.NewRequest("GET", "/context?project=p", nil))
	if _, err := os.Stat(filepath.Join(dir, skippedName)); err != nil {
		t.Errorf("notice gone though nothing was written: %v", err)
	}
}
