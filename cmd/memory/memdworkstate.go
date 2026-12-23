// Parts of this file are adapted from claude-mem (https://github.com/thedotmack/claude-mem):
// the work-state data model and how its entries are replayed.
// The code and the text of the lists were rewritten.
// The facts and user-facts lists are broodhall's own.
// From src/services/context/sections/WorkStateRenderer.ts,
// src/shared/observer-health.ts, src/services/worker/http/routes/WorkStateRoutes.ts.
// SPDX-FileCopyrightText: Copyright 2026 Alex Newman
// SPDX-License-Identifier: MIT AND Apache-2.0
// Modified: rewritten in Go and changed for broodhall. See NOTICE.

package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Durable key->value lists: rows are list-level state (no "task"), never closed by status.
const (
	wsFactsList     = "facts"
	wsUserFactsList = "user-facts"
)

// workStateAppend records one work_state row (a map of fields) for a named list.
func workStateAppend(db *sql.DB, project, listName string, row map[string]any) error {
	return workStateAppendFrom(db, project, listName, row, wsOrigin{})
}

func workStateAppendFrom(db *sql.DB, project, listName string, row map[string]any, from wsOrigin) error {
	if listName == "" {
		return errors.New("work_state: empty list name")
	}
	b, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("work_state: encode row: %w", err)
	}
	return withWrite(func() error {
		_, err := db.Exec(`INSERT INTO work_state (project, list_name, fields, created_at, session_id, tool_use_id, origin_project)
			VALUES (?, ?, ?, CAST(? AS TIMESTAMP), ?, ?, ?)`, project, listName, string(b), memdTS(time.Now()), from.session, from.toolUse, from.project)
		if err != nil {
			return fmt.Errorf("work_state: append: %w", err)
		}
		return nil
	})
}

// wsList is the running fold of one list.
type wsList struct {
	state   map[string]any // list-level fields
	keySeq  map[string]int // row index of the last write of each list-level key
	stateAt time.Time      // last list-level row
	items   map[string]*wsItem
	order   []string // task names, first-appearance order
	closed  bool     // closed by a list-level status "done"
	merged  bool     // the list's own state names only merged pull requests (markMerged)
	last    time.Time
	seq     int // row index of the last row, to order lists with equal times
}

// wsItem is one to-do item; closed items are kept (their status says why) so a reader can show them.
type wsItem struct {
	fields map[string]any
	at     time.Time
	closed bool
	merged bool // names only merged pull requests (markMerged)
}

func newWsList() *wsList {
	return &wsList{state: map[string]any{}, keySeq: map[string]int{}, items: map[string]*wsItem{}}
}

// The work state is a log: each row sets some fields, and the lists are what replaying the rows
// in id order leaves. In a row:
//
//   - a "task" key makes it about that to-do item; the other keys set the item's fields
//   - without one, the keys set state on the list itself
//   - a later value replaces an earlier one, and null removes the key
//   - status "done" or "dropped" on an item closes it, and status "done" on the list closes the
//     list; the next row for either starts it empty
//   - in the facts and user-facts lists nothing closes: "task" and "status" are ordinary keys

// workStateFold is the open state per list: the list's own fields first (when it has any), then
// its open items in the order they appeared. Closed and empty lists are left out. user-facts
// rows count from every project.
func workStateFold(db *sql.DB, project string) (map[string][]map[string]any, error) {
	lists, err := workStateFoldRows(db, project)
	if err != nil {
		return nil, err
	}
	out := map[string][]map[string]any{}
	for name, l := range lists {
		if l.closed {
			continue
		}
		var rows []map[string]any
		if len(l.state) > 0 {
			rows = append(rows, l.state)
		}
		for _, task := range l.order {
			it := l.items[task]
			if it.closed {
				continue
			}
			row := maps.Clone(it.fields)
			row["task"] = task
			rows = append(rows, row)
		}
		if len(rows) > 0 {
			out[name] = rows
		}
	}
	return out, nil
}

// workStateFoldRows replays the log, keeping closed items and lists, flagged, for readers that
// show them.
func workStateFoldRows(db *sql.DB, project string) (map[string]*wsList, error) {
	pm, pa := projectMatch("project", projectKeys(db, project))
	rows, err := db.Query(`SELECT list_name, fields, created_at FROM work_state
		WHERE `+pm+` OR list_name = ? ORDER BY id`, append(pa, wsUserFactsList)...)
	if err != nil {
		return nil, fmt.Errorf("work_state: query: %w", err)
	}
	defer rows.Close()

	lists := map[string]*wsList{}
	for seq := 0; rows.Next(); seq++ {
		var name, raw string
		var at time.Time
		if err := rows.Scan(&name, &raw, &at); err != nil {
			return nil, fmt.Errorf("work_state: scan: %w", err)
		}
		// Rows written before names were masked belong to the list their name masks to, so
		// the name as written still reads and closes them.
		name = memdRedactName(name)
		var row map[string]any
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			return nil, fmt.Errorf("work_state: decode row in %q: %w", name, err)
		}
		wsApply(lists, name, row, at, seq)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("work_state: rows: %w", err)
	}
	return lists, nil
}

// wsApply replays one row, the seq-th, onto the named list. It takes over row.
func wsApply(lists map[string]*wsList, name string, row map[string]any, at time.Time, seq int) {
	durable := name == wsFactsList || name == wsUserFactsList
	l := lists[name]
	if l == nil || (l.closed && !durable) {
		l = newWsList()
		lists[name] = l
	}
	l.last, l.seq = at, seq

	if task, ok := wsTask(row); ok && !durable {
		delete(row, "task")
		status := wsStatus(row) // of this row alone: it is what closes the item
		it := l.openItem(task)
		wsMerge(it.fields, row)
		it.at, it.closed = at, status == "done" || status == "dropped"
		return
	}
	for k := range row {
		l.keySeq[k] = seq
	}
	l.closed = !durable && wsStatus(row) == "done"
	wsMerge(l.state, row)
	l.stateAt = at
}

// openItem is the item to write task's next row to. A closed one is replaced by an empty item
// at the end of the order.
func (l *wsList) openItem(task string) *wsItem {
	if it := l.items[task]; it != nil {
		if !it.closed {
			return it
		}
		l.order = slices.DeleteFunc(l.order, func(n string) bool { return n == task })
	}
	it := &wsItem{fields: map[string]any{}}
	l.items[task] = it
	l.order = append(l.order, task)
	return it
}

// wsTask returns the row's task name; a missing or null "task" means a list-level row.
func wsTask(fields map[string]any) (string, bool) {
	v, ok := fields["task"]
	if !ok || v == nil {
		return "", false
	}
	return fmt.Sprint(v), true
}

// wsStatus returns the row's status string ("" when absent or not a string).
func wsStatus(fields map[string]any) string {
	s, _ := fields["status"].(string)
	return s
}

// wsMerge sets row's values on dst; a null removes the key.
func wsMerge(dst, row map[string]any) {
	maps.Copy(dst, row)
	maps.DeleteFunc(dst, func(_ string, v any) bool { return v == nil })
}

// ---- work_state_write / work_state_read tools ----

const (
	wsHandoffList    = "handoff"
	wsUserProject    = "__user__" // project key for user-facts rows
	wsMaxFieldsJSON  = 2000
	wsMaxHandoffJSON = 4000
	wsMaxListName    = 200
	wsReplyBudget    = 1800
)

// wsCanonList lowercases the three reserved list names, which are matched
// case-insensitively; other names are kept as written.
func wsCanonList(name string) string {
	switch l := strings.ToLower(name); l {
	case wsFactsList, wsUserFactsList, wsHandoffList:
		return l
	}
	return name
}

// wsCwd is the checkout a tool call applies to: the cwd argument the MCP client adds. Never
// memory's own directory, which says nothing about the caller.
func wsCwd(args map[string]any) string { return qStr(args, "cwd") }

const wsNoCwd = "Error: cwd is required (the client's checkout); memory cannot tell which project this is for"

// wsFields checks the fields argument and masks it: at least one key, none empty, and each
// value a string, boolean, null or a number that survives a round trip through JSON. The second
// result is the message for the caller when it does not pass.
func wsFields(v any) (map[string]any, string) {
	in, ok := v.(map[string]any)
	if !ok || len(in) == 0 {
		return nil, "Error: fields needs to be an object with at least one key."
	}
	out := make(map[string]any, len(in))
	for k, x := range in {
		if k == "" {
			return nil, "Error: fields has an empty key."
		}
		stored, ok := wsValue(k, x)
		if !ok {
			return nil, fmt.Sprintf("Error: fields[%q] takes a string, number, boolean or null; numbers must be finite, whole ones at most 2^53-1.", k)
		}
		out[memdRedactName(k)] = stored
	}
	return out, ""
}

// wsValue is one field value as it is stored, masked by its key.
func wsValue(k string, x any) (any, bool) {
	switch t := x.(type) {
	case nil, bool:
		return t, true
	case string:
		return memdRedactPair(k, t), true
	case int:
		return wsValue(k, float64(t))
	case int64:
		return wsValue(k, float64(t))
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) || (t == math.Trunc(t) && math.Abs(t) > 1<<53-1) {
			return nil, false
		}
		n := strconv.FormatFloat(t, 'f', -1, 64)
		if masked := memdRedactPair(k, n); masked != n {
			return masked, true
		}
		return t, true
	}
	return nil, false
}

// memWorkStateWrite appends one entry to a list and replies with what is still open in it.
func memWorkStateWrite(db *sql.DB, args map[string]any) (string, error) {
	list, _ := args["list"].(string)
	list = strings.TrimSpace(list)
	if list == "" || utf16Len(list) > wsMaxListName {
		return fmt.Sprintf("Error: list needs a name of 1 to %d characters.", wsMaxListName), nil
	}
	list = memdRedactName(wsCanonList(list))
	fields, bad := wsFields(args["fields"])
	if bad != "" {
		return bad, nil
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return "", fmt.Errorf("work_state: encode fields: %w", err)
	}
	limit := wsMaxFieldsJSON
	if list == wsHandoffList {
		limit = wsMaxHandoffJSON
	}
	if n := utf16Len(string(b)); n > limit {
		return fmt.Sprintf("Error: fields is over %d characters as JSON; store less in one entry.", limit), nil
	}

	cwd := wsCwd(args)
	if cwd == "" {
		return wsNoCwd, nil
	}
	ensureProjectAlias(db, cwd)
	project := projectKey(cwd)
	userScope := list == wsUserFactsList
	row := project
	if userScope {
		row = wsUserProject
	}
	from := wsOrigin{project: project}
	from.session, _ = args["_session_id"].(string)
	from.toolUse, _ = args["_tool_use_id"].(string)
	if err := workStateAppendFrom(db, row, list, fields, from); err != nil {
		return "", err
	}
	if list == wsHandoffList {
		return fmt.Sprintf("Handoff stored for %s; the next session there sees it once, at startup.", project), nil
	}

	lists, err := workStateFoldRows(db, project)
	if err != nil {
		return "", err
	}
	scope := project
	if userScope {
		scope = "all projects"
	}
	head := fmt.Sprintf("Added to list %q (%s).", list, scope)
	if list == wsFactsList || list == wsUserFactsList {
		head += wsFactNote(db, project, list, fields)
	}
	if p, _ := fields["work_product"].(string); inTempDir(p, cwd) {
		head += " work_product is in a temporary directory, which a reboot or cleanup empties: keep a copy somewhere lasting and record that path."
	}
	var lines []string
	if l := lists[list]; l != nil {
		lines = wsRenderList(list, l, false, time.Now())
	}
	if len(lines) == 0 {
		return head + " Nothing in it is open.", nil
	}
	return fitLines(head+" Open now:", lines, wsReplyBudget, "work_state_read", false), nil
}

// wsFactNote says what of the facts just written, and of the list, the start block will not
// show. "" when everything shows whole.
func wsFactNote(db *sql.DB, project, list string, fields map[string]any) string {
	wd := loadWorkData(db, project, time.Now(), nil)
	if wd.err != nil {
		return ""
	}
	f, head, budget := wd.projFacts, ctxProjFactsHead, ctxFactsBudget
	if list == wsUserFactsList {
		f, head, budget = wd.userFacts, ctxUserFactsHead, ctxUserBudget
	}
	_, shown := f.section(head, int(float64(budget)*wd.fitScale()), "work_state_read list="+list)
	var out string
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		if fields[k] == nil || k == "task" {
			continue
		}
		name := ctxClip(k, ctxHiddenNameRunes)
		switch i := slices.Index(f.keys, k); {
		case i < 0:
			out += fmt.Sprintf(" %s is hidden here by the project fact of the same name.", name)
		case i >= shown:
			out += fmt.Sprintf(" %s does not fit in the start block: shorten it or delete another fact.", name)
		case utf16Len(ctxFlat(wsStr(fields[k]))) > ctxFactRunes:
			out += fmt.Sprintf(" Only the first %d characters of %s show in the start block.", ctxFactRunes, name)
		}
	}
	if left := len(f.keys) - shown; left > 0 {
		out += fmt.Sprintf(" The start block has room for the %d newest of %d facts; not shown in the start block: %s.",
			shown, len(f.keys), ctxNames(f.keys[shown:], ctxHiddenUnits))
	}
	return out
}

// inTempDir reports whether a work_product value names a file under a temporary directory. A
// URL other than file:// does not.
func inTempDir(p, cwd string) bool {
	p = strings.TrimPrefix(strings.TrimSpace(p), "file://")
	if p == "" || strings.Contains(p, "://") {
		return false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)
	for _, d := range []string{os.TempDir(), "/tmp", "/var/tmp", "/private/tmp", "/private/var/folders", "/var/folders", "/dev/shm", "/run/user"} {
		if d = filepath.Clean(d); d != "/" && strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// memWorkStateRead lists the project's open to-dos and state, or one list.
func memWorkStateRead(db *sql.DB, args map[string]any) (string, error) {
	return memWorkStateReadAt(db, args, time.Now())
}

func memWorkStateReadAt(db *sql.DB, args map[string]any, now time.Time) (string, error) {
	list := memdRedactName(qStr(args, "list"))
	closed, _ := args["includeClosed"].(bool)
	cwd := wsCwd(args)
	if cwd == "" {
		return wsNoCwd, nil
	}
	ensureProjectAlias(db, cwd)
	project := projectKey(cwd)
	lists, err := workStateFoldRows(db, project)
	if err != nil {
		return "", err
	}
	markMerged(lazyHistory(db, project, cwd), lists)
	var keep []string
	for name := range lists {
		switch {
		case list != "":
			if !strings.EqualFold(name, list) {
				continue
			}
		case name == wsHandoffList:
			continue // shown once at session start, not in the general read
		}
		keep = append(keep, name)
	}
	sort.Slice(keep, func(i, j int) bool {
		a, b := lists[keep[i]], lists[keep[j]]
		if !a.last.Equal(b.last) {
			return a.last.After(b.last)
		}
		return a.seq > b.seq
	})
	var out []string
	for _, name := range keep {
		out = append(out, wsRenderList(name, lists[name], closed, now)...)
	}
	if len(out) > 0 {
		return strings.Join(out, "\n"), nil
	}
	in := ""
	if list != "" {
		in = fmt.Sprintf(" in list %q", list)
	}
	if closed {
		return fmt.Sprintf("Nothing is recorded%s for %s.", in, project), nil
	}
	return fmt.Sprintf("Nothing is open%s for %s; includeClosed=true also shows finished work.", in, project), nil
}

// wsClosedStatus reports whether a status value marks done or dropped work.
func wsClosedStatus(v any) bool {
	if v == nil {
		return false
	}
	s := strings.ToLower(wsStr(v))
	return s == "done" || s == "dropped"
}

// wsStr writes a field value, numbers without an exponent.
func wsStr(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// wsKV writes the set fields as "k=v, k=v" in key order, leaving out the keys in skip.
func wsKV(fields map[string]any, skip ...string) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		if v := fields[k]; v != nil && !slices.Contains(skip, k) {
			parts = append(parts, k+"="+wsStr(v))
		}
	}
	return strings.Join(parts, ", ")
}

// wsAgo is an age in one short unit: whole minutes (at least 1), hours up to two days, then
// days. It rounds down.
func wsAgo(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dmin", max(1, int(d/time.Minute)))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// wsIndented keeps a stored value from starting a line of its own at a list's margin.
func wsIndented(s string) string { return strings.ReplaceAll(normalText(s), "\n", "\n    ") }

// wsRenderList renders a list in full: "list <name>: <state> (set <age> ago)", then
// "  <status>: <task> (<details>; <age> ago)" per item. Without includeClosed a closed list
// and items marked done or dropped are left out.
func wsRenderList(name string, l *wsList, includeClosed bool, now time.Time) []string {
	if l.closed && !includeClosed {
		return nil
	}
	age := func(at time.Time) string { return wsAgo(now.Sub(at)) + " ago" }
	var items []string
	for _, task := range l.order {
		it := l.items[task]
		status := it.fields["status"]
		if !includeClosed && wsClosedStatus(status) {
			continue
		}
		word := "open"
		if status != nil {
			word = wsIndented(wsStr(status))
		}
		detail := age(it.at)
		if extra := wsKV(it.fields, "task", "status"); extra != "" {
			detail = wsIndented(extra) + "; " + detail
		}
		row := fmt.Sprintf("  %s: %s (%s)", word, wsIndented(task), detail)
		if it.merged {
			row += prMergedMark
		}
		items = append(items, row)
	}
	// In the durable lists "task" and "status" are facts like any other: shown, and a status
	// never hides the list.
	durable := name == wsFactsList || name == wsUserFactsList
	var state string
	switch {
	case durable:
		state = wsKV(l.state)
	case includeClosed || !wsClosedStatus(l.state["status"]):
		state = wsKV(l.state, "task")
	}
	if state == "" && len(items) == 0 {
		return nil
	}
	head := "list " + wsIndented(name)
	if state != "" {
		head += ": " + wsIndented(state) + " (set " + age(l.stateAt) + ")"
		if l.merged {
			head += prMergedMark
		}
	}
	return append([]string{head}, items...)
}
