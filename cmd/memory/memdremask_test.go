package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Synthetic values: nothing here is a real secret.
const (
	quoteValue = "V1zqkumquatvalue"
	gluedValue = "BBBzqtailquince"
)

// damagedTexts are rows as older releases stored them: a tag where a shell quote was, with the
// value left readable beside it, and text glued to a quoted value.
func damagedTexts() (quote, glued string) {
	return `printf 'password='` + memdRedactor.Tag("secret", `\`) + `''` + quoteValue + `'\''`,
		`password='[secret:8d19d4]'` + gluedValue
}

func jsonText(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		panic(err)
	}
	return strings.TrimSpace(b.String())
}

// storedInput is a tool input as older releases stored it: they masked the JSON itself, so
// its tag is of the two backslashes JSON writes for one.
func storedInput(text string) string {
	return strings.ReplaceAll(jsonText(map[string]string{"command": text}), memdRedactor.Tag("secret", `\`), memdRedactor.Tag("secret", `\\`))
}

// seedDamaged puts both damaged forms in every kind of recorded text and returns the closed
// database's dir.
func seedDamaged(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", shortSockDir(t))
	t.Setenv("HOME", t.TempDir())
	db, dir := openTestMemd(t)
	quote, glued := damagedTexts()
	mustExec(t, db, `INSERT INTO sessions (session_id, project, cwd) VALUES ('s1','acme/widgets','/w')`)
	for i, text := range []string{quote, glued, "the harmless plan"} {
		id := string(rune('a' + i))
		mustExec(t, db, `INSERT INTO prompts (session_id, prompt_number, text, created_at) VALUES ('s1', ?, ?, TIMESTAMP '2026-10-01 10:00:00' + to_seconds(?))`, i, text, i)
		mustExec(t, db, `INSERT INTO tool_uses (session_id, tool_use_id, tool_name, input, output) VALUES ('s1', ?, 'Bash', ?, ?)`, "tu-"+id, storedInput(text), text)
		mustExec(t, db, `INSERT INTO replies (session_id, reply_key, text) VALUES ('s1', ?, ?)`, "r-"+id, text)
		mustExec(t, db, `INSERT INTO observations (session_id, project, title, narrative, facts, source, created_at) VALUES ('s1','acme/widgets', ?, ?, ?, 'live', TIMESTAMP '2026-10-01 11:00:00' + to_seconds(?))`,
			"note "+id, text, jsonText([]string{text}), i)
		mustExec(t, db, `INSERT INTO observation_files (observation_id, path, kind) VALUES (currval('observations_seq'), ?, 'read'), (currval('observations_seq'), ?, 'modified')`, "z-"+id, "a-"+id)
		mustExec(t, db, `INSERT INTO summaries (session_id, project, learned, source, created_at) VALUES ('s1','acme/widgets', ?, 'live', TIMESTAMP '2026-10-01 12:00:00' + to_seconds(?))`, text, i)
		mustExec(t, db, `INSERT INTO work_state (project, list_name, fields, created_at) VALUES ('acme/widgets','facts', ?, TIMESTAMP '2026-10-01 13:00:00' + to_seconds(?))`, jsonText(map[string]string{"note": text}), i)
		mustExec(t, db, `INSERT INTO queue (session_id, tool_use_id, state, reason) VALUES ('s1', ?, 'rejected', ?)`, "tu-"+id, text)
	}
	if err := rawIndexAll(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `CHECKPOINT`)
	db.Close()
	return dir
}

func runRemask(args ...string) (int, string) {
	var out bytes.Buffer
	code := memRemaskTo(args, &out, &out)
	return code, out.String()
}

// rowsHolding counts, per table, the rows with word in any column, search indexes included.
func rowsHolding(t *testing.T, dir, word string) map[string]int {
	t.Helper()
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tables, err := dbTables(db)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for name, cols := range tables {
		schema, table, _ := strings.Cut(name, ".")
		var parts []string
		for _, c := range cols {
			parts = append(parts, asText(c.name))
		}
		var n int
		q := `SELECT count(*) FROM "` + schema + `"."` + table + `" WHERE contains(lower(concat_ws(' ', ` + strings.Join(parts, ", ") + `)), ` + sqlQuote(strings.ToLower(word)) + `)`
		if err := db.QueryRow(q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if n > 0 {
			out[name] = n
		}
	}
	return out
}

func beforeCopies(dir string) []string {
	m, _ := filepath.Glob(filepath.Join(dir, "backups", "memory-before-remask-*.duckdb"))
	return m
}

func queryAll(t *testing.T, dir, q string) []string {
	t.Helper()
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	out, err := queryStrings(db, q)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMemdRemaskRemovesDamagedValues(t *testing.T) {
	dir := seedDamaged(t)
	live := filepath.Join(dir, "memory.duckdb")
	for _, v := range []string{quoteValue, gluedValue} {
		if len(rowsHolding(t, dir, v)) == 0 || len(fileHas(t, dir, v)) == 0 {
			t.Fatalf("test is blind: %s is not visible before remask", v)
		}
	}
	const orderQ = `SELECT observation_id || ' ' || path FROM observation_files ORDER BY rowid`
	order := queryAll(t, dir, orderQ)
	// Columns, defaults, constraints, indexes and sequences come across.
	const schemaQ = `SELECT concat_ws(' ', 'column', table_name, column_name, data_type, column_default, is_nullable) FROM duckdb_columns() WHERE schema_name = 'main'
		UNION ALL SELECT concat_ws(' ', 'constraint', table_name, constraint_text) FROM duckdb_constraints() WHERE schema_name = 'main'
		UNION ALL SELECT concat_ws(' ', 'index', sql) FROM duckdb_indexes()
		UNION ALL SELECT concat_ws(' ', 'sequence', sequence_name, start_value, increment_by) FROM duckdb_sequences()
		ORDER BY 1`
	schema := queryAll(t, dir, schemaQ)
	const rawQ = `SELECT count(*)::VARCHAR FROM rx_docs`
	raw := queryAll(t, dir, rawQ)

	code, out := runRemask("--yes")
	if code != 0 {
		t.Fatalf("remask %d:\n%s", code, out)
	}
	for _, v := range []string{quoteValue, gluedValue} {
		if got := rowsHolding(t, dir, v); len(got) != 0 {
			t.Errorf("%s still in %v", v, got)
		}
		if hits := fileHas(t, dir, v); len(hits) != 1 || !strings.Contains(hits[0], "memory-before-remask-") {
			t.Errorf("%s: files holding it = %v, want only the copy (not %s)", v, hits, live)
		}
	}
	copies := beforeCopies(dir)
	if len(copies) != 1 || !strings.Contains(out, copies[0]) {
		t.Fatalf("copies %v, output:\n%s", copies, out)
	}
	for _, want := range []string{"2 rows of prompts", "2 rows of tool_uses", "2 rows of work_state"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if got := queryAll(t, dir, orderQ); strings.Join(got, ";") != strings.Join(order, ";") {
		t.Errorf("rowid order changed: %v -> %v", order, got)
	}
	if got := queryAll(t, dir, schemaQ); !slices.Equal(got, schema) {
		t.Errorf("schema changed:\n%v\n%v", schema, got)
	}
	if got := queryAll(t, dir, rawQ); raw[0] == "0" || got[0] != raw[0] {
		t.Errorf("raw search index holds %s texts, want %s", got[0], raw[0])
	}
	// Rows with nothing to mask are as they were, and ids go on from where they were.
	if got := queryAll(t, dir, `SELECT text FROM prompts WHERE prompt_number = 2`); got[0] != "the harmless plan" {
		t.Errorf("untouched prompt = %q", got[0])
	}
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, seq := range []string{"observations_seq", "work_state_seq", "replies_seq"} {
		var n int
		if err := db.QueryRow(`SELECT nextval('` + seq + `')`).Scan(&n); err != nil || n != 4 {
			t.Errorf("%s: next = %d, %v; want 4", seq, n, err)
		}
	}
	mustExec(t, db, `INSERT INTO observations (title, narrative, source) VALUES ('after', 'freshzqword', 'live')`)
	ids, err := ftsSearch(db, "freshzqword")
	if err != nil || len(ids) != 1 {
		t.Errorf("search after remask: %v %v", ids, err)
	}
	if ids, err := ftsSearch(db, "harmless"); err != nil || len(ids) != 1 {
		t.Errorf("search index not rebuilt: %v %v", ids, err)
	}
}

// seedRows opens a fresh database, runs the statements and returns the closed database's dir.
func seedRows(t *testing.T, seed func(db *sql.DB)) string {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", shortSockDir(t))
	t.Setenv("HOME", t.TempDir())
	db, dir := openTestMemd(t)
	seed(db)
	mustExec(t, db, `CHECKPOINT`)
	db.Close()
	return dir
}

// work_state is masked key by key, as a write masks it, so a secret key name masks its value
// although the value alone shows nothing.
func TestMemdRemaskWorkStateByKey(t *testing.T) {
	const plain = `{ "note" : "nothing to mask",  "n": 3 }` // spacing no encoder writes
	dir := seedRows(t, func(db *sql.DB) {
		mustExec(t, db, `INSERT INTO work_state (list_name, fields) VALUES ('deploy', ?), ('password=`+quoteValue+`', '{}'), ('deploy', ?)`,
			plain, `{"password":"`+gluedValue+`","count":12345678901}`)
	})
	if code, out := runRemask("--yes"); code != 0 || !strings.Contains(out, "2 rows of work_state") {
		t.Fatalf("remask %d:\n%s", code, out)
	}
	got := queryAll(t, dir, `SELECT list_name || '|' || fields FROM work_state ORDER BY id`)
	if got[0] != "deploy|"+plain {
		t.Errorf("unchanged row rewritten: %q", got[0])
	}
	if strings.Contains(got[1], quoteValue) {
		t.Errorf("list name not masked: %q", got[1])
	}
	want := `deploy|{"count":12345678901,"password":` + jsonText(memdRedactPair("password", gluedValue)) + `}`
	if got[2] != want {
		t.Errorf("fields = %q, want %q", got[2], want)
	}
}

// A JSON column must stay JSON: where masking would break it, the old value stays and is counted.
func TestMemdRemaskKeepsJSONValid(t *testing.T) {
	const input = `{"password": 12345678}`
	if json.Valid([]byte(memdRemask(input))) {
		t.Fatal("test is blind: masking keeps this valid")
	}
	dir := seedRows(t, func(db *sql.DB) {
		mustExec(t, db, `INSERT INTO tool_uses (session_id, tool_use_id, input, output) VALUES ('s1','t1', ?, ?)`, input, input)
	})
	code, out := runRemask("--yes")
	if code != 0 || !strings.Contains(out, "1 value(s) not masked in full") {
		t.Fatalf("remask %d:\n%s", code, out)
	}
	if got := queryAll(t, dir, `SELECT input FROM tool_uses`); got[0] != input {
		t.Errorf("input = %q", got[0])
	}
	if got := queryAll(t, dir, `SELECT output FROM tool_uses`); got[0] != memdRemask(input) {
		t.Errorf("output, which is not JSON by contract, = %q", got[0])
	}
}

// A compaction is recognised by a hash of its masked summary: after a remask it must have the
// key that the same compaction gets today, or it is stored a second time.
func TestMemdRemaskRenewsCompactionKeys(t *testing.T) {
	quote, _ := damagedTexts()
	cut := quote + "\n[summary cut]"
	dir := seedRows(t, func(db *sql.DB) {
		mustExec(t, db, `INSERT INTO summaries (id, session_id, learned, source) VALUES (1,'s1',?,'live'), (2,'s2',?,'live')`, quote, cut)
		mustExec(t, db, `INSERT INTO compactions (capture_key, summary_id, session_id) VALUES (?, 1, 's1'), ('s2:of-the-full-text', 2, 's2')`,
			compactKey("s1", quote))
	})
	code, out := runRemask("--yes")
	if code != 0 || !strings.Contains(out, "1 compaction(s) keep their old key") {
		t.Fatalf("remask %d:\n%s", code, out)
	}
	want := []string{compactKey("s1", memdRemask(quote)), "s2:of-the-full-text"}
	if got := queryAll(t, dir, `SELECT capture_key FROM compactions ORDER BY summary_id`); !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	// The same compaction captured again is not stored twice.
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	isNew, err := storeCompaction(db, &compactRecord{SessionID: "s1", Summary: memdRemask(quote), Trigger: "auto"}, time.Now())
	if err != nil || isNew {
		t.Errorf("stored again: %v %v", isNew, err)
	}
}

// backedUp writes a notes backup of the damaged database, with a compaction in it.
func backedUp(t *testing.T) (dir, backup string) {
	t.Helper()
	dir = seedDamaged(t)
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	quote, _ := damagedTexts()
	mustExec(t, db, `INSERT INTO compactions (capture_key, summary_id, session_id)
		SELECT ?, id, 's1' FROM summaries WHERE learned = ?`, compactKey("s1", quote), quote)
	if backup, err = writeBackup(db, dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	return dir, backup
}

func restoreInto(t *testing.T, dir, backup string) map[string]int {
	t.Helper()
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	added, err := restoreFrom(db, dir, backup)
	if err != nil {
		t.Fatal(err)
	}
	return added
}

// A backup made before a remask holds the old text. Restoring it adds no row twice, whether
// the database has been remasked or not, and never brings the old text back.
func TestMemdRemaskRestore(t *testing.T) {
	t.Run("not remasked", func(t *testing.T) {
		dir, backup := backedUp(t)
		if added := restoreInto(t, dir, backup); len(added) != 0 {
			t.Errorf("added %v", added)
		}
	})
	t.Run("remasked", func(t *testing.T) {
		dir, backup := backedUp(t)
		if code, out := runRemask("--yes"); code != 0 {
			t.Fatalf("remask:\n%s", out)
		}
		if added := restoreInto(t, dir, backup); len(added) != 0 {
			t.Errorf("added %v", added)
		}
		if got := rowsHolding(t, dir, quoteValue); len(got) != 0 {
			t.Errorf("old text back in %v", got)
		}
	})
	t.Run("empty", func(t *testing.T) {
		_, backup := backedUp(t)
		dir := seedRows(t, func(*sql.DB) {})
		added := restoreInto(t, dir, backup)
		if added["observations"] != 3 || added["summaries"] != 3 || added["work_state"] != 3 || added["compactions"] != 1 || added["observation_files"] != 6 {
			t.Errorf("added %v", added)
		}
		for _, v := range []string{quoteValue, gluedValue} {
			if got := rowsHolding(t, dir, v); len(got) != 0 {
				t.Errorf("%s restored into %v", v, got)
			}
		}
		quote, _ := damagedTexts()
		if got := queryAll(t, dir, `SELECT capture_key FROM compactions`); got[0] != compactKey("s1", memdRemask(quote)) {
			t.Errorf("key %v", got)
		}
		if added := restoreInto(t, dir, backup); len(added) != 0 {
			t.Errorf("second restore added %v", added)
		}
	})
}

// The copy a remask keeps still holds everything, so forget must not say the text is gone.
func TestMemdRemaskForgetNamesTheCopy(t *testing.T) {
	for _, args := range [][]string{{"--match", "harmless plan"}, {"--project", "acme/widgets"}} {
		t.Run(args[0], func(t *testing.T) {
			dir := seedDamaged(t)
			t.Setenv("CLAUDECODE", "")
			if code, out := runRemask("--yes"); code != 0 {
				t.Fatalf("remask:\n%s", out)
			}
			copies := beforeCopies(dir)
			for _, yes := range [][]string{nil, {"--yes"}} {
				code, out := runForget(t, append(slices.Clone(args), yes...)...)
				if code != 0 || !strings.Contains(out, "NOT gone") || !strings.Contains(out, copies[0]) {
					t.Errorf("forget %v %d:\n%s", yes, code, out)
				}
			}
		})
	}
}

func dbFile(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "memory.duckdb"))
	if err != nil {
		t.Fatal(err)
	}
	return databaseID(dir) + " " + fmt.Sprintf("%x", sha256.Sum256(b))
}

func TestMemdRemaskPreviewChangesNothing(t *testing.T) {
	dir := seedDamaged(t)
	// The first open of a seeded database may still tidy it.
	rowsHolding(t, dir, quoteValue)
	before := dbFile(t, dir)
	code, out := runRemask()
	for _, want := range []string{"2 rows of prompts", "--yes", "MB free", "old text"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("preview %d lacks %q:\n%s", code, want, out)
		}
	}
	if dbFile(t, dir) != before || len(beforeCopies(dir)) != 0 {
		t.Error("preview changed the database or left a copy")
	}
}

func TestMemdRemaskNothingToDo(t *testing.T) {
	dir := seedRows(t, func(db *sql.DB) {
		mustExec(t, db, `INSERT INTO prompts (session_id, text) VALUES ('s1','the harmless plan')`)
	})
	id := databaseID(dir)
	code, out := runRemask("--yes")
	if code != 0 || !strings.Contains(out, "would change nothing") {
		t.Fatalf("remask %d:\n%s", code, out)
	}
	if databaseID(dir) != id || len(beforeCopies(dir)) != 0 {
		t.Error("rewritten for nothing")
	}
}

// A run killed between keeping the old file and replacing it leaves a second name of the live
// database, which is no copy of anything. The next run removes it, and no backup code takes
// it, or a real copy, for a backup.
func TestMemdRemaskStaleLink(t *testing.T) {
	dir := seedDamaged(t)
	os.MkdirAll(filepath.Join(dir, "backups"), 0o700)
	stale := filepath.Join(dir, "backups", "memory-before-remask-20200101-000000.000.duckdb")
	if err := os.Link(filepath.Join(dir, "memory.duckdb"), stale); err != nil {
		t.Fatal(err)
	}
	if code, out := runRemask("--yes"); code != 0 {
		t.Fatalf("remask:\n%s", out)
	}
	if copies := beforeCopies(dir); len(copies) != 1 || copies[0] == stale {
		t.Fatalf("copies = %v", copies)
	}
	if got := listBackups(dir); len(got) != 0 {
		t.Errorf("listBackups takes the copy: %v", got)
	}
	for range backupKeep + 2 {
		os.WriteFile(filepath.Join(dir, "backups", "notes-"+fmt.Sprint(time.Now().UnixNano())+".jsonl.gz"), nil, 0o600)
	}
	pruneBackups(dir)
	if len(beforeCopies(dir)) != 1 {
		t.Error("pruning removed the copy")
	}
}

// Every check comes before the database or the daemon is touched.
func TestMemdRemaskRefuses(t *testing.T) {
	for name, breakIt := range map[string]func(t *testing.T, dir string){
		"no disk space": func(t *testing.T, _ string) {
			old := memdFreeBytes
			memdFreeBytes = func(string) (int64, bool) { return 1 << 20, true }
			t.Cleanup(func() { memdFreeBytes = old })
		},
		"backups not writable": func(t *testing.T, dir string) {
			if os.Getuid() == 0 {
				t.Skip("root writes anywhere")
			}
			b := filepath.Join(dir, "backups")
			os.MkdirAll(b, 0o700)
			os.Chmod(b, 0o500)
			t.Cleanup(func() { os.Chmod(b, 0o700) })
		},
		"backups cannot be made": func(t *testing.T, dir string) {
			os.WriteFile(filepath.Join(dir, "backups"), nil, 0o600)
		},
		"a database that is a symlink": func(t *testing.T, dir string) {
			live, target := filepath.Join(dir, "memory.duckdb"), filepath.Join(t.TempDir(), "real.duckdb")
			if err := errors.Join(os.Rename(live, target), os.Symlink(target, live)); err != nil {
				t.Fatal(err)
			}
		},
		"a daemon holds the lock": func(t *testing.T, dir string) {
			release, err := lockMaintenance(dir, syscall.LOCK_SH)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(release)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := seedDamaged(t)
			id := databaseID(dir)
			breakIt(t, dir)
			code, out := runRemask("--yes")
			if code == 0 {
				t.Fatalf("remask went ahead:\n%s", out)
			}
			if databaseID(dir) != id {
				t.Error("database replaced")
			}
		})
	}
}

// A failure at any step leaves the old database, and no second name of it.
func TestMemdRemaskFailsAtEachStep(t *testing.T) {
	for _, step := range remaskSteps {
		t.Run(step, func(t *testing.T) {
			dir := seedDamaged(t)
			id := databaseID(dir)
			memdForgetStep = func(s string) error {
				if s == step {
					return errors.New("boom at " + s)
				}
				return nil
			}
			defer func() { memdForgetStep = func(string) error { return nil } }()
			code, out := runRemask("--yes")
			if code == 0 || !strings.Contains(out, "boom at "+step) || !strings.Contains(out, "unchanged") {
				t.Fatalf("remask %d:\n%s", code, out)
			}
			if databaseID(dir) != id || len(beforeCopies(dir)) != 0 || len(rowsHolding(t, dir, quoteValue)) == 0 {
				t.Errorf("not left as it was: copies %v", beforeCopies(dir))
			}
			if _, err := os.Stat(filepath.Join(dir, forgetTmpName)); !os.IsNotExist(err) {
				t.Errorf("work directory left: %v", err)
			}
		})
	}
}

// Once the new file has its name the database is no longer "unchanged", even if the rename
// could not be synced.
func TestMemdRemaskReportsASwapThatDidNotSync(t *testing.T) {
	dir := seedDamaged(t)
	id := databaseID(dir)
	memdForgetStep = func(s string) error {
		if s == "sync" {
			return errors.New("boom at sync")
		}
		return nil
	}
	defer func() { memdForgetStep = func(string) error { return nil } }()
	code, out := runRemask("--yes")
	copies := beforeCopies(dir)
	if databaseID(dir) == id || len(copies) != 1 {
		t.Fatalf("test is blind: not swapped, copies %v", copies)
	}
	if code == 0 || !strings.Contains(out, "boom at sync") || strings.Contains(out, "unchanged") || !strings.Contains(out, copies[0]) {
		t.Errorf("remask %d:\n%s", code, out)
	}
}

// A JSON text that has to be masked string by string is masked in full, so it is not reported
// as left alone and a second run has nothing to do.
func TestMemdRemaskOnceIsEnough(t *testing.T) {
	seedDamaged(t)
	if code, out := runRemask("--yes"); code != 0 || strings.Contains(out, "value(s)") {
		t.Fatalf("remask %d:\n%s", code, out)
	}
	if code, out := runRemask(); code != 0 || !strings.Contains(out, "would change nothing") {
		t.Errorf("second run %d:\n%s", code, out)
	}
}

// The printed command deletes every copy, the ones of earlier runs too.
func TestMemdRemaskPrintsHowToDeleteEveryCopy(t *testing.T) {
	dir := seedDamaged(t)
	if code, out := runRemask("--yes"); code != 0 {
		t.Fatalf("remask:\n%s", out)
	}
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, glued := damagedTexts()
	mustExec(t, db, `INSERT INTO prompts (session_id, text) VALUES ('s2', ?)`, glued)
	db.Close()
	code, out := runRemask("--yes")
	if code != 0 || len(beforeCopies(dir)) != 2 {
		t.Fatalf("second remask %d, copies %v:\n%s", code, beforeCopies(dir), out)
	}
	_, rm, _ := strings.Cut(out, "\n  rm ")
	rm, _, _ = strings.Cut(rm, "\n")
	exec.Command("sh", "-c", "rm -f "+rm).Run()
	if left := beforeCopies(dir); len(left) != 0 {
		t.Errorf("rm %s leaves %v", rm, left)
	}
}

func TestMemdRemaskKilledChild(t *testing.T) {
	dir, step := os.Getenv(childDirEnv), os.Getenv(childKillEnv)
	if dir == "" || step == "" {
		t.Skip("runs as a child of TestMemdRemaskKilled")
	}
	t.Setenv("MEMORY_DIR", dir)
	memdForgetStep = func(s string) error {
		if s == step {
			syscall.Kill(os.Getpid(), syscall.SIGKILL)
			time.Sleep(time.Minute)
		}
		return nil
	}
	runRemask("--yes")
	t.Fatal("survived the kill")
}

func TestMemdRemaskKilled(t *testing.T) {
	for _, step := range remaskSteps {
		t.Run(step, func(t *testing.T) {
			dir := seedDamaged(t)
			cmd := exec.Command(os.Args[0], "-test.run=^TestMemdRemaskKilledChild$")
			cmd.Env = append(os.Environ(), childDirEnv+"="+dir, childKillEnv+"="+step)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(err.Error(), "killed") {
				t.Fatalf("child: %v\n%s", err, out)
			}
			if got := queryAll(t, dir, `SELECT count(*)::VARCHAR FROM observations`); got[0] != "3" {
				t.Errorf("after the kill: %v observations", got)
			}
			// The next run works and clears what the killed one left.
			if code, out := runRemask("--yes"); code != 0 {
				t.Fatalf("second remask:\n%s", out)
			}
			if got := rowsHolding(t, dir, quoteValue); len(got) != 0 {
				t.Errorf("still in %v", got)
			}
			if copies := beforeCopies(dir); len(copies) != 1 {
				t.Errorf("copies = %v", copies)
			}
			if _, err := os.Stat(filepath.Join(dir, forgetTmpName)); !os.IsNotExist(err) {
				t.Errorf("work directory left: %v", err)
			}
		})
	}
}

func TestMemdRemaskWithDaemonUp(t *testing.T) {
	dir := seedDamaged(t)
	alive := memdPidAlive
	memdPidAlive = func(int) bool { return false } // the "daemon" is this test process
	t.Cleanup(func() { memdPidAlive = alive })
	sock, _ := startTestDaemon(t, dir)

	code, out := runRemask()
	if code != 0 || !strings.Contains(out, "2 rows of prompts") {
		t.Fatalf("preview with the daemon up %d:\n%s", code, out)
	}
	if _, err := memGet(sock, "/healthz", time.Second); err != nil {
		t.Fatalf("a preview stopped the daemon: %v", err)
	}
	code, out = runRemask("--yes")
	if code != 0 || !strings.Contains(out, "next Claude Code session you start") {
		t.Fatalf("remask with the daemon up %d:\n%s", code, out)
	}
	if _, err := memGet(sock, "/healthz", time.Second); err == nil {
		t.Error("a daemon answers after the remask")
	}
	if got := rowsHolding(t, dir, quoteValue); len(got) != 0 {
		t.Errorf("still in %v", got)
	}
}

// A new file that does not hold what it should is never swapped in: a row gone, or one that
// differs.
func TestMemdRemaskVerifiesTheNewFile(t *testing.T) {
	for name, tamper := range map[string]string{
		"row gone":    `DELETE FROM prompts WHERE prompt_number = 2`,
		"row changed": `UPDATE prompts SET text = 'other' WHERE prompt_number = 2`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := seedDamaged(t)
			id := databaseID(dir)
			memdForgetStep = func(s string) error {
				if s == "index" {
					db, err := openMemdDB(filepath.Join(dir, forgetTmpName, "new"))
					if err != nil {
						return err
					}
					defer db.Close()
					mustExec(t, db, tamper)
				}
				return nil
			}
			defer func() { memdForgetStep = func(string) error { return nil } }()
			code, out := runRemask("--yes")
			if code == 0 || !strings.Contains(out, "rows of prompts it should") || databaseID(dir) != id {
				t.Fatalf("remask %d:\n%s", code, out)
			}
		})
	}
}
