package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

const secretWord = "zq7secretkumquat"

// seedForget records two sessions: s-secret mentions the secret everywhere a transcript can
// put text, s-keep never does. It returns the closed database's dir.
func seedForget(t *testing.T) string {
	t.Helper()
	// Synthetic data in scratch state and runtime dirs; nothing here can reach a real daemon.
	t.Setenv("XDG_RUNTIME_DIR", shortSockDir(t))
	t.Setenv("CLAUDECODE", "") // set when the tests themselves run inside Claude Code
	db, dir := openTestMemd(t)
	mustExec(t, db, `INSERT INTO sessions (session_id, project, cwd) VALUES ('s-secret','acme/widgets','/w/widgets'), ('s-keep','acme/other','/w/other'), ('s-mix','acme/other','/w/other')`)
	mustExec(t, db, `UPDATE sessions SET forked_from = 's-secret' WHERE session_id = 's-mix' AND false`)
	for _, s := range []string{"s-secret", "s-keep"} {
		text := "the harmless plan"
		if s == "s-secret" {
			text = "the password is " + secretWord
		}
		project := map[string]string{"s-secret": "acme/widgets", "s-keep": "acme/other"}[s]
		mustExec(t, db, `INSERT INTO prompts (session_id, prompt_number, text, created_at) VALUES (?, 1, ?, TIMESTAMP '2026-10-01 10:00:00' + to_seconds(?))`, s, text, len(s))
		mustExec(t, db, `INSERT INTO tool_uses (session_id, tool_use_id, tool_name, input, output) VALUES (?, ?, 'Read', ?, 'ok')`, s, "tu-"+s, `{"note":"`+text+`"}`)
		mustExec(t, db, `INSERT INTO queue (session_id, tool_use_id, state, dedupe_key) VALUES (?, ?, 'done', ?)`, s, "tu-"+s, "dk-"+s)
		mustExec(t, db, `INSERT INTO observations (session_id, project, title, narrative, source, dedupe_key) VALUES (?, ?, ?, ?, 'live', ?)`,
			s, project, "note about "+s, text, "dk-"+s)
		mustExec(t, db, `INSERT INTO summaries (session_id, project, learned, source) VALUES (?, ?, ?, 'live')`, s, project, text)
		mustExec(t, db, `INSERT INTO replies (session_id, reply_key, text) VALUES (?, ?, ?)`, s, "r-"+s, text)
	}
	// A note in a kept session that quotes the secret, and one that does not.
	mustExec(t, db, `INSERT INTO observations (session_id, project, title, narrative, source) VALUES ('s-mix','acme/other','mixed','saw `+strings.ToUpper(secretWord)+` once','live')`)
	mustExec(t, db, `INSERT INTO observations (session_id, project, title, narrative, source) VALUES ('s-mix','acme/other','clean','nothing here','live')`)
	mustExec(t, db, `INSERT INTO work_state (project, list_name, fields) VALUES ('acme/widgets','facts','{"pw":"`+secretWord+`"}'), ('acme/other','facts','{"ok":"yes"}')`)
	if err := rawIndexAll(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `CHECKPOINT`)
	db.Close()
	return dir
}

func mustExec(t *testing.T, db *sql.DB, q string, a ...any) {
	t.Helper()
	if _, err := db.Exec(q, a...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func forgetCount(t *testing.T, dir, q string) int {
	t.Helper()
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// fileHas reports whether any file under dir holds word, ignoring case.
func fileHas(t *testing.T, dir, word string) []string {
	t.Helper()
	var hits []string
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			if bytes.Contains(bytes.ToLower(b), []byte(strings.ToLower(word))) {
				hits = append(hits, p)
			}
		}
		return nil
	})
	return hits
}

// runForget does what a user does: a removal is previewed first, since --yes removes only
// what a preview has shown.
func runForget(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	if i := slices.Index(args, "--yes"); i >= 0 {
		memForgetTo(slices.Delete(slices.Clone(args), i, i+1), io.Discard, io.Discard)
	}
	code := memForgetTo(args, &out, &out)
	return code, out.String()
}

func TestMemdForgetPreviewChangesNothing(t *testing.T) {
	dir := seedForget(t)
	before := forgetCount(t, dir, `SELECT count(*) FROM observations`)
	code, out := runForget(t, "--match", secretWord)
	if code != 0 || !strings.Contains(out, "--yes") || !strings.Contains(out, "observations") {
		t.Fatalf("preview %d:\n%s", code, out)
	}
	if after := forgetCount(t, dir, `SELECT count(*) FROM observations`); after != before {
		t.Errorf("preview removed rows: %d -> %d", before, after)
	}
}

func TestMemdForgetMatchRemovesTheBytes(t *testing.T) {
	dir := seedForget(t)
	os.MkdirAll(filepath.Join(dir, "compactions", "rejected"), 0o700)
	os.WriteFile(filepath.Join(dir, "compactions", "rejected", "a.json"), []byte("x "+secretWord), 0o600)
	os.WriteFile(filepath.Join(dir, "memory.log"), []byte("line one\nsaw "+secretWord+"\nline three\n"), 0o600)
	if len(fileHas(t, dir, secretWord)) == 0 {
		t.Fatal("test is blind: the secret is not visible in the files before forget")
	}
	code, out := runForget(t, "--match", secretWord, "--yes")
	if code != 0 {
		t.Fatalf("forget %d:\n%s", code, out)
	}
	if hits := fileHas(t, dir, secretWord); len(hits) != 0 {
		t.Fatalf("secret still in %v", hits)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM observations`: 2, // s-keep's and s-mix's clean one
		`SELECT count(*) FROM summaries`:    1,
		`SELECT count(*) FROM prompts`:      1,
		`SELECT count(*) FROM tool_uses`:    1,
		`SELECT count(*) FROM replies`:      1,
		`SELECT count(*) FROM work_state`:   1,
		`SELECT count(*) FROM sessions`:     3,
		`SELECT count(*) FROM forgotten_rows WHERE kind = 'tool_use' AND key = 'tu-s-secret'`:                                    1,
		`SELECT count(*) FROM (SELECT fts_main_observations.match_bm25(id, 'harmless') s FROM observations) WHERE s IS NOT NULL`: 1,
	} {
		if got := forgetCount(t, dir, q); got != want {
			t.Errorf("%s = %d, want %d", q, got, want)
		}
	}
	// New rows still get fresh ids: the sequences came along.
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mustExec(t, db, `INSERT INTO observations (title, source) VALUES ('after', 'live')`)
	mustExec(t, db, `INSERT INTO work_state (list_name) VALUES ('l')`)
}

func TestMemdForgetSessionAndProject(t *testing.T) {
	for _, args := range [][]string{
		{"--session", "s-secret"}, {"--session", "s-sec"}, {"--project", "acme/widgets"}, {"--project", "widgets"},
	} {
		t.Run(strings.Join(args, "="), func(t *testing.T) {
			dir := seedForget(t)
			db, err := openMemdDB(dir)
			if err != nil {
				t.Fatal(err)
			}
			mustExec(t, db, `INSERT INTO work_state (project, list_name, fields, session_id) VALUES ('__user__','user-facts','{"pet":"x"}','s-secret')`)
			db.Close()
			code, out := runForget(t, append(args, "--yes")...)
			if code != 0 {
				t.Fatalf("forget %d:\n%s", code, out)
			}
			for q, want := range map[string]int{
				`SELECT count(*) FROM prompts WHERE session_id = 's-secret'`:      0,
				`SELECT count(*) FROM sessions WHERE session_id = 's-secret'`:     0,
				`SELECT count(*) FROM observations WHERE session_id = 's-secret'`: 0,
				`SELECT count(*) FROM queue WHERE session_id = 's-secret'`:        0,
				`SELECT count(*) FROM observations WHERE session_id = 's-keep'`:   1,
				`SELECT count(*) FROM prompts WHERE session_id = 's-keep'`:        1,
			} {
				if got := forgetCount(t, dir, q); got != want {
					t.Errorf("%s = %d, want %d", q, got, want)
				}
			}
			// --session takes all the session wrote. --project takes that project's rows only:
			// the user-wide fact stays, so the session is not marked as forgotten whole.
			whole := 1
			if args[0] == "--project" {
				whole = 0
			}
			for q, want := range map[string]int{
				`SELECT count(*) FROM forgotten_sessions WHERE session_id = 's-secret'`: whole,
				`SELECT count(*) FROM work_state WHERE project = '__user__'`:            1 - whole,
			} {
				if got := forgetCount(t, dir, q); got != want {
					t.Errorf("%s = %d, want %d", q, got, want)
				}
			}
		})
	}
}

func TestMemdForgetRefusals(t *testing.T) {
	seedForget(t)
	for _, args := range [][]string{
		{}, {"--match", "abc"}, {"--session", "s-"}, {"--session", "nope"}, {"--project", "nope"},
		{"--session", "a", "--match", "bbbbb"}, {"--yes"},
	} {
		if code, out := runForget(t, args...); code == 0 {
			t.Errorf("forget %v succeeded:\n%s", args, out)
		}
	}
	t.Setenv("CLAUDECODE", "1")
	if code, out := runForget(t, "--match", secretWord); code == 0 {
		t.Errorf("--match inside Claude Code would record the term again:\n%s", out)
	}
}

// Any failure, at any step, leaves the original untouched and no half-made copy behind.
func TestMemdForgetFailureLeavesOriginal(t *testing.T) {
	for _, step := range forgetSteps {
		t.Run(step, func(t *testing.T) {
			dir := seedForget(t)
			old := memdForgetStep
			memdForgetStep = func(s string) error {
				if s == step {
					return os.ErrPermission // stands for a crash or a full disk here
				}
				return nil
			}
			t.Cleanup(func() { memdForgetStep = old })
			code, out := runForget(t, "--match", secretWord, "--yes")
			if code == 0 {
				t.Fatalf("succeeded:\n%s", out)
			}
			if got := forgetCount(t, dir, `SELECT count(*) FROM observations`); got != 4 {
				t.Errorf("observations = %d, want all 4", got)
			}
			if _, err := os.Stat(filepath.Join(dir, forgetTmpName)); !os.IsNotExist(err) {
				t.Errorf("temporary copy left: %v", err)
			}
		})
	}
}

// The swap would replace a symlink and leave the text in the file it points to.
func TestMemdForgetRefusesASymlinkedDatabase(t *testing.T) {
	dir := seedForget(t)
	live, target := filepath.Join(dir, "memory.duckdb"), filepath.Join(t.TempDir(), "real.duckdb")
	if err := errors.Join(os.Rename(live, target), os.Symlink(target, live)); err != nil {
		t.Fatal(err)
	}
	code, out := runForget(t, "--match", secretWord, "--yes")
	if code == 0 || !strings.Contains(out, "is a symlink") {
		t.Errorf("forget %d:\n%s", code, out)
	}
	if got, err := os.Readlink(live); err != nil || got != target {
		t.Errorf("link replaced: %q %v", got, err)
	}
}

// Once the new file has its name the text is out of the database, even if the rename could not
// be synced: the files are cleaned as well, and the run does not say that nothing changed.
func TestMemdForgetFinishesASwapThatDidNotSync(t *testing.T) {
	dir := seedForget(t)
	rejected := filepath.Join(dir, "compactions", "rejected")
	if err := errors.Join(os.MkdirAll(rejected, 0o700), os.WriteFile(filepath.Join(rejected, "a.json"), []byte("x "+secretWord), 0o600)); err != nil {
		t.Fatal(err)
	}
	old := memdForgetStep
	memdForgetStep = func(s string) error {
		if s == "sync" {
			return errors.New("boom at sync")
		}
		return nil
	}
	t.Cleanup(func() { memdForgetStep = old })
	code, out := runForget(t, "--match", secretWord, "--yes")
	if code == 0 || !strings.Contains(out, "boom at sync") || strings.Contains(out, "unchanged") {
		t.Errorf("forget %d:\n%s", code, out)
	}
	if got := forgetCount(t, dir, `SELECT count(*) FROM observations`); got == 4 {
		t.Fatal("test is blind: the database was not replaced")
	}
	if hits := fileHas(t, dir, secretWord); len(hits) != 0 {
		t.Errorf("still in %v", hits)
	}
}

// A forgotten session is not read in again, by tailing or by import.
func TestMemdForgottenStaysForgotten(t *testing.T) {
	e := newTailEnv(t, "")
	mustExec(t, e.db, `INSERT INTO forgotten_sessions (session_id) VALUES ('gone')`)
	mustExec(t, e.db, `INSERT INTO forgotten_rows (kind, key) VALUES ('tool_use', 'tu-old')`)
	tl := e.tailer()
	tailAppend(t, e.path("gone.jsonl"), tailPrompt("gone", "forgotten words", tailTS(10, 0, 0), "cli")+tailPair("gone", "tu-9", tailTS(10, 0, 1)))
	// A fork copies the forgotten lines under a new session id.
	tailAppend(t, e.path("fork.jsonl"), tailPair("fork", "tu-old", tailTS(10, 1, 0))+tailPair("fork", "tu-new", tailTS(10, 2, 0)))
	tailScan(t, tl)
	for q, want := range map[string]int{
		`SELECT count(*) FROM sessions WHERE session_id = 'gone'`:     0,
		`SELECT count(*) FROM prompts WHERE session_id = 'gone'`:      0,
		`SELECT count(*) FROM tool_uses WHERE session_id = 'gone'`:    0,
		`SELECT count(*) FROM tool_uses WHERE tool_use_id = 'tu-old'`: 0,
		`SELECT count(*) FROM tool_uses WHERE tool_use_id = 'tu-new'`: 1,
	} {
		var got int
		if err := e.db.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %d %v, want %d", q, got, err, want)
		}
	}
	saved, err := storeCompaction(e.db, &compactRecord{SessionID: "gone", Summary: "forgotten words"}, tailStart)
	if err != nil || saved {
		t.Errorf("compaction of a forgotten session stored: %v %v", saved, err)
	}
}

// A daemon that does not say it serves this state dir (an older one, or another's) is left
// running.
func TestMemdForgetStopsOnlyItsOwnDaemon(t *testing.T) {
	for name, dirReported := range map[string]string{"older daemon": "", "another state dir": t.TempDir()} {
		t.Run(name, func(t *testing.T) {
			seedForget(t)
			t.Setenv("XDG_RUNTIME_DIR", shortSockDir(t))
			ln, err := listenSocket(memdSockPath())
			if err != nil {
				t.Fatal(err)
			}
			var shutdowns atomic.Int32
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/shutdown" {
					shutdowns.Add(1)
				}
				json.NewEncoder(w).Encode(memdInfo{Version: "1.0.0", PID: 1, Dir: dirReported})
			})}
			go srv.Serve(ln)
			defer srv.Close()
			if code, out := runForget(t, "--match", secretWord, "--yes"); code == 0 {
				t.Errorf("forget went ahead:\n%s", out)
			}
			if shutdowns.Load() != 0 {
				t.Error("told a daemon that is not ours to stop")
			}
		})
	}
}
