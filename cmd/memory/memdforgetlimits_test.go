package main

// What a forget must take, what it must leave, and what it may not do without saying.

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// editDB changes a closed database.
func editDB(t *testing.T, dir string, stmts ...string) {
	t.Helper()
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range stmts {
		mustExec(t, db, s)
	}
}

func wantCounts(t *testing.T, dir string, want map[string]int) {
	t.Helper()
	for q, n := range want {
		if got := forgetCount(t, dir, q); got != n {
			t.Errorf("%s = %d, want %d", q, got, n)
		}
	}
}

// atStep runs fn when the forget reaches step.
func atStep(t *testing.T, step string, fn func()) {
	t.Helper()
	old := memdForgetStep
	memdForgetStep = func(s string) error {
		if s == step {
			fn()
		}
		return nil
	}
	t.Cleanup(func() { memdForgetStep = old })
}

// Failing a check after the daemon was stopped would end recording for nothing.
func TestMemdForgetChecksBeforeStoppingTheDaemon(t *testing.T) {
	for name, breakIt := range map[string]func(t *testing.T, dir string){
		"disk too small": func(t *testing.T, _ string) {
			old := memdFreeBytes
			memdFreeBytes = func(string) (int64, bool) { return 1 << 20, true }
			t.Cleanup(func() { memdFreeBytes = old })
		},
		"no search extension": func(t *testing.T, _ string) { t.Setenv("MEMORY_EXT_DIR", t.TempDir()) },
		"backups not writable": func(t *testing.T, dir string) {
			if os.Getuid() == 0 {
				t.Skip("root writes anywhere")
			}
			b := filepath.Join(dir, backupDirName)
			os.MkdirAll(b, 0o700)
			os.Chmod(b, 0o500)
			t.Cleanup(func() { os.Chmod(b, 0o700) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := seedForget(t)
			alive := memdPidAlive
			memdPidAlive = func(int) bool { return false }
			t.Cleanup(func() { memdPidAlive = alive })
			sock, _ := startTestDaemon(t, dir)
			memForgetTo([]string{"--match", secretWord}, io.Discard, io.Discard)
			breakIt(t, dir)
			var out bytes.Buffer
			if code := memForgetTo([]string{"--match", secretWord, "--yes"}, &out, &out); code == 0 {
				t.Errorf("forget went ahead:\n%s", out.String())
			}
			if _, err := memGet(sock, "/healthz", time.Second); err != nil {
				t.Errorf("the daemon was stopped: %v\n%s", err, out.String())
			}
		})
	}
}

// Forks of forks hold the lines too, and a damaged fork chain must not loop.
func TestMemdForgetSessionFollowsForksToTheEnd(t *testing.T) {
	dir := seedForget(t)
	editDB(t, dir,
		`INSERT INTO sessions (session_id, project, forked_from) VALUES ('s-fork1','acme/widgets','s-secret'), ('s-fork2','acme/widgets','s-fork1')`,
		`INSERT INTO prompts (session_id, text) VALUES ('s-fork1', 'copy `+secretWord+`'), ('s-fork2', 'copy of a copy `+secretWord+`')`,
		`UPDATE sessions SET forked_from = 's-fork2' WHERE session_id = 's-secret'`)
	if code, out := runForget(t, "--session", "s-secret", "--yes"); code != 0 {
		t.Fatalf("forget:\n%s", out)
	}
	wantCounts(t, dir, map[string]int{
		`SELECT count(*) FROM prompts WHERE session_id IN ('s-secret','s-fork1','s-fork2')`:            0,
		`SELECT count(*) FROM forgotten_sessions WHERE session_id IN ('s-secret','s-fork1','s-fork2')`: 3,
		`SELECT count(*) FROM prompts WHERE session_id = 's-keep'`:                                     1,
	})
}

// A backup killed half way leaves a file that may hold the text.
func TestMemdForgetRemovesHalfWrittenBackups(t *testing.T) {
	dir := seedForget(t)
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte(`{"table":"work_state","row":{"fields":"` + secretWord + `"}}` + "\n"))
	w.Close()
	os.MkdirAll(filepath.Join(dir, backupDirName), 0o700)
	whole := filepath.Join(dir, backupDirName, "tmp-1234")
	os.WriteFile(whole, gz.Bytes(), 0o600)
	os.WriteFile(filepath.Join(dir, backupDirName, "tmp-5678"), []byte("plain "+secretWord), 0o600)
	if code, out := runForget(t, "--match", secretWord, "--yes"); code != 0 {
		t.Fatalf("forget:\n%s", out)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, backupDirName, "tmp-*")); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

// The finished result is checked again: without these checks a forget that missed something
// would replace the database and report success.
func TestMemdForgetRefusesWhenTheTextIsStillThere(t *testing.T) {
	for name, tt := range map[string]struct {
		step, file string
	}{
		"a backup file appears":        {"verify", filepath.Join(backupDirName, "tmp-late")},
		"the new file holds the bytes": {"bytes", filepath.Join(forgetTmpName, "new", "memory.duckdb")},
	} {
		t.Run(name, func(t *testing.T) {
			dir := seedForget(t)
			atStep(t, tt.step, func() {
				os.MkdirAll(filepath.Join(dir, backupDirName), 0o700)
				f, err := os.OpenFile(filepath.Join(dir, tt.file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				if err != nil {
					t.Error(err)
					return
				}
				f.WriteString(secretWord)
				f.Close()
			})
			if code, out := runForget(t, "--match", secretWord, "--yes"); code == 0 {
				t.Errorf("succeeded:\n%s", out)
			}
			wantCounts(t, dir, map[string]int{`SELECT count(*) FROM observations`: 4})
		})
	}
}

// --match reads what was recorded, not where it was recorded: a branch named main must not
// cost every session on it.
func TestMemdForgetMatchLeavesMetadata(t *testing.T) {
	dir := seedForget(t)
	editDB(t, dir,
		`UPDATE sessions SET git_branch = 'trunkish', model = 'trunkish-model', cwd = '/w/trunkish' WHERE session_id = 's-keep'`,
		`INSERT INTO prompts (session_id, text, created_at) VALUES ('s-mix', 'rebase on trunkish', TIMESTAMP '2026-10-02')`)
	code, out := runForget(t, "--match", "trunkish", "--yes")
	if code != 0 {
		t.Fatalf("forget:\n%s", out)
	}
	for _, w := range []string{"sessions.git_branch", "sessions.cwd"} {
		if !strings.Contains(out, w) {
			t.Errorf("output does not report %s:\n%s", w, out)
		}
	}
	wantCounts(t, dir, map[string]int{
		`SELECT count(*) FROM sessions`:                            3,
		`SELECT count(*) FROM prompts WHERE session_id = 's-keep'`: 1,
		`SELECT count(*) FROM prompts WHERE session_id = 's-mix'`:  0,
		`SELECT count(*) FROM forgotten_sessions`:                  0,
	})
}

func TestMemdForgetProjectTakesOnlyThatProject(t *testing.T) {
	dir := seedForget(t)
	editDB(t, dir,
		`INSERT INTO sessions (session_id, project) VALUES ('m-1','acme/client')`,
		`INSERT INTO prompts (session_id, text) VALUES ('m-1','client prompt')`,
		`INSERT INTO observations (session_id, project, title, source) VALUES ('m-1','acme/client','client note','live'), ('m-1','acme/other','other note','live')`,
		`INSERT INTO work_state (project, list_name, fields, session_id) VALUES ('__user__','user-facts','{"pet":"x"}','m-1')`)
	b := filepath.Join(dir, backupDirName)
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = writeBackup(db, dir, time.Now())
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	code, out := runForget(t, "--project", "client", "--yes")
	if code != 0 || !strings.Contains(out, "acme/client") {
		t.Fatalf("forget %d, resolved project not named:\n%s", code, out)
	}
	wantCounts(t, dir, map[string]int{
		`SELECT count(*) FROM prompts WHERE session_id = 'm-1'`:           0,
		`SELECT count(*) FROM observations WHERE project = 'acme/client'`: 0,
		`SELECT count(*) FROM observations WHERE title = 'other note'`:    1,
		`SELECT count(*) FROM work_state WHERE project = '__user__'`:      1,
	})
	files, _ := filepath.Glob(filepath.Join(b, "notes-*"))
	rows, err := readBackup(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, r := range rows {
		for _, v := range r.Row {
			all.WriteString(str(v) + "\n")
		}
	}
	for w, want := range map[string]bool{"client note": false, "other note": true, `"pet"`: true} {
		if strings.Contains(all.String(), w) != want {
			t.Errorf("backup holds %q = %v, want %v", w, !want, want)
		}
	}
}

// A name that fits two projects removes nothing and lists them.
func TestMemdForgetProjectAmbiguousName(t *testing.T) {
	dir := seedForget(t)
	editDB(t, dir, `INSERT INTO sessions (session_id, project) VALUES ('a1','acme/client'), ('b1','other/client')`)
	code, out := runForget(t, "--project", "client", "--yes")
	if code == 0 || !strings.Contains(out, "acme/client") || !strings.Contains(out, "other/client") {
		t.Errorf("forget %d:\n%s", code, out)
	}
}

// --yes removes what a preview showed and no more.
func TestMemdForgetYesRemovesOnlyWhatWasShown(t *testing.T) {
	run := func(args ...string) (int, string) {
		var out bytes.Buffer
		return memForgetTo(args, &out, &out), out.String()
	}
	dir := seedForget(t)
	if code, out := run("--match", secretWord, "--yes"); code == 0 || !strings.Contains(out, "rows from") {
		t.Errorf("--yes with nothing shown before %d:\n%s", code, out)
	}
	wantCounts(t, dir, map[string]int{`SELECT count(*) FROM observations`: 4})
	run("--match", secretWord)
	editDB(t, dir, `INSERT INTO observations (title, source) VALUES ('later `+secretWord+`', 'live')`)
	code, out := run("--match", secretWord, "--yes")
	if code == 0 || !strings.Contains(out, "later") {
		t.Errorf("--yes after the plan grew %d:\n%s", code, out)
	}
	wantCounts(t, dir, map[string]int{`SELECT count(*) FROM observations`: 5})
	// The larger plan has now been shown.
	if code, out := run("--match", secretWord, "--yes"); code != 0 {
		t.Fatalf("forget:\n%s", out)
	}
	wantCounts(t, dir, map[string]int{`SELECT count(*) FROM observations`: 2})
}

// The preview says what the removal will cost before it is asked for.
func TestMemdForgetPreviewEstimates(t *testing.T) {
	seedForget(t)
	_, out := runForget(t, "--match", secretWord)
	for _, w := range []string{"MB free", "about"} {
		if !strings.Contains(out, w) {
			t.Errorf("preview lacks %q:\n%s", w, out)
		}
	}
}

// A preview of a large database takes longer than the daemon's ordinary write limit.
func TestMemdForgetPreviewOutlastsTheWriteLimit(t *testing.T) {
	dir := seedForget(t)
	old := memdWriteLimit
	memdWriteLimit = 300 * time.Millisecond
	t.Cleanup(func() { memdWriteLimit = old })
	atStep(t, "plan", func() { time.Sleep(time.Second) })
	startTestDaemon(t, dir)
	var out bytes.Buffer
	if code := memForgetTo([]string{"--match", secretWord}, &out, &out); code != 0 {
		t.Errorf("preview %d:\n%s", code, out.String())
	}
}

func TestMemdForgottenUsageStaysForgotten(t *testing.T) {
	db, _ := openTestMemd(t)
	mustExec(t, db, `INSERT INTO forgotten_sessions (session_id) VALUES ('gone')`)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeUsage(tx, []memdUsage{
		{MessageID: "m1", SessionID: "gone", At: time.Now()},
		{MessageID: "m2", SessionID: "kept", At: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var ids string
	if err := db.QueryRow(`SELECT string_agg(session_id, ',') FROM api_usage`).Scan(&ids); err != nil || ids != "kept" {
		t.Errorf("usage rows of %q %v, want kept only", ids, err)
	}
}
