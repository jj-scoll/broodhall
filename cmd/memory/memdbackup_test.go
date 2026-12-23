package main

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedNotes(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec(t, db, `INSERT INTO sessions (session_id, project) VALUES ('s1','p')`)
	mustExec(t, db, `INSERT INTO observations (session_id, project, title, narrative, source) VALUES ('s1','p','use pelican queue','because',  'live'), ('manual-p','p','saved by hand','text','live')`)
	mustExec(t, db, `INSERT INTO observation_files (observation_id, path, kind) SELECT id, '/w/a.go', 'read' FROM observations WHERE title = 'use pelican queue'`)
	mustExec(t, db, `INSERT INTO summaries (session_id, project, learned, source) VALUES ('s1','p','learned it','live')`)
	mustExec(t, db, `INSERT INTO compactions (capture_key, summary_id, session_id) SELECT 'k1', id, 's1' FROM summaries`)
	mustExec(t, db, `INSERT INTO work_state (project, list_name, fields, created_at) VALUES
		('p','facts','{"db":"old"}', TIMESTAMP '2026-01-01'), ('p','facts','{"db":"newer"}', TIMESTAMP '2026-02-01'), ('p','todo','{"task":"ship","status":"todo"}', TIMESTAMP '2026-02-02')`)
}

func factsDB(t *testing.T, db *sql.DB) string {
	t.Helper()
	lists, err := workStateFold(db, "p")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, row := range lists["facts"] {
		b.WriteString(str(row["db"]))
	}
	return b.String()
}

func TestMemdBackupRestoreIntoLostDatabase(t *testing.T) {
	db, dir := openTestMemd(t)
	seedNotes(t, db)
	path, err := writeBackup(db, dir, time.Now())
	if err != nil || path == "" {
		t.Fatalf("backup: %q %v", path, err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("backup mode %v", fi.Mode())
	}

	// The database is lost; a new one has been in use for a while before anyone restores.
	fresh, _ := openTestMemd(t)
	mustExec(t, fresh, `INSERT INTO observations (session_id, project, title, source) VALUES ('s9','p','written since','live')`)
	mustExec(t, fresh, `INSERT INTO work_state (project, list_name, fields, created_at) VALUES ('p','facts','{"db":"current"}', current_timestamp)`)
	for round := 1; round <= 2; round++ {
		if _, err := restoreBackups(fresh, []string{path}); err != nil {
			t.Fatalf("restore %d: %v", round, err)
		}
		for q, want := range map[string]int{
			`SELECT count(*) FROM observations`: 3,
			`SELECT count(*) FROM summaries`:    1,
			`SELECT count(*) FROM work_state`:   4,
			`SELECT count(*) FROM observation_files f JOIN observations o ON o.id = f.observation_id WHERE o.title = 'use pelican queue'`: 1,
			`SELECT count(*) FROM compactions c JOIN summaries s ON s.id = c.summary_id WHERE s.learned = 'learned it'`:                   1,
		} {
			var got int
			if err := fresh.QueryRow(q).Scan(&got); err != nil || got != want {
				t.Errorf("round %d: %s = %d %v, want %d", round, q, got, err, want)
			}
		}
		if got := factsDB(t, fresh); got != "current" {
			t.Errorf("round %d: facts db = %q, the value written since the loss must win", round, got)
		}
	}
	ids, err := ftsSearch(fresh, "pelican")
	if err != nil || len(ids) != 1 {
		t.Errorf("search after restore: %v %v", ids, err)
	}
}

func TestMemdRestoreKeepsWorkStateOrderAndForgotten(t *testing.T) {
	db, dir := openTestMemd(t)
	seedNotes(t, db)
	path, err := writeBackup(db, dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	fresh, _ := openTestMemd(t)
	mustExec(t, fresh, `INSERT INTO forgotten_sessions (session_id) VALUES ('s1')`)
	if _, err := restoreBackups(fresh, []string{path}); err != nil {
		t.Fatal(err)
	}
	if got := factsDB(t, fresh); got != "newer" {
		t.Errorf("facts db = %q, want the later of the two restored rows", got)
	}
	var n int
	fresh.QueryRow(`SELECT count(*) FROM observations WHERE session_id = 's1'`).Scan(&n)
	if n != 0 {
		t.Errorf("restored %d notes of a forgotten session", n)
	}
}

func TestMemdRestoreDamagedBackupChangesNothing(t *testing.T) {
	db, dir := openTestMemd(t)
	seedNotes(t, db)
	path, err := writeBackup(db, dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	cut := filepath.Join(dir, "cut.jsonl.gz")
	os.WriteFile(cut, b[:len(b)-20], 0o600)
	fresh, _ := openTestMemd(t)
	if _, err := restoreBackups(fresh, []string{cut}); err == nil {
		t.Fatal("restored a truncated backup")
	}
	var n int
	fresh.QueryRow(`SELECT count(*) FROM observations`).Scan(&n)
	if n != 0 {
		t.Errorf("%d rows added from a truncated backup", n)
	}
}

func TestMemdBackupRotation(t *testing.T) {
	db, dir := openTestMemd(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if p, err := writeBackup(db, dir, now); err != nil || p != "" {
		t.Fatalf("an empty database made a backup: %q %v", p, err)
	}
	seedNotes(t, db)
	for i := range 40 {
		mustExec(t, db, `INSERT INTO observations (title, narrative, source) VALUES (?, ?, 'live')`, "n", strings.Repeat("x", i)+time.Duration(i*7919).String())
	}
	big, err := writeBackup(db, dir, now)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `DELETE FROM observations`) // stands for a new, small database
	for i := 1; i <= 10; i++ {
		if _, err := writeBackup(db, dir, now.Add(time.Duration(i)*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	files := listBackups(dir)
	if len(files) != backupKeep+1 || files[0] != big {
		t.Errorf("kept %d files, first %s; want the newest %d and the largest %s", len(files), files[0], backupKeep, big)
	}
}

func TestMemdForgetRewritesBackups(t *testing.T) {
	dir := seedForget(t)
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writeBackup(db, dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	db.Close()
	os.WriteFile(filepath.Join(dir, backupDirName, "notes-20000101-000000.000.jsonl.gz"), []byte("broken"), 0o600)
	code, out := runForget(t, "--match", secretWord)
	if code != 0 || !strings.Contains(out, "saved backup") || !strings.Contains(out, "could not be read") {
		t.Fatalf("preview:\n%s", out)
	}
	if code, out = runForget(t, "--match", secretWord, "--yes"); code != 0 {
		t.Fatalf("forget:\n%s", out)
	}
	// The one that cannot be read is kept, and named: the text may be in it.
	files := listBackups(dir)
	if len(files) != 2 || !strings.Contains(out, "WARNING") || !strings.Contains(out, files[0]) {
		t.Fatalf("backups = %v\n%s", files, out)
	}
	rows, err := readBackup(files[1])
	if err != nil {
		t.Fatal(err)
	}
	var all bytes.Buffer
	notes := 0
	for _, r := range rows {
		for _, v := range r.Row {
			all.WriteString(strings.ToLower(str(v)) + "\n")
		}
		if r.Table == "observations" {
			notes++
		}
	}
	if strings.Contains(all.String(), secretWord) || notes != 2 {
		t.Errorf("backup after forget: %d notes (want 2), holds the word: %v", notes, strings.Contains(all.String(), secretWord))
	}
}

// restore and backup work through a running daemon too.
func TestMemdBackupCommandsWithDaemon(t *testing.T) {
	dir := t.TempDir()
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	seedNotes(t, db)
	db.Close()
	startTestDaemon(t, dir)
	var out bytes.Buffer
	if code := memBackupTo(nil, &out, &out); code != 0 || !strings.Contains(out.String(), "backups") {
		t.Fatalf("backup %d: %s", code, out.String())
	}
	out.Reset()
	if code := memRestoreTo(nil, &out, &out); code != 0 || !strings.Contains(out.String(), "Nothing to add") {
		t.Fatalf("restore into a non-empty database %d: %s", code, out.String())
	}
}

func TestMemdRestoreNamesAForeignFile(t *testing.T) {
	db, dir := openTestMemd(t)
	path := filepath.Join(dir, "other.jsonl.gz")
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(`{"event":"login","user":"x"}` + "\n"))
	w.Close()
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := restoreBackups(db, []string{path}); err == nil || !strings.Contains(err.Error(), "not a memory backup") {
		t.Errorf("restore of a foreign file: %v", err)
	}
}
