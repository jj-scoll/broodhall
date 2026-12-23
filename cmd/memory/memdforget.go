package main

// `memory forget`: removes recorded text for good, only when asked.
//
// Deleting rows is not enough: DuckDB keeps deleted values in the file's blocks, and the
// search indexes keep their words. So the database is copied, the rows are deleted from the
// copy, the copy is copied into a second new file, that file is searched for the text and its
// row counts checked, and only then is it renamed over the original. The original is never
// written to, so a crash or a full disk at any step leaves it as it was.
//
// What is forgotten is listed (ids only, no text) so that tailing and `memory import` do not
// read it in again from Claude Code's transcripts.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	forgetTmpName  = "forget.tmp"
	forgetMinMatch = 4
)

type forgetSpec struct {
	Session, Project, Match string
}

func (s forgetSpec) validate() error {
	n := 0
	for _, v := range []string{s.Session, s.Project, s.Match} {
		if v != "" {
			n++
		}
	}
	switch {
	case n != 1:
		return fmt.Errorf("give exactly one of --session, --project or --match")
	case s.Match != "" && len(strings.TrimSpace(s.Match)) < forgetMinMatch:
		return fmt.Errorf("--match needs at least %d characters: a shorter text is in most records", forgetMinMatch)
	case s.Session != "" && len(s.Session) < forgetMinMatch:
		return fmt.Errorf("--session needs at least %d characters of the id", forgetMinMatch)
	}
	return nil
}

type forgottenKey struct{ Kind, Key string }

type forgetPlan struct {
	Spec     forgetSpec
	Sessions []string       // whole sessions removed, never read in again
	Scope    []string       // sessions whose rows without a project of their own are removed
	Counts   map[string]int // rows removed per table
	Samples  []string
	Files    []string // files in the state dir to remove

	Keys       []string // project keys, for --project
	Removed    []string // identities of the removed notes and summaries
	Backups    []string // kept backups that hold some of it
	BackupRows int
	BadBackups []string // unreadable, so left as they are
	Partial    []string // half-written backups, removed

	Project string   // the project --project resolved to
	Skipped []string // other projects and keys the name could mean, left alone
	Left    []string // other places that keep the --match text
	Logs    []string // log files with lines to take out
	Already bool     // the named session was forgotten before
	Kept    []string // columns that hold the --match text and are not removed
	Rows    []string // a hash per row and file removed, to tell what a preview showed

	Observations int   // notes in the database, for the time estimate
	DBBytes      int64 // size of the database file

	where map[string]string // table -> predicate selecting the rows to remove
	keys  []forgottenKey
}

func (p *forgetPlan) empty() bool {
	return len(p.Counts) == 0 && len(p.Files) == 0 && len(p.Sessions) == 0 && p.BackupRows == 0 && len(p.Partial) == 0 && len(p.Logs) == 0
}

// memdForgetStep is called before each step that could fail; tests make it fail there.
var memdForgetStep = func(string) error { return nil }

var forgetSteps = []string{"copy", "delete", "rewrite", "index", "bytes", "backups", "verify", "swap"}

// derivedTable reports the search indexes, rebuilt from the rows that remain.
func derivedTable(t string) bool {
	return strings.HasPrefix(t, "ox_") || strings.HasPrefix(t, "sx_") || strings.HasPrefix(t, "rx_")
}

// keptByForget are tables a forget never deletes from: they hold ids only.
func keptByForget(t string) bool {
	return derivedTable(t) || t == "forgotten_sessions" || t == "forgotten_rows" || t == "daemon_probe"
}

type dbColumn struct{ name, typ string }

// dbTables lists the columns of every table of the database, keyed "schema.table".
func dbTables(db *sql.DB) (map[string][]dbColumn, error) {
	rows, err := db.Query(`SELECT schema_name, table_name, column_name, data_type FROM duckdb_columns()
		WHERE database_name = current_database() AND NOT internal
		  AND (schema_name, table_name) IN (SELECT schema_name, table_name FROM duckdb_tables() WHERE database_name = current_database())
		ORDER BY schema_name, table_name, column_index`)
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	defer rows.Close()
	out := map[string][]dbColumn{}
	for rows.Next() {
		var s, t, c, typ string
		if err := rows.Scan(&s, &t, &c, &typ); err != nil {
			return nil, fmt.Errorf("list tables: %w", err)
		}
		out[s+"."+t] = append(out[s+"."+t], dbColumn{c, typ})
	}
	return out, rows.Err()
}

func hasColumn(cols []dbColumn, name string) bool {
	return slices.ContainsFunc(cols, func(c dbColumn) bool { return c.name == name })
}

func sqlIn(col string, vals []string) string {
	if len(vals) == 0 {
		return "false"
	}
	q := make([]string, len(vals))
	for i, v := range vals {
		q[i] = sqlQuote(v)
	}
	return col + " IN (" + strings.Join(q, ",") + ")"
}

func orPred(parts ...string) string {
	var keep []string
	for _, p := range parts {
		if p != "" && p != "false" {
			keep = append(keep, "("+p+")")
		}
	}
	if len(keep) == 0 {
		return "false"
	}
	return strings.Join(keep, " OR ")
}

// forgetMetadata are the columns that say where and how something was recorded. --match reads
// every other text column: what was typed, run, answered and written down.
var forgetMetadata = map[string]bool{
	"session_id": true, "project": true, "origin_project": true, "old_key": true, "new_key": true,
	"cwd": true, "git_branch": true, "path": true, "copy_path": true, "model": true, "generated_by_model": true,
	"tool_name": true, "tool_use_id": true, "reply_key": true, "capture_key": true, "dedupe_key": true,
	"forked_from": true, "root_uuid": true, "kind": true, "source": true, "type": true, "raw_type": true,
	"state": true, "trigger": true, "prompt_version": true, "service_tier": true, "message_id": true,
	"request_id": true, "agent_id": true, "reset_kind": true, "table_name": true, "last_outcome": true,
}

func isText(c dbColumn) bool { return c.typ == "VARCHAR" || c.typ == "JSON" }

// textColumns are the columns of recorded text.
func textColumns(cols []dbColumn) []string {
	var out []string
	for _, c := range cols {
		if isText(c) && !forgetMetadata[c.name] {
			out = append(out, c.name)
		}
	}
	return out
}

func asText(column string) string { return `coalesce(CAST("` + column + `" AS VARCHAR), '')` }

// idExpr is a hash naming a row of the table, the same in a copy of the database.
func idExpr(table string, cols []dbColumn) string {
	names := idColumns[table]
	if names == nil && hasColumn(cols, "id") {
		names = []string{"id"}
	}
	if names == nil {
		for _, c := range cols {
			names = append(names, c.name)
		}
	}
	expr := make([]string, len(names))
	for i, n := range names {
		expr[i] = asText(n)
	}
	return "md5(concat_ws(chr(31), " + sqlQuote(table) + ", " + strings.Join(expr, ", ") + "))"
}

// matchedIDs returns the idExpr of each row of from holding the text in what was recorded.
// The comparing is done here, not in SQL, which cannot undo JSON escaping.
func matchedIDs(db *sql.DB, from, table string, cols []dbColumn, term string) ([]string, error) {
	text := textColumns(cols)
	if len(text) == 0 {
		return nil, nil
	}
	sel := []string{idExpr(table, cols)}
	for _, c := range text {
		sel = append(sel, asText(c))
	}
	rows, err := db.Query("SELECT " + strings.Join(sel, ", ") + " FROM " + from)
	if err != nil {
		return nil, fmt.Errorf("search %s: %w", table, err)
	}
	defer rows.Close()
	vals, ptrs := make([]string, len(sel)), make([]any, len(sel))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	var out []string
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("search %s: %w", table, err)
		}
		if slices.ContainsFunc(vals[1:], func(v string) bool { return holdsText(v, term) }) {
			out = append(out, vals[0])
		}
	}
	return out, rows.Err()
}

// forgetTarget is what the spec names: whole sessions, the sessions whose rows without a
// project go, and for --project the project and its keys.
type forgetTarget struct {
	sessions, scope, keys, skipped []string
	project                        string
}

// rowsUnion selects cols from every table that has all of need and that a forget deletes from.
func rowsUnion(tables map[string][]dbColumn, cols string, need ...string) string {
	var parts []string
	for name, have := range tables {
		t := strings.TrimPrefix(name, "main.")
		if t == name || keptByForget(t) && t != "forgotten_sessions" {
			continue
		}
		if !slices.ContainsFunc(need, func(n string) bool { return !hasColumn(have, n) }) {
			parts = append(parts, fmt.Sprintf(`SELECT %s FROM "%s"`, cols, t))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, " UNION ALL ")
}

func resolveSession(db *sql.DB, tables map[string][]dbColumn, want string) (string, error) {
	all, err := queryStrings(db, "SELECT DISTINCT session_id FROM ("+rowsUnion(tables, "session_id", "session_id")+")")
	if err != nil {
		return "", err
	}
	if slices.Contains(all, want) {
		return want, nil
	}
	hits := slices.DeleteFunc(all, func(v string) bool { return !strings.HasPrefix(v, want) })
	sort.Strings(hits)
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return "", fmt.Errorf("no recorded session matches %q", want)
	}
	return "", fmt.Errorf("%q matches %d sessions, name one: %s", want, len(hits), strings.Join(hits, ", "))
}

// forgetProject finds the one project want names: a key in full, or its last part. skipped
// are other projects ending in want when want is itself a key.
func forgetProject(db *sql.DB, tables map[string][]dbColumn, want string) (project string, skipped []string, err error) {
	all, err := queryStrings(db, "SELECT DISTINCT project FROM ("+rowsUnion(tables, "project", "project")+")")
	if err != nil {
		return "", nil, err
	}
	hits := slices.DeleteFunc(all, func(v string) bool { return v != want && !strings.HasSuffix(v, "/"+want) })
	sort.Strings(hits)
	// A key that is only the older name of another hit is that project.
	var names []string
	for _, h := range hits {
		if !slices.ContainsFunc(hits, func(other string) bool { return other != h && slices.Contains(projectKeys(db, other), h) }) {
			names = append(names, h)
		}
	}
	switch {
	case slices.Contains(names, want):
		return want, slices.DeleteFunc(names, func(v string) bool { return v == want }), nil
	case len(names) == 1:
		return names[0], nil, nil
	case len(names) == 0:
		return "", nil, fmt.Errorf("no recorded project matches %q", want)
	}
	return "", nil, fmt.Errorf("%q matches %d projects, name one in full: %s", want, len(names), strings.Join(names, ", "))
}

// forks follows forked_from to the end. Recorded forks of a forgotten session hold its lines.
func forks(db *sql.DB, ids []string) ([]string, error) {
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	for next := ids; len(next) > 0; {
		found, err := queryStrings(db, "SELECT session_id FROM sessions WHERE "+sqlIn("forked_from", next))
		if err != nil {
			return nil, err
		}
		next = slices.DeleteFunc(found, func(id string) bool { return seen[id] }) // the cycle guard
		for _, id := range next {
			seen[id] = true
		}
		ids = append(ids, next...)
	}
	return ids, nil
}

// forgetSessionIDs resolves what the spec names. --match removes rows, never a session.
func forgetSessionIDs(db *sql.DB, tables map[string][]dbColumn, spec forgetSpec) (t forgetTarget, err error) {
	switch {
	case spec.Session != "":
		id, err := resolveSession(db, tables, spec.Session)
		if err != nil {
			return t, err
		}
		if t.sessions, err = forks(db, []string{id}); err != nil {
			return t, err
		}
		sort.Strings(t.sessions)
		t.scope = t.sessions
	case spec.Project != "":
		if t.project, t.skipped, err = forgetProject(db, tables, spec.Project); err != nil {
			return t, err
		}
		// An older key that two projects share belongs to neither for sure.
		for _, k := range projectKeys(db, t.project) {
			var owners int
			if err := db.QueryRow(`SELECT count(DISTINCT new_key) FROM project_aliases WHERE old_key = ?`, k).Scan(&owners); err != nil {
				return t, err
			}
			if k != t.project && owners > 1 {
				t.skipped = append(t.skipped, k)
				continue
			}
			t.keys = append(t.keys, k)
		}
		rows := "(" + rowsUnion(tables, "session_id, project", "session_id", "project") + ")"
		touched, err := queryStrings(db, "SELECT DISTINCT session_id FROM "+rows+" WHERE "+sqlIn("project", t.keys))
		if err != nil {
			return t, err
		}
		// A session that also wrote for another project, or for every project, is not
		// removed whole: only this project's rows of it go.
		others, err := queryStrings(db, "SELECT DISTINCT session_id FROM "+rows+" WHERE project <> '' AND NOT ("+sqlIn("project", t.keys)+")")
		if err != nil {
			return t, err
		}
		own, err := queryStrings(db, "SELECT session_id FROM sessions WHERE "+sqlIn("project", t.keys))
		if err != nil {
			return t, err
		}
		other := map[string]bool{}
		for _, id := range others {
			other[id] = true
		}
		sort.Strings(touched)
		t.sessions = slices.DeleteFunc(touched, func(id string) bool { return other[id] })
		t.scope = append(own, t.sessions...)
		sort.Strings(t.scope)
		t.scope = slices.Compact(t.scope)
	}
	return t, nil
}

// idColumns name a row of a table that has no id column.
var idColumns = map[string][]string{
	"sessions": {"session_id"}, "summary_requests": {"session_id"}, "compactions": {"capture_key"},
	"observation_files": {"observation_id", "path", "kind"}, "project_aliases": {"old_key", "new_key"},
	"api_usage": {"message_id", "request_id"}, "transcript_offsets": {"path"}, "import_files": {"path"},
}

// rowHashes is what a preview remembers of each row it lists: which row, and what it said.
func rowHashes(db *sql.DB, table string, cols []dbColumn, where string) ([]string, error) {
	expr := []string{idExpr(table, cols)}
	for _, c := range append(textColumns(cols), "session_id", "project") {
		if hasColumn(cols, c) {
			expr = append(expr, asText(c))
		}
	}
	return queryStrings(db, fmt.Sprintf(`SELECT md5(concat_ws(chr(31), %s)) FROM "%s" WHERE %s`,
		strings.Join(expr, ", "), table, where))
}

// keptMatches lists the columns that hold the --match text in rows that stay.
func keptMatches(db *sql.DB, tables map[string][]dbColumn, p *forgetPlan) error {
	for name, cols := range tables {
		t := strings.TrimPrefix(name, "main.")
		if t == name || derivedTable(t) {
			continue
		}
		stays := "true"
		if w := p.where[t]; w != "" {
			stays = "NOT coalesce((" + w + "), false)"
		}
		for _, c := range cols {
			if !isText(c) || !forgetMetadata[c.name] {
				continue
			}
			values, err := queryStrings(db, fmt.Sprintf(`SELECT %s FROM "%s" WHERE %s`, asText(c.name), t, stays))
			if err != nil {
				return fmt.Errorf("search %s.%s: %w", t, c.name, err)
			}
			n := 0
			for _, v := range values {
				if holdsText(v, p.Spec.Match) {
					n++
				}
			}
			if n > 0 {
				p.Kept = append(p.Kept, fmt.Sprintf("%s.%s (%d row(s))", t, c.name, n))
			}
		}
	}
	sort.Strings(p.Kept)
	return nil
}

var logNames = []string{"memory.log", "memory.log.1", daemonErrorName}

// searchFiles looks for the text in the files that are not rows: the logs, which are
// rewritten without it, and the file copies older releases saved, which are the user's to
// delete.
func searchFiles(dir string, p *forgetPlan) {
	for _, name := range logNames {
		path := filepath.Join(dir, name)
		if b, err := os.ReadFile(path); err == nil && holdsText(string(b), p.Spec.Match) {
			p.Logs = append(p.Logs, path)
		}
	}
	filepath.WalkDir(filepath.Join(dir, "deliverables"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || slices.Contains(p.Files, path) {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil || holdsText(path+"\n"+string(b), p.Spec.Match) {
			p.Left = append(p.Left, path) // one that cannot be read may hold it
		}
		return nil
	})
}

// planForget works out what a forget would remove. It only reads.
func planForget(db *sql.DB, dir string, spec forgetSpec) (*forgetPlan, error) {
	if err := spec.validate(); err != nil {
		return nil, err
	}
	tables, err := dbTables(db)
	if err != nil {
		return nil, err
	}
	p := &forgetPlan{Spec: spec, Counts: map[string]int{}, where: map[string]string{}}
	target, err := forgetSessionIDs(db, tables, spec)
	if err != nil {
		return nil, err
	}
	p.Sessions, p.Scope, p.Keys = target.sessions, target.scope, target.keys
	p.Project, p.Skipped = target.project, target.skipped
	ids, keys := p.Scope, p.Keys
	// With --project, a row that names another project stays even in one of its sessions.
	ofProject := "true"
	if keys != nil {
		ofProject = orPred("project = ''", sqlIn("project", keys))
	}
	// The rows each table gives up by its own columns.
	own := map[string]string{}
	for name, cols := range tables {
		t := strings.TrimPrefix(name, "main.")
		if t == name || keptByForget(t) {
			continue
		}
		var parts []string
		if hasColumn(cols, "session_id") {
			in := sqlIn("session_id", ids)
			if keys != nil && hasColumn(cols, "project") && in != "false" {
				in += " AND project = ''"
			}
			parts = append(parts, in)
		}
		if keys != nil && hasColumn(cols, "project") {
			parts = append(parts, sqlIn("project", keys))
		}
		if keys != nil && t == "project_aliases" {
			parts = append(parts, sqlIn("old_key", keys), sqlIn("new_key", keys))
		}
		if spec.Match != "" {
			ids, err := matchedIDs(db, `"`+t+`"`, t, cols, spec.Match)
			if err != nil {
				return nil, err
			}
			parts = append(parts, sqlIn(idExpr(t, cols), ids))
		}
		if t == "import_files" {
			for _, id := range ids {
				parts = append(parts, "contains(path, "+sqlQuote(id)+")")
			}
		}
		own[t] = orPred(parts...)
	}
	// Rows that hang off removed rows.
	get := func(q string) ([]string, error) { return queryStrings(db, q) }
	toolPred := own["tool_uses"]
	removedTool := "(session_id, tool_use_id) IN (SELECT session_id, tool_use_id FROM tool_uses WHERE " + toolPred + ")"
	dedupe, err := get("SELECT dedupe_key FROM queue WHERE dedupe_key <> '' AND " + removedTool)
	if err != nil {
		return nil, err
	}
	obsIDs, err := get(fmt.Sprintf(`SELECT CAST(id AS VARCHAR) FROM observations WHERE %s
		UNION SELECT CAST(observation_id AS VARCHAR) FROM observation_files WHERE %s`,
		orPred(own["observations"], "("+sqlIn("dedupe_key", dedupe)+") AND ("+ofProject+")"), own["observation_files"]))
	if err != nil {
		return nil, err
	}
	sumIDs, err := get(fmt.Sprintf(`SELECT CAST(id AS VARCHAR) FROM summaries WHERE %s
		UNION SELECT CAST(id AS VARCHAR) FROM summaries WHERE (%s) AND id IN (SELECT summary_id FROM compactions WHERE %s)`,
		own["summaries"], ofProject, own["compactions"]))
	if err != nil {
		return nil, err
	}
	own["observations"] = inNumbers("id", obsIDs)
	own["observation_files"] = orPred(own["observation_files"], inNumbers("observation_id", obsIDs))
	own["summaries"] = inNumbers("id", sumIDs)
	own["compactions"] = orPred(own["compactions"], inNumbers("summary_id", sumIDs))
	queueIDs, err := get("SELECT CAST(id AS VARCHAR) FROM queue WHERE " + orPred(own["queue"], removedTool))
	if err != nil {
		return nil, err
	}
	own["queue"] = inNumbers("id", queueIDs)

	for t, w := range own {
		if w == "false" {
			continue
		}
		var n int
		if err := db.QueryRow(fmt.Sprintf(`SELECT count(*) FROM "%s" WHERE %s`, t, w)).Scan(&n); err != nil {
			return nil, fmt.Errorf("count %s: %w", t, err)
		}
		if n > 0 {
			p.Counts[t], p.where[t] = n, w
			hashes, err := rowHashes(db, t, tables["main."+t], w)
			if err != nil {
				return nil, fmt.Errorf("list %s: %w", t, err)
			}
			p.Rows = append(p.Rows, hashes...)
		}
	}
	if spec.Match != "" {
		if err := keptMatches(db, tables, p); err != nil {
			return nil, err
		}
	}
	for t, q := range map[string]string{
		"prompts":     `SELECT 'prompt', CAST(created_at AS VARCHAR) FROM prompts`,
		"tool_uses":   `SELECT 'tool_use', tool_use_id FROM tool_uses`,
		"replies":     `SELECT 'reply', reply_key FROM replies`,
		"compactions": `SELECT 'compaction', capture_key FROM compactions`,
	} {
		if p.where[t] == "" {
			continue
		}
		rows, err := db.Query(q + " WHERE " + p.where[t])
		if err != nil {
			return nil, fmt.Errorf("list removed %s: %w", t, err)
		}
		for rows.Next() {
			var k forgottenKey
			if err := rows.Scan(&k.Kind, &k.Key); err != nil {
				rows.Close()
				return nil, err
			}
			p.keys = append(p.keys, k)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	for _, t := range []string{"observations", "summaries"} {
		if p.where[t] == "" {
			continue
		}
		cols := strings.Join(backupIdentity[t], ", ")
		rows, err := db.Query("SELECT " + cols + " FROM " + t + " WHERE " + p.where[t])
		if err != nil {
			return nil, fmt.Errorf("list removed %s: %w", t, err)
		}
		vals, ptrs := make([]any, len(backupIdentity[t])), make([]any, len(backupIdentity[t]))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return nil, err
			}
			row := map[string]any{}
			for i, c := range backupIdentity[t] {
				if at, ok := vals[i].(time.Time); ok {
					row[c] = memdTS(at)
				} else {
					row[c] = vals[i]
				}
			}
			p.Removed = append(p.Removed, t+"\x00"+identityOf(t, row))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	for _, q := range []struct{ t, q string }{
		{"observations", `SELECT 'note: ' || title FROM observations`},
		{"prompts", `SELECT 'prompt: ' || left(replace(text, chr(10), ' '), 80) FROM prompts`},
		{"work_state", `SELECT 'to-do/fact: ' || list_name || ' ' || left(fields, 80) FROM work_state`},
	} {
		if p.where[q.t] != "" {
			s, err := get(q.q + " WHERE " + p.where[q.t] + " ORDER BY 1 LIMIT 3")
			if err != nil {
				return nil, err
			}
			p.Samples = append(p.Samples, s...)
		}
	}
	if p.where["deliverables"] != "" {
		files, err := get("SELECT copy_path FROM deliverables WHERE " + p.where["deliverables"])
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if rel, err := filepath.Rel(dir, f); err == nil && filepath.IsLocal(rel) {
				p.Files = append(p.Files, f)
			}
		}
	}
	p.Files = append(p.Files, spoolHits(dir, spec, ids)...)
	planBackups(dir, p)
	for _, f := range p.Files {
		p.Rows = append(p.Rows, "file "+f)
	}
	for _, f := range p.Partial {
		p.Rows = append(p.Rows, "file "+f)
	}
	if spec.Match != "" {
		searchFiles(dir, p)
	}
	for _, f := range p.Logs {
		p.Rows = append(p.Rows, "log "+f)
	}
	// What `memory remask` kept is the whole old database: the user's to delete.
	p.Left = append(p.Left, remaskCopies(dir)...)
	sort.Strings(p.Rows)
	p.Rows = slices.Compact(p.Rows)
	sort.Strings(p.Left)
	p.Left = slices.Compact(p.Left)
	if spec.Session != "" && len(p.Counts) == 0 && len(p.Files) == 0 && p.BackupRows == 0 && len(p.Partial) == 0 {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM forgotten_sessions WHERE ` + sqlIn("session_id", p.Sessions)).Scan(&n); err != nil {
			return nil, err
		}
		if n == len(p.Sessions) {
			p.Already, p.Sessions = true, nil
		}
	}
	if err := db.QueryRow(`SELECT count(*) FROM observations`).Scan(&p.Observations); err != nil {
		return nil, err
	}
	if fi, err := os.Stat(filepath.Join(dir, "memory.duckdb")); err == nil {
		p.DBBytes = fi.Size()
	}
	return p, nil
}

func inNumbers(col string, vals []string) string {
	if len(vals) == 0 {
		return "false"
	}
	return col + " IN (" + strings.Join(vals, ",") + ")" // values are integers read from the database
}

// spoolHits lists captures waiting on disk (or set aside) that mention what is forgotten.
func spoolHits(dir string, spec forgetSpec, ids []string) []string {
	var out []string
	needles := slices.Clone(ids)
	filepath.WalkDir(filepath.Join(dir, "compactions"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		lower := strings.ToLower(string(b))
		if slices.ContainsFunc(needles, func(n string) bool { return strings.Contains(lower, strings.ToLower(n)) }) ||
			spec.Match != "" && holdsText(string(b), spec.Match) {
			out = append(out, path)
		}
		return nil
	})
	return out
}

// memdFreeBytes is the free space on dir's disk; ok is false when it cannot be told (the
// steps then fail safely anyway). A variable for tests.
var memdFreeBytes = func(dir string) (free int64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize), true
}

// forgetNeeds is the free space a rewrite of a database of size bytes asks for: two copies
// beside it and the indexes of the second, plus one backup being rewritten.
func forgetNeeds(dir string, size int64) int64 {
	var backup int64
	for _, f := range listBackups(dir) {
		if fi, err := os.Stat(f); err == nil {
			backup = max(backup, fi.Size())
		}
	}
	return 4*size + backup + 64<<20
}

// freeFor refuses to start a rewrite that the disk has no room for.
func freeFor(dir string, size int64) error {
	free, ok := memdFreeBytes(dir)
	if need := forgetNeeds(dir, size); ok && free < need {
		return fmt.Errorf("not enough disk space: the rewrite needs about %d MB free, %d MB are", need>>20, free>>20)
	}
	return nil
}

// forgetPrecheck finds what would make the rewrite fail, before a daemon is stopped for it.
func forgetPrecheck(dir string) error {
	size, err := rewritePrecheck(dir)
	if err != nil {
		return err
	}
	return freeFor(dir, size)
}

// rewritePrecheck checks everything a rewrite of the database needs but disk space, which
// each rewrite counts its own way, and returns the database's size.
func rewritePrecheck(dir string) (int64, error) {
	ext := filepath.Join(memdExtDir(), "fts.duckdb_extension")
	mem, err := sql.Open("duckdb", "")
	if err != nil {
		return 0, err
	}
	defer mem.Close()
	if _, err := mem.Exec("LOAD " + sqlQuote(ext)); err != nil {
		return 0, fmt.Errorf("the search extension %s does not load (run this through the plugin's run.sh, or set MEMORY_EXT_DIR): %w", ext, err)
	}
	for _, d := range []string{dir, filepath.Join(dir, backupDirName), filepath.Join(dir, "compactions")} {
		f, err := os.CreateTemp(d, ".writable-*")
		if errors.Is(err, fs.ErrNotExist) && d != dir {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("%s is not writable: %w", d, err)
		}
		f.Close()
		os.Remove(f.Name())
	}
	live := filepath.Join(dir, "memory.duckdb")
	l, err := os.Lstat(live)
	if err != nil {
		return 0, err
	}
	// The swap would replace the link, and leave the old text where it points.
	if l.Mode()&os.ModeSymlink != 0 {
		return 0, fmt.Errorf("%s is a symlink; put the database itself there first", live)
	}
	f, err := os.OpenFile(live, os.O_RDWR, 0)
	if err != nil {
		return 0, fmt.Errorf("the database is not writable: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

func copyDatabaseTo(db *sql.DB, path string) error {
	var from string
	if err := db.QueryRow(`SELECT current_database()`).Scan(&from); err != nil {
		return err
	}
	if _, err := db.Exec(`ATTACH ` + sqlQuote(path) + ` AS forget_target`); err != nil {
		return fmt.Errorf("attach new file: %w", err)
	}
	_, err := db.Exec(`COPY FROM DATABASE "` + from + `" TO forget_target`)
	if err == nil {
		_, err = db.Exec(`CHECKPOINT forget_target`)
	}
	if _, derr := db.Exec(`DETACH forget_target`); err == nil {
		err = derr
	}
	if err != nil {
		return fmt.Errorf("copy database: %w", err)
	}
	return nil
}

func tableCounts(db *sql.DB) (map[string]int, error) {
	tables, err := dbTables(db)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for name := range tables {
		t := strings.TrimPrefix(name, "main.")
		if t == name || derivedTable(t) {
			continue
		}
		var n int
		if err := db.QueryRow(fmt.Sprintf(`SELECT count(*) FROM "%s"`, t)).Scan(&n); err != nil {
			return nil, fmt.Errorf("count %s: %w", t, err)
		}
		out[t] = n
	}
	return out, nil
}

// deleteForgotten removes the planned rows from db, records them, and drops the search
// indexes so that nothing of them is carried into the next copy.
func deleteForgotten(db *sql.DB, p *forgetPlan) error {
	for t, w := range p.where {
		if _, err := db.Exec(fmt.Sprintf(`DELETE FROM "%s" WHERE %s`, t, w)); err != nil {
			return fmt.Errorf("delete from %s: %w", t, err)
		}
	}
	if err := recordForgotten(db, p.Sessions, p.keys); err != nil {
		return err
	}
	for _, t := range []string{"observations", "summaries"} {
		if _, err := db.Exec(`PRAGMA drop_fts_index('` + t + `')`); err != nil {
			return fmt.Errorf("drop search index %s: %w", t, err)
		}
	}
	tables, err := dbTables(db)
	if err != nil {
		return err
	}
	for name := range tables {
		if t := strings.TrimPrefix(name, "main."); t != name && derivedTable(t) {
			if _, err := db.Exec(fmt.Sprintf(`DELETE FROM "%s"`, t)); err != nil {
				return fmt.Errorf("clear %s: %w", t, err)
			}
		}
	}
	_, err = db.Exec(`CHECKPOINT`)
	return err
}

func recordForgotten(db *sql.DB, sessions []string, keys []forgottenKey) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, s := range sessions {
		if _, err := tx.Exec(`INSERT INTO forgotten_sessions (session_id) VALUES (?) ON CONFLICT DO NOTHING`, s); err != nil {
			return fmt.Errorf("record forgotten session: %w", err)
		}
	}
	for _, k := range keys {
		if _, err := tx.Exec(`INSERT INTO forgotten_rows (kind, key) VALUES (?, ?) ON CONFLICT DO NOTHING`, k.Kind, k.Key); err != nil {
			return fmt.Errorf("record forgotten row: %w", err)
		}
	}
	return tx.Commit()
}

// verifyForgotten checks the rebuilt database and the rewritten backups: every table holds
// its old rows less the planned ones, and the forgotten text or ids are in none of them.
func verifyForgotten(db *sql.DB, dir string, p *forgetPlan, before map[string]int) error {
	after, err := tableCounts(db)
	if err != nil {
		return err
	}
	for t, n := range before {
		if t == "forgotten_sessions" || t == "forgotten_rows" {
			continue
		}
		if after[t] != n-p.Counts[t] {
			return fmt.Errorf("new file has %d rows in %s, expected %d", after[t], t, n-p.Counts[t])
		}
	}
	tables, err := dbTables(db)
	if err != nil {
		return err
	}
	for name, cols := range tables {
		schema, t, _ := strings.Cut(name, ".")
		if p.Spec.Match != "" {
			left, err := matchedIDs(db, `"`+schema+`"."`+t+`"`, t, cols, p.Spec.Match)
			if err != nil {
				return err
			}
			if len(left) > 0 {
				return fmt.Errorf("the text is still in %d row(s) of %s", len(left), name)
			}
			continue
		}
		w := "false"
		switch {
		case keptByForget(t):
		case p.Spec.Project != "" && hasColumn(cols, "project"):
			w = sqlIn("project", p.Keys)
		case hasColumn(cols, "session_id"):
			w = sqlIn("session_id", p.Scope)
		}
		if w == "false" {
			continue
		}
		var n int
		if err := db.QueryRow(fmt.Sprintf(`SELECT count(*) FROM "%s"."%s" WHERE %s`, schema, t, w)).Scan(&n); err != nil {
			return fmt.Errorf("search %s: %w", name, err)
		}
		if n > 0 {
			return fmt.Errorf("the text is still in %d row(s) of %s", n, name)
		}
	}
	if left := partialBackups(dir); len(left) > 0 {
		return fmt.Errorf("a half-written backup appeared: %s", left[0])
	}
	for _, f := range listBackups(dir) {
		if slices.Contains(p.BadBackups, f) {
			continue
		}
		rows, err := readBackup(f)
		if err != nil {
			return err
		}
		if _, gone := forgetFilter(p, rows); len(gone) > 0 {
			return fmt.Errorf("%d row(s) of %s should be gone", len(gone), f)
		}
	}
	return nil
}

// fileOccurrences counts term in the file's bytes, ignoring case.
func fileOccurrences(path string, term string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return textCount(string(b), term), nil
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// applyForget rewrites dir's database without what p selects. db is that database, open (its
// lock keeps every other process out until the swap is done).
func applyForget(db *sql.DB, dir string, p *forgetPlan) (err error) {
	live := filepath.Join(dir, "memory.duckdb")
	fi, err := os.Stat(live)
	if err != nil {
		return err
	}
	if err := freeFor(dir, fi.Size()); err != nil {
		return err
	}
	tmp := filepath.Join(dir, forgetTmpName)
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	workDir, newDir := filepath.Join(tmp, "work"), filepath.Join(tmp, "new")
	for _, d := range []string{workDir, newDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if _, err := db.Exec(`CHECKPOINT`); err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	before, err := tableCounts(db)
	if err != nil {
		return err
	}

	if err := memdForgetStep("copy"); err != nil {
		return err
	}
	work := filepath.Join(workDir, "memory.duckdb")
	if err := copyDatabaseTo(db, work); err != nil {
		return err
	}

	// Delete in the copy, then copy what is left into a file that never held the rest.
	wdb, err := openMemdDB(workDir)
	if err != nil {
		return err
	}
	defer wdb.Close()
	if err := memdForgetStep("delete"); err != nil {
		return err
	}
	// openMemdDB rebuilt nothing: the copy carries the indexes, dropped here.
	if err := deleteForgotten(wdb, p); err != nil {
		return err
	}
	if err := memdForgetStep("rewrite"); err != nil {
		return err
	}
	next := filepath.Join(newDir, "memory.duckdb")
	if err := copyDatabaseTo(wdb, next); err != nil {
		return err
	}
	wdb.Close()

	if err := memdForgetStep("index"); err != nil {
		return err
	}
	ndb, err := openMemdDB(newDir) // builds the search indexes from the rows left
	if err != nil {
		return err
	}
	defer ndb.Close()
	if err := rawIndexAll(context.Background(), ndb); err != nil {
		return fmt.Errorf("rebuild raw index: %w", err)
	}
	if _, err := ndb.Exec(`CHECKPOINT`); err != nil {
		return fmt.Errorf("checkpoint new file: %w", err)
	}
	if p.Spec.Match != "" && len(p.Kept) == 0 {
		if err := memdForgetStep("bytes"); err != nil {
			return err
		}
		if err := checkBytes(tmp, next, p.Spec.Match); err != nil {
			return err
		}
	}

	if err := memdForgetStep("backups"); err != nil {
		return err
	}
	if err := rewriteBackups(p); err != nil {
		return fmt.Errorf("rewrite backups: %w", err)
	}

	if err := memdForgetStep("verify"); err != nil {
		return err
	}
	if err := verifyForgotten(ndb, dir, p, before); err != nil {
		return err
	}
	if err := ndb.Close(); err != nil {
		return err
	}

	if err := memdForgetStep("swap"); err != nil {
		return err
	}
	return swapDatabase(dir, next)
}

// errSwapNotSynced is a swap that was done, but may not outlive a power cut.
var errSwapNotSynced = errors.New("the new database is in place, but the disk did not confirm it")

// swapDatabase renames the finished file next over dir's database. After any error but
// errSwapNotSynced the old one is still there.
func swapDatabase(dir, next string) error {
	live := filepath.Join(dir, "memory.duckdb")
	// A write-ahead log left beside either file would be replayed into the wrong database.
	for _, f := range []string{next + ".wal", live + ".wal"} {
		if w, err := os.Stat(f); err == nil && w.Size() > 0 {
			return fmt.Errorf("%s is not empty; not swapping", f)
		}
	}
	os.Remove(live + ".wal")
	if err := os.Chmod(next, 0o600); err != nil {
		return err
	}
	if err := syncPath(next); err != nil {
		return err
	}
	if err := os.Rename(next, live); err != nil {
		return err
	}
	err := memdForgetStep("sync")
	if err == nil {
		err = syncPath(dir)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errSwapNotSynced, err)
	}
	return nil
}

// checkBytes searches the finished file itself. The word can also occur in the catalog (a
// table or column name), so the file may hold it as often as an empty database does.
func checkBytes(tmp, next, term string) error {
	empty := filepath.Join(tmp, "empty")
	edb, err := openMemdDB(empty)
	if err != nil {
		return err
	}
	_, err = edb.Exec(`CHECKPOINT`)
	edb.Close()
	if err != nil {
		return err
	}
	base, err := fileOccurrences(filepath.Join(empty, "memory.duckdb"), term)
	if err != nil {
		return err
	}
	got, err := fileOccurrences(next, term)
	if err != nil {
		return err
	}
	if got > base {
		return fmt.Errorf("the new file still holds the text %d time(s)", got-base)
	}
	return nil
}

// scrubForgottenFiles removes the text from the state dir's other files, after the swap.
func scrubForgottenFiles(dir string, p *forgetPlan) error {
	var first error
	for _, f := range p.Files {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) && first == nil {
			first = err
		}
	}
	needles := slices.Clone(p.Scope)
	if p.Project != "" {
		needles = append(needles, p.Project)
	}
	for _, name := range logNames {
		path := filepath.Join(dir, name)
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var keep []string
		lines := strings.SplitAfter(string(b), "\n")
		for _, l := range lines {
			lower := strings.ToLower(l)
			if !slices.ContainsFunc(needles, func(n string) bool { return strings.Contains(lower, strings.ToLower(n)) }) &&
				(p.Spec.Match == "" || !holdsText(l, p.Spec.Match)) {
				keep = append(keep, l)
			}
		}
		if len(keep) != len(lines) {
			if err := writeFileAtomic(path, []byte(strings.Join(keep, ""))); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}
