package main

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// A database whose work_state predates the origin columns keeps its rows.
func TestMemdMigratesOlderWorkState(t *testing.T) {
	dir := t.TempDir()
	old, err := sql.Open("duckdb", filepath.Join(dir, "memory.duckdb"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE SEQUENCE work_state_seq`,
		`CREATE TABLE work_state (id BIGINT PRIMARY KEY DEFAULT nextval('work_state_seq'), project VARCHAR NOT NULL DEFAULT '',
			list_name VARCHAR NOT NULL, fields VARCHAR NOT NULL DEFAULT '{}', created_at TIMESTAMP NOT NULL DEFAULT current_timestamp)`,
		`INSERT INTO work_state (project, list_name, fields) VALUES ('p','facts','{"a":"1"}'), ('p','facts','{"b":"2"}')`,
	} {
		mustExec(t, old, q)
	}
	old.Close()
	for range 2 {
		db, err := openMemdDB(dir)
		if err != nil {
			t.Fatal(err)
		}
		var rows, unknown int
		if err := db.QueryRow(`SELECT count(*), count(*) FILTER (WHERE session_id IS NULL) FROM work_state`).Scan(&rows, &unknown); err != nil {
			t.Fatal(err)
		}
		if rows != 2 || unknown != 2 {
			t.Errorf("rows %d, without origin %d; want 2 and 2", rows, unknown)
		}
		db.Close()
	}
}
