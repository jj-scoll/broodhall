package main

// `memory remask`: masks what is already stored again with today's masker, because rows
// stored by older releases can still hold readable secrets.
//
// An UPDATE would leave the old text in the file's blocks, so none is run. The changed values
// go to TEMP tables, and every table is then filled into a new file that never held the old
// ones, which is renamed over the original. The original is never written to, and stays in
// backups/ under a second name until the user deletes it.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	remaskBackupPrefix = "memory-before-remask-"
	// Rows read and masked at a time, and rows copied per statement. Only one chunk of a
	// table is in memory at once.
	remaskReadChunk = 2048
	remaskCopyChunk = 20000
)

var remaskSteps = []string{"mask", "copy", "index", "verify", "link", "swap"}

// remaskPlan is what a remask would change. It holds counts, never text.
type remaskPlan struct {
	Counts  map[string]int // rows changed per table
	Kept    int            // values not masked in full: that would have broken their JSON
	Unkeyed int            // compactions left with their old key
	DBBytes int64
}

func (p *remaskPlan) empty() bool { return len(p.Counts) == 0 }

// memdRemask masks stored text again. Older releases left a tag where a shell quote was, and
// the value readable beside it, so the quote is put back first.
func memdRemask(s string) string { return memdRedact(memdRedactor.RestoreQuotes(s)) }

// remaskKept are columns of textColumns that hold ids, which other rows are matched by.
var remaskKept = map[string]bool{
	"forgotten_rows.key": true, "observation_files.fingerprint": true, "observation_files.fp_path": true,
}

// remaskColumns are the columns of table that hold recorded text.
func remaskColumns(table string, cols []dbColumn) []string {
	return slices.DeleteFunc(textColumns(cols), func(c string) bool { return remaskKept[table+"."+c] })
}

// remaskJSON are the columns that hold JSON and must go on doing so.
var remaskJSON = map[string]bool{"input": true, "facts": true, "concepts": true, "detail": true}

// remaskValue is what column of table stores once old is masked again. kept means that it is
// not masked in full, because that would have broken its JSON.
func remaskValue(table, column, old string) (now string, kept bool) {
	switch {
	case table == "work_state" && column == "list_name":
		return memdRedactName(old), false
	case table == "work_state" && column == "fields":
		return remaskFields(old)
	}
	return remaskText(old, remaskJSON[column])
}

func remaskText(old string, isJSON bool) (string, bool) {
	now := memdRemask(old)
	if now == old || !isJSON || !json.Valid([]byte(old)) || json.Valid([]byte(now)) {
		return now, false
	}
	// A string masked before it was encoded (a note's facts) holds its tags one level
	// shallower than the text around it, so each string is masked on its own.
	each, ok := remaskStrings(old)
	if !ok {
		return old, true
	}
	// With its strings masked, the whole may be maskable after all.
	if now = memdRemask(each); json.Valid([]byte(now)) {
		return now, false
	}
	return each, true
}

// remaskStrings masks every string of a JSON document, and writes it anew only if one changed.
func remaskStrings(doc string) (string, bool) {
	var v any
	dec := json.NewDecoder(strings.NewReader(doc))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return doc, false
	}
	changed := false
	var walk func(any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case string:
			m := memdRemask(t)
			changed = changed || m != t
			return m
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		case map[string]any:
			for k := range t {
				t[k] = walk(t[k])
			}
		}
		return v
	}
	v = walk(v)
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if !changed || enc.Encode(v) != nil {
		return doc, false
	}
	return strings.TrimSuffix(b.String(), "\n"), true
}

// remaskFields masks a work_state row's fields key by key, as wsFields does on a write. A row
// with nothing to mask keeps its bytes.
func remaskFields(stored string) (string, bool) {
	var in map[string]any
	dec := json.NewDecoder(strings.NewReader(stored))
	dec.UseNumber()
	if dec.Decode(&in) != nil {
		return remaskText(stored, true)
	}
	out := make(map[string]any, len(in))
	changed, kept := false, false
	for k, v := range in {
		name := memdRedactName(k)
		if _, taken := out[name]; taken {
			return stored, true // two keys that mask alike: one value would be lost
		}
		now := v
		switch t := v.(type) {
		case string:
			m := memdRedactPair(k, memdRedactor.RestoreQuotes(t))
			now, changed = m, changed || m != t
		case json.Number:
			if m := memdRedactPair(k, t.String()); m != t.String() {
				now, changed = m, true
			}
		case nil, bool:
		default: // nested values come only from imports
			b, err := json.Marshal(t)
			if err != nil {
				return stored, true
			}
			m, broke := remaskText(string(b), true)
			kept = kept || broke
			if m != string(b) {
				now, changed = json.RawMessage(m), true
			}
		}
		out[name] = now
		changed = changed || name != k
	}
	if !changed {
		return stored, kept
	}
	b, err := json.Marshal(out)
	if err != nil {
		return stored, true
	}
	return string(b), kept
}

// changedRow is one row that masking changes: a value per column, not valid where it stays.
type changedRow struct {
	rid  int64
	vals []sql.NullString
}

type sqlQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// mainTables are the tables whose rows a rewrite carries over, by name.
func mainTables(db *sql.DB) (map[string][]dbColumn, []string, error) {
	all, err := dbTables(db)
	if err != nil {
		return nil, nil, err
	}
	tables := map[string][]dbColumn{}
	var names []string
	for name, cols := range all {
		if t := strings.TrimPrefix(name, "main."); t != name && !derivedTable(t) {
			tables[t] = cols
			names = append(names, t)
		}
	}
	sort.Strings(names)
	return tables, names, nil
}

// eachRowidRange calls fn for consecutive ranges of size rowids that cover table.
func eachRowidRange(ctx context.Context, conn *sql.Conn, table string, size int64, fn func(lo, hi int64) error) error {
	var last sql.NullInt64
	if err := conn.QueryRowContext(ctx, `SELECT max(rowid) FROM "`+table+`"`).Scan(&last); err != nil {
		return fmt.Errorf("read %s: %w", table, err)
	}
	for lo := int64(0); last.Valid && lo <= last.Int64; lo += size {
		if err := fn(lo, lo+size); err != nil {
			return err
		}
	}
	return nil
}

// maskTable masks the rows of one range again and returns those that change.
func maskTable(ctx context.Context, q sqlQuerier, table string, cols []string, lo, hi int64) (changes []changedRow, kept int, err error) {
	sel := make([]string, len(cols))
	for i, c := range cols {
		sel[i] = asText(c)
	}
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`SELECT rowid, %s FROM "%s" WHERE rowid >= %d AND rowid < %d`,
		strings.Join(sel, ", "), table, lo, hi))
	if err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", table, err)
	}
	defer rows.Close()
	var ids []int64
	var old [][]string
	for rows.Next() {
		var rid int64
		vals, ptrs := make([]string, len(cols)), make([]any, len(cols)+1)
		ptrs[0] = &rid
		for i := range vals {
			ptrs[i+1] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, 0, fmt.Errorf("read %s: %w", table, err)
		}
		ids, old = append(ids, rid), append(old, vals)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("read %s: %w", table, err)
	}

	out := make([]changedRow, len(ids))
	var next, broken atomic.Int64
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(ids); i = int(next.Add(1) - 1) {
				for c, v := range old[i] {
					now, left := remaskValue(table, cols[c], v)
					if left {
						broken.Add(1)
					}
					if now == v {
						continue
					}
					if out[i].vals == nil {
						out[i] = changedRow{ids[i], make([]sql.NullString, len(cols))}
					}
					out[i].vals[c] = sql.NullString{String: now, Valid: true}
				}
			}
		})
	}
	wg.Wait()
	return slices.DeleteFunc(out, func(r changedRow) bool { return r.vals == nil }), int(broken.Load()), nil
}

// maskAll masks every recorded text again and hands the rows that change to sink, which may
// be nil. It only reads.
func maskAll(ctx context.Context, conn *sql.Conn, tables map[string][]dbColumn, names []string, sink func(table string, cols []string, rows []changedRow) error) (*remaskPlan, error) {
	p := &remaskPlan{Counts: map[string]int{}}
	for _, t := range names {
		cols := remaskColumns(t, tables[t])
		if len(cols) == 0 {
			continue
		}
		err := eachRowidRange(ctx, conn, t, remaskReadChunk, func(lo, hi int64) error {
			rows, kept, err := maskTable(ctx, conn, t, cols, lo, hi)
			p.Kept += kept
			if err != nil || len(rows) == 0 {
				return err
			}
			p.Counts[t] += len(rows)
			if sink == nil {
				return nil
			}
			return sink(t, cols, rows)
		})
		if err != nil {
			return nil, err
		}
	}
	return p, rekeyCompactions(ctx, conn, p, sink)
}

// rekeyCompactions gives the compactions whose summaries change the key the same capture
// gets today (storeCompaction), so that it is not stored a second time. A key that is not the
// hash of the stored text (the text was cut, say) cannot be worked out again and stays.
func rekeyCompactions(ctx context.Context, conn *sql.Conn, p *remaskPlan, sink func(string, []string, []changedRow) error) error {
	rows, err := conn.QueryContext(ctx, `SELECT c.rowid, c.capture_key, c.session_id, coalesce(s.learned, '')
		FROM compactions c LEFT JOIN summaries s ON s.id = c.summary_id ORDER BY c.rowid`)
	if err != nil {
		return fmt.Errorf("read compactions: %w", err)
	}
	defer rows.Close()
	type compaction struct {
		rid                   int64
		key, session, learned string
	}
	var all []compaction
	taken := map[string]bool{}
	for rows.Next() {
		var c compaction
		if err := rows.Scan(&c.rid, &c.key, &c.session, &c.learned); err != nil {
			return fmt.Errorf("read compactions: %w", err)
		}
		all, taken[c.key] = append(all, c), true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read compactions: %w", err)
	}
	var out []changedRow
	for _, c := range all {
		now := memdRemask(c.learned)
		if now == c.learned {
			continue
		}
		key := compactKey(c.session, now)
		if c.key != compactKey(c.session, c.learned) || taken[key] {
			p.Unkeyed++
			continue
		}
		taken[key] = true
		out = append(out, changedRow{c.rid, []sql.NullString{{String: key, Valid: true}}})
	}
	if len(out) == 0 {
		return nil
	}
	p.Counts["compactions"] = len(out)
	if sink == nil {
		return nil
	}
	return sink("compactions", []string{"capture_key"}, out)
}

// planRemask counts what a remask of dir's database would change. It only reads.
func planRemask(ctx context.Context, db *sql.DB, dir string) (*remaskPlan, error) {
	tables, names, err := mainTables(db)
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	p, err := maskAll(ctx, conn, tables, names, nil)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(filepath.Join(dir, "memory.duckdb"))
	if err != nil {
		return nil, err
	}
	p.DBBytes = fi.Size()
	return p, nil
}

// remaskNeeds is the free space a remask of a database of size bytes asks for: one new copy
// with its search indexes. The old file is kept under a second name, which takes none.
func remaskNeeds(size int64) int64 { return 2*size + 64<<20 }

func remaskFreeFor(dir string, size int64) error {
	free, ok := memdFreeBytes(dir)
	if need := remaskNeeds(size); ok && free < need {
		return fmt.Errorf("not enough disk space: the rewrite needs about %d MB free, %d MB are", need>>20, free>>20)
	}
	return nil
}

func changedTable(t string) string { return `temp.main."remask_` + t + `"` }

// storeChanged puts the rows of one chunk into the connection's TEMP table for table.
func storeChanged(ctx context.Context, conn *sql.Conn, table string, cols []string, rows []changedRow) error {
	defs := make([]string, len(cols))
	for i, c := range cols {
		defs[i] = `"` + c + `" VARCHAR`
	}
	if _, err := conn.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS "remask_`+table+`" (rid BIGINT, `+strings.Join(defs, ", ")+`)`); err != nil {
		return fmt.Errorf("remember changes of %s: %w", table, err)
	}
	ins, err := conn.PrepareContext(ctx, `INSERT INTO `+changedTable(table)+` VALUES (?`+strings.Repeat(", ?", len(cols))+`)`)
	if err != nil {
		return fmt.Errorf("remember changes of %s: %w", table, err)
	}
	defer ins.Close()
	args := make([]any, len(cols)+1)
	for _, r := range rows {
		args[0] = r.rid
		for i, v := range r.vals {
			args[i+1] = v
		}
		if _, err := ins.ExecContext(ctx, args...); err != nil {
			return fmt.Errorf("remember changes of %s: %w", table, err)
		}
	}
	return nil
}

// filled is the SELECT that fills table in the new file: its rows, with the changed values.
func filled(table string, changed []string, where string) string {
	if len(changed) == 0 {
		return `SELECT t.* FROM "` + table + `" t` + where
	}
	repl := make([]string, len(changed))
	for i, c := range changed {
		repl[i] = `coalesce(r."` + c + `", t."` + c + `") AS "` + c + `"`
	}
	return `SELECT t.* REPLACE (` + strings.Join(repl, ", ") + `) FROM "` + table + `" t LEFT JOIN ` +
		changedTable(table) + ` r ON r.rid = t.rowid` + where
}

// checksum is the row count and an order-independent hash of the rows of a SELECT.
func checksum(ctx context.Context, q *sql.Conn, sel string) (string, error) {
	var sum string
	err := q.QueryRowContext(ctx, `SELECT concat_ws(' ', count(*), coalesce(bit_xor(hash(s)), 0), coalesce(sum(hash(s)::HUGEINT), 0)) FROM (`+sel+`) s`).Scan(&sum)
	return sum, err
}

// fillNewFile writes the new database at path: the schema of the live one, then its rows.
func fillNewFile(ctx context.Context, conn *sql.Conn, path string, names []string, changed map[string][]string) (err error) {
	var from string
	if err := conn.QueryRowContext(ctx, `SELECT current_database()`).Scan(&from); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `ATTACH `+sqlQuote(path)+` AS remask_target`); err != nil {
		return fmt.Errorf("attach new file: %w", err)
	}
	defer func() {
		if _, derr := conn.ExecContext(ctx, `DETACH remask_target`); err == nil {
			err = derr
		}
	}()
	if _, err := conn.ExecContext(ctx, `COPY FROM DATABASE "`+from+`" TO remask_target (SCHEMA)`); err != nil {
		return fmt.Errorf("copy schema: %w", err)
	}
	// The full-text indexes came along empty, and an existing index is never rebuilt:
	// drop them, so that opening the new file builds them from its rows.
	for _, t := range []string{"observations", "summaries"} {
		if _, err := conn.ExecContext(ctx, `DROP SCHEMA remask_target.fts_main_`+t+` CASCADE`); err != nil {
			return fmt.Errorf("drop empty search index %s: %w", t, err)
		}
	}
	for _, t := range names {
		// By rowid ranges, in order: some reads rely on the order rows were inserted in.
		err := eachRowidRange(ctx, conn, t, remaskCopyChunk, func(lo, hi int64) error {
			_, err := conn.ExecContext(ctx, `INSERT INTO remask_target.main."`+t+`" `+
				filled(t, changed[t], fmt.Sprintf(` WHERE t.rowid >= %d AND t.rowid < %d ORDER BY t.rowid`, lo, hi)))
			return err
		})
		if err != nil {
			return fmt.Errorf("copy %s: %w", t, err)
		}
	}
	if _, err := conn.ExecContext(ctx, `CHECKPOINT remask_target`); err != nil {
		return fmt.Errorf("checkpoint new file: %w", err)
	}
	return nil
}

// applyRemask rewrites dir's database with its text masked again. db is that database, open
// (its lock keeps every other process out until the swap is done). It returns what changed
// and the name the old file is kept under, "" when nothing changed. An error with that name
// means that the new file is in place, but the rename may not outlive a power cut.
func applyRemask(ctx context.Context, db *sql.DB, dir string) (p *remaskPlan, kept string, err error) {
	live := filepath.Join(dir, "memory.duckdb")
	fi, err := os.Stat(live)
	if err != nil {
		return nil, "", err
	}
	if err := remaskFreeFor(dir, fi.Size()); err != nil {
		return nil, "", err
	}
	tmp := filepath.Join(dir, forgetTmpName)
	if err := os.RemoveAll(tmp); err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(tmp)
	newDir := filepath.Join(tmp, "new")
	if err := os.MkdirAll(newDir, 0o700); err != nil {
		return nil, "", err
	}
	// What DuckDB spills holds recorded text; keep it where a killed run is cleaned up.
	if _, err := db.ExecContext(ctx, `SET GLOBAL temp_directory = `+sqlQuote(filepath.Join(tmp, "spill"))); err != nil {
		return nil, "", fmt.Errorf("set temp directory: %w", err)
	}
	if _, err := db.ExecContext(ctx, `CHECKPOINT`); err != nil {
		return nil, "", fmt.Errorf("checkpoint: %w", err)
	}
	tables, names, err := mainTables(db)
	if err != nil {
		return nil, "", err
	}
	// TEMP tables belong to one connection.
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, "", err
	}
	defer conn.Close()

	if err := memdForgetStep("mask"); err != nil {
		return nil, "", err
	}
	changed := map[string][]string{}
	p, err = maskAll(ctx, conn, tables, names, func(t string, cols []string, rows []changedRow) error {
		changed[t] = cols
		return storeChanged(ctx, conn, t, cols, rows)
	})
	if err != nil {
		return nil, "", err
	}
	p.DBBytes = fi.Size()
	if p.empty() {
		return p, "", nil
	}
	before, err := tableCounts(db)
	if err != nil {
		return nil, "", err
	}
	sums := map[string]string{}
	for _, t := range names {
		if sums[t], err = checksum(ctx, conn, filled(t, changed[t], "")); err != nil {
			return nil, "", fmt.Errorf("checksum %s: %w", t, err)
		}
	}

	if err := memdForgetStep("copy"); err != nil {
		return nil, "", err
	}
	next := filepath.Join(newDir, "memory.duckdb")
	if err := fillNewFile(ctx, conn, next, names, changed); err != nil {
		return nil, "", err
	}

	if err := memdForgetStep("index"); err != nil {
		return nil, "", err
	}
	ndb, err := openMemdDB(newDir) // builds the search indexes from the rows
	if err != nil {
		return nil, "", err
	}
	defer ndb.Close()
	if err := rawIndexAll(ctx, ndb); err != nil {
		return nil, "", fmt.Errorf("rebuild raw index: %w", err)
	}
	if _, err := ndb.ExecContext(ctx, `CHECKPOINT`); err != nil {
		return nil, "", fmt.Errorf("checkpoint new file: %w", err)
	}

	if err := memdForgetStep("verify"); err != nil {
		return nil, "", err
	}
	if err := verifyRemask(ctx, ndb, names, before, sums); err != nil {
		return nil, "", err
	}
	if err := ndb.Close(); err != nil {
		return nil, "", err
	}

	if err := memdForgetStep("link"); err != nil {
		return nil, "", err
	}
	// The old file gets a second name just before the new one takes its first.
	backups := filepath.Join(dir, backupDirName)
	if err := os.MkdirAll(backups, 0o700); err != nil {
		return nil, "", err
	}
	kept = filepath.Join(backups, remaskBackupPrefix+time.Now().UTC().Format("20060102-150405.000")+".duckdb")
	if err := os.Link(live, kept); err != nil {
		return nil, "", fmt.Errorf("keep a copy of the old database: %w", err)
	}
	if err = syncPath(backups); err == nil {
		err = memdForgetStep("swap")
	}
	if err == nil {
		err = swapDatabase(dir, next)
	}
	if err != nil {
		if now, serr := os.Stat(live); serr == nil && !os.SameFile(fi, now) {
			return p, kept, err
		}
		removeSelfLinks(dir)
		return nil, "", err
	}
	return p, kept, nil
}

// verifyRemask checks that every table of the new file has as many rows as the old one, and
// that they are the rows it was filled from.
func verifyRemask(ctx context.Context, ndb *sql.DB, names []string, before map[string]int, sums map[string]string) error {
	after, err := tableCounts(ndb)
	if err != nil {
		return err
	}
	conn, err := ndb.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	for _, t := range names {
		if after[t] != before[t] {
			return fmt.Errorf("the new file does not hold the rows of %s it should (%d rows, expected %d)", t, after[t], before[t])
		}
		got, err := checksum(ctx, conn, `SELECT * FROM "`+t+`"`)
		if err != nil {
			return fmt.Errorf("check %s: %w", t, err)
		}
		if got != sums[t] {
			return fmt.Errorf("the new file does not hold the rows of %s it should (%s, expected %s)", t, got, sums[t])
		}
	}
	return nil
}

// remaskCopies are the old databases that remask runs have kept.
func remaskCopies(dir string) []string {
	m, _ := filepath.Glob(filepath.Join(dir, backupDirName, remaskBackupPrefix+"*.duckdb"))
	sort.Strings(m)
	return m
}

// removeSelfLinks removes a copy that is only a second name of the live database, which a
// run killed before its swap leaves behind.
func removeSelfLinks(dir string) {
	live, err := os.Stat(filepath.Join(dir, "memory.duckdb"))
	if err != nil {
		return
	}
	for _, f := range remaskCopies(dir) {
		if fi, err := os.Stat(f); err == nil && os.SameFile(fi, live) {
			os.Remove(f)
		}
	}
}
