package main

// Backups of what cannot be rebuilt: notes, summaries, to-dos and saved memories, as gzipped
// JSON lines, one row each. Prompts, replies and tool calls are left out: `memory import`
// reads them again from Claude Code's transcripts while those exist.
//
// Restore only adds. It never changes or replaces a row, so it is safe on a database in use
// and safe to run twice.

import (
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	backupDirName = "backups"
	backupPrefix  = "notes-"
	backupSuffix  = ".jsonl.gz"
	backupKeep    = 7
	backupEvery   = 24 * time.Hour
)

var memdBackupCheckEvery = time.Hour

// backupTables is what a backup holds, in restore order: forgotten first, parents before the
// rows that point at them.
var backupTables = []string{"forgotten_sessions", "forgotten_rows", "sessions", "project_aliases",
	"observations", "observation_files", "summaries", "compactions", "work_state"}

// backupNotes are the tables whose rows make a backup worth writing.
var backupNotes = []string{"observations", "summaries", "work_state"}

type backupRow struct {
	Table string         `json:"table"`
	Row   map[string]any `json:"row"`
}

// listBackups returns the backup files, oldest first (the name carries the time).
func listBackups(dir string) []string {
	m, _ := filepath.Glob(filepath.Join(dir, backupDirName, backupPrefix+"*"+backupSuffix))
	sort.Strings(m)
	return m
}

// eachBackupRow reads a backup one row at a time. An error can come after rows have been
// handed out, so a caller that writes must be able to roll back.
func eachBackupRow(path string, fn func(backupRow) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	dec := json.NewDecoder(bufio.NewReader(gz))
	dec.UseNumber()
	for {
		var r backupRow
		if err := dec.Decode(&r); errors.Is(err, io.EOF) {
			return nil // the gzip reader has checked length and checksum by now
		} else if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if err := fn(r); err != nil {
			return err
		}
	}
}

func readBackup(path string) (out []backupRow, err error) {
	err = eachBackupRow(path, func(r backupRow) error {
		out = append(out, r)
		return nil
	})
	return out, err
}

// writeBackupFile writes rows to path, complete or not at all.
func writeBackupFile(path string, emit func(func(backupRow) error) error) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), "tmp-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // a no-op once renamed
	defer f.Close()
	gz := gzip.NewWriter(f)
	enc := json.NewEncoder(gz)
	enc.SetEscapeHTML(false)
	if err := emit(func(r backupRow) error { return enc.Encode(r) }); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// writeBackup exports one snapshot. It returns "" when there are no notes to save: the empty
// database a user starts after losing one must not push good backups out.
func writeBackup(db *sql.DB, dir string, now time.Time) (string, error) {
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var notes int
	for _, t := range backupNotes {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM ` + t).Scan(&n); err != nil {
			return "", fmt.Errorf("backup: %w", err)
		}
		notes += n
	}
	if notes == 0 {
		return "", nil
	}
	if err := os.MkdirAll(filepath.Join(dir, backupDirName), 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, backupDirName, backupPrefix+now.UTC().Format("20060102-150405.000")+backupSuffix)
	err = writeBackupFile(path, func(put func(backupRow) error) error {
		for _, t := range backupTables {
			if err := exportTable(tx, t, put); err != nil {
				return fmt.Errorf("backup %s: %w", t, err)
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	pruneBackups(dir)
	return path, nil
}

func exportTable(tx *sql.Tx, table string, put func(backupRow) error) error {
	rows, err := tx.Query(`SELECT * FROM ` + table)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		row := make(map[string]any, len(cols))
		for i, c := range cols {
			if t, ok := vals[i].(time.Time); ok {
				row[c] = memdTS(t)
			} else {
				row[c] = vals[i]
			}
		}
		if err := put(backupRow{table, row}); err != nil {
			return err
		}
	}
	return rows.Err()
}

// pruneBackups keeps the newest seven, and also the largest: after a loss the new backups are
// small, and the one that holds the old notes must survive the week it takes to notice.
func pruneBackups(dir string) {
	files := listBackups(dir)
	if len(files) <= backupKeep {
		return
	}
	largest, size := "", int64(-1)
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil && fi.Size() > size {
			largest, size = f, fi.Size()
		}
	}
	for _, f := range files[:len(files)-backupKeep] {
		if f != largest {
			os.Remove(f)
		}
	}
}

// backupDue reports whether the newest backup is older than a day.
func backupDue(dir string, now time.Time) bool {
	files := listBackups(dir)
	if len(files) == 0 {
		return true
	}
	fi, err := os.Stat(files[len(files)-1])
	return err != nil || now.Sub(fi.ModTime()) >= backupEvery
}

func runBackupWorker(ctx context.Context, db *sql.DB, dir string) {
	t := time.NewTicker(memdBackupCheckEvery)
	defer t.Stop()
	for {
		if backupDue(dir, time.Now()) {
			if _, err := writeBackup(db, dir, time.Now()); err != nil {
				log.Printf("memory: %v", err)
				noteWrite(err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// str renders a restored or exported value for comparison.
func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// identity is what makes two rows of a table the same record, across databases whose ids differ.
var backupIdentity = map[string][]string{
	"forgotten_sessions": {"session_id"},
	"forgotten_rows":     {"kind", "key"},
	"sessions":           {"session_id"},
	"project_aliases":    {"old_key", "new_key"},
	"observations":       {"session_id", "created_at", "title", "narrative"},
	"observation_files":  {"observation_id", "path", "kind"},
	"summaries":          {"session_id", "created_at", "request", "learned"},
	"compactions":        {"capture_key"},
	"work_state":         {"project", "list_name", "created_at", "fields"},
}

func identityOf(table string, row map[string]any) string {
	var b strings.Builder
	for _, c := range backupIdentity[table] {
		b.WriteString(str(row[c]))
		b.WriteByte(0)
	}
	return b.String()
}

// restoreBackups adds the rows of the files that the database does not have, in one
// transaction, and returns how many it added per table. It holds one row of the backups at a
// time, except for work_state, whose rows go in together at the end.
func restoreBackups(db *sql.DB, files []string) (map[string]int, error) {
	memdWriteMu.Lock()
	defer memdWriteMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	r := &restorer{tx: tx, added: map[string]int{}, columns: map[string]map[string]string{}, have: map[string]map[string]any{}, rekeyed: map[string]string{}}
	for _, table := range backupTables {
		if r.columns[table], err = columnTypes(tx, table); err != nil {
			return nil, err
		}
		if r.have[table], err = existingRows(tx, table); err != nil {
			return nil, err
		}
	}
	// What any of the files says was forgotten applies to all of them.
	for _, f := range files {
		rows, ours := 0, 0
		err := eachBackupRow(f, func(row backupRow) error {
			rows++
			if r.columns[row.Table] != nil {
				ours++
			}
			if row.Table == "forgotten_sessions" || row.Table == "forgotten_rows" {
				return r.add(row.Table, row.Row)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if rows > 0 && ours == 0 {
			return nil, fmt.Errorf("%s: not a memory backup", f)
		}
	}
	var work []map[string]any
	for _, f := range files {
		// Row ids are only unique within one file: old id -> id here.
		obs, sums := map[string]any{}, map[string]any{}
		err := eachBackupRow(f, func(row backupRow) error {
			m := row.Row
			if _, forgotten := r.have["forgotten_sessions"][str(m["session_id"])+"\x00"]; forgotten && m["session_id"] != nil {
				return nil
			}
			oldID := str(m["id"])
			switch row.Table {
			case "forgotten_sessions", "forgotten_rows":
				return nil
			case "work_state":
				work = append(work, m)
				return nil
			case "observation_files":
				id, ok := obs[str(m["observation_id"])]
				if !ok {
					return nil
				}
				m["observation_id"] = id
			case "compactions":
				id, ok := sums[str(m["summary_id"])]
				if !ok {
					return nil
				}
				m["summary_id"] = id
			}
			if err := r.add(row.Table, m); err != nil {
				return err
			}
			switch row.Table {
			case "observations":
				obs[oldID] = r.have[row.Table][identityOf(row.Table, m)]
			case "summaries":
				sums[oldID] = r.have[row.Table][identityOf(row.Table, m)]
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	// The fold replays by id: restored rows get ids below every row here, in time order, so
	// what was written since the loss still wins.
	slices.SortStableFunc(work, func(a, b map[string]any) int { return strings.Compare(str(a["created_at"]), str(b["created_at"])) })
	if err := tx.QueryRow(`SELECT least(coalesce(min(id), 0), 0) FROM work_state`).Scan(&r.workID); err != nil {
		return nil, err
	}
	r.workID -= int64(len(work)) + 1
	for _, m := range work {
		if err := r.add("work_state", m); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return r.added, nil
}

type restorer struct {
	tx      *sql.Tx
	added   map[string]int
	columns map[string]map[string]string
	have    map[string]map[string]any // table -> identity of a row here -> its id
	workID  int64
	rekeyed map[string]string // compaction key in a backup -> the key of its masked summary
}

// add inserts row unless the table already holds it, as it is or masked by today's masker,
// and only ever inserts it masked. A row that was masked here is changed in place.
func (r *restorer) add(table string, row map[string]any) error {
	if r.columns[table] == nil {
		return nil // a table this version does not restore
	}
	key := identityOf(table, row)
	if _, ok := r.have[table][key]; ok {
		return nil
	}
	r.remask(table, row)
	key = identityOf(table, row)
	if _, ok := r.have[table][key]; ok {
		return nil
	}
	switch table {
	case "observations", "summaries":
		var id int64
		if err := r.tx.QueryRow(`SELECT nextval('` + table + `_seq')`).Scan(&id); err != nil {
			return err
		}
		row["id"] = id
	case "work_state":
		r.workID++
		row["id"] = r.workID
	}
	if err := insertRow(r.tx, table, r.columns[table], row); err != nil {
		return fmt.Errorf("restore %s: %w", table, err)
	}
	r.have[table][key] = row["id"]
	r.added[table]++
	return nil
}

// remask masks a backup's row as `memory remask` masks a row of the database, so that the
// two are known for the same record.
func (r *restorer) remask(table string, row map[string]any) {
	if table == "forgotten_rows" {
		return // ids only
	}
	if key, ok := r.rekeyed[str(row["capture_key"])]; ok && table == "compactions" {
		row["capture_key"] = key
		return
	}
	cols := make([]dbColumn, 0, len(r.columns[table]))
	for name, typ := range r.columns[table] {
		cols = append(cols, dbColumn{name, typ})
	}
	learned, _ := row["learned"].(string)
	for _, c := range remaskColumns(table, cols) {
		if v, ok := row[c].(string); ok {
			row[c], _ = remaskValue(table, c, v)
		}
	}
	if now, _ := row["learned"].(string); table == "summaries" && now != learned {
		session := str(row["session_id"])
		r.rekeyed[compactKey(session, learned)] = compactKey(session, now)
	}
}

func columnTypes(tx *sql.Tx, table string) (map[string]string, error) {
	rows, err := tx.Query(`SELECT column_name, data_type FROM duckdb_columns()
		WHERE database_name = current_database() AND schema_name = 'main' AND table_name = ?`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var c, t string
		if err := rows.Scan(&c, &t); err != nil {
			return nil, err
		}
		out[c] = t
	}
	return out, rows.Err()
}

// existingRows maps the identity of every row of table to its id (nil where it has none).
func existingRows(tx *sql.Tx, table string) (map[string]any, error) {
	out := map[string]any{}
	err := exportTable(tx, table, func(r backupRow) error {
		out[identityOf(table, r.Row)] = r.Row["id"]
		return nil
	})
	return out, err
}

// insertRow inserts the columns this database has; a backup of a newer version may hold more.
func insertRow(tx *sql.Tx, table string, columns map[string]string, row map[string]any) error {
	var cols, marks []string
	var args []any
	for c, v := range row {
		typ, ok := columns[c]
		if !ok || v == nil {
			continue
		}
		if n, isNum := v.(json.Number); isNum {
			v = n.String()
		}
		cols = append(cols, `"`+c+`"`)
		marks = append(marks, "CAST(? AS "+typ+")")
		args = append(args, v)
	}
	_, err := tx.Exec(`INSERT INTO `+table+` (`+strings.Join(cols, ",")+`) VALUES (`+strings.Join(marks, ",")+`)`, args...)
	return err
}
