package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemdDaemonDatabaseIsPrivateAndCannotReadOtherFiles(t *testing.T) {
	dir := t.TempDir()
	// A database left by an older version, readable by everyone.
	old, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	old.Close()
	file := filepath.Join(dir, "memory.duckdb")
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "x.json")
	os.WriteFile(outside, []byte(`{"a":1}`), 0o600)
	var served *sql.DB
	memdServeDBHook = func(db *sql.DB) { served = db }
	t.Cleanup(func() { memdServeDBHook = nil })
	startTestDaemon(t, dir)

	mustExec(t, served, `INSERT INTO prompts (session_id, prompt_number, text) VALUES ('s', 1, 'x')`)
	for _, f := range []string{file, file + ".wal"} {
		fi, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", filepath.Base(f), fi.Mode().Perm())
		}
	}
	// The daemon still writes, checkpoints and spills to its own temporary files.
	waitFor(t, "checkpoint", func() bool { // the daemon's own writers can hold it off
		_, err := served.Exec(`CHECKPOINT`)
		return err == nil
	})
	for _, q := range []string{`SET memory_limit='200MB'`, `SET threads=2`,
		`CREATE TEMP TABLE big AS SELECT repeat(md5(i::VARCHAR), 4) AS s FROM range(3000000) t(i) ORDER BY s`, `DROP TABLE big`, `RESET memory_limit`, `RESET threads`} {
		mustExec(t, served, q)
	}
	waitFor(t, "external access off", func() bool {
		rows, err := served.Query(`SELECT * FROM read_text(` + sqlQuote(outside) + `)`)
		if err != nil {
			return true
		}
		rows.Close()
		return false
	})

	// Quack still serves reads, and a file read that passes the word check is refused.
	var token []byte
	waitFor(t, "quack token", func() bool {
		token, err = os.ReadFile(filepath.Join(dir, "quack.token"))
		return err == nil
	})
	client := quackClient(t)
	port := memdQuackURI[strings.LastIndex(memdQuackURI, ":")+1:]
	mustExec(t, client, `ATTACH 'quack:localhost:`+port+`' AS q (TOKEN `+sqlQuote(strings.TrimSpace(string(token)))+`)`)
	if got := countOf(t, client, "SELECT count(*) FROM q.prompts"); got != 1 {
		t.Errorf("quack sees %d prompts", got)
	}
	var a int
	err = client.QueryRow(`SELECT * FROM q.query(` + sqlQuote(`SELECT a FROM `+sqlQuote(outside)) + `)`).Scan(&a)
	if err == nil {
		t.Error("quack read a file outside the database")
	}
}
