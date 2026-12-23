// Parts of this file are adapted from claude-mem (https://github.com/thedotmack/claude-mem):
// the replay of entries, the list lines, wsAgo, wsTruncate and the input checks.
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

// workStateFold replays the project's work_state rows in id order and returns the open state per
// list. user-facts rows from every project are included. Semantics:
//
//   - a row with a "task" key updates that item: the latest value of each field wins, null clears
//     a field, and status "done" or "dropped" closes (removes) the item; a later row for the same
//     task starts a fresh item
//   - a row without "task" updates list-level state the same way, and status "done" closes the
//     whole list (its state and all items are removed)
//   - facts and user-facts are never closed by status; status is an ordinary key there
//
// Each list maps to its list-level state map (when non-empty) followed by its open items in order
// of first appearance. Closed or empty lists are omitted.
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
		var res []map[string]any
		if len(l.state) > 0 {
			res = append(res, l.state)
		}
		for _, task := range l.order {
			if it := l.items[task]; !it.closed {
				row := map[string]any{"task": task}
				for k, v := range it.fields {
					row[k] = v
				}
				res = append(res, row)
			}
		}
		if len(res) > 0 {
			out[name] = res
		}
	}
	return out, nil
}

// workStateFoldRows is the shared replay behind workStateFold and the read tool. Closed items and
// closed lists stay in the result, flagged, with the time of their last row.
func workStateFoldRows(db *sql.DB, project string) (map[string]*wsList, error) {
	pm, pa := projectMatch("project", projectKeys(db, project))
	rows, err := db.Query(`SELECT list_name, fields, created_at FROM work_state
		WHERE `+pm+` OR list_name = ? ORDER BY id`, append(pa, wsUserFactsList)...)
	if err != nil {
		return nil, fmt.Errorf("work_state: query: %w", err)
	}
	defer rows.Close()

	lists := map[string]*wsList{}
	for idx := 0; rows.Next(); idx++ {
		var name, raw string
		var at time.Time
		if err := rows.Scan(&name, &raw, &at); err != nil {
			return nil, fmt.Errorf("work_state: scan: %w", err)
		}
		// Rows written before names were masked fold into the list their name masks to, so the
		// name as written still reads and closes them.
		name = memdRedactName(name)
		var fields map[string]any
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			return nil, fmt.Errorf("work_state: decode row in %q: %w", name, err)
		}
		durable := name == wsFactsList || name == wsUserFactsList
		l := lists[name]
		if l == nil || (l.closed && !durable) {
			l = newWsList() // a row after the list closed starts it fresh
			lists[name] = l
		}
		l.last, l.seq = at, idx
		task, hasTask := wsTask(fields)
		if !hasTask || durable {
			for k := range fields {
				l.keySeq[k] = idx
			}
		}
		switch {
		case hasTask && !durable:
			delete(fields, "task")
			s := wsStatus(fields)
			it := l.items[task]
			if it != nil && it.closed {
				l.dropItem(task) // a row after the item closed starts it fresh
				it = nil
			}
			if it == nil {
				it = &wsItem{fields: map[string]any{}}
				l.items[task] = it
				l.order = append(l.order, task)
			}
			wsMerge(it.fields, fields)
			it.at, it.closed = at, s == "done" || s == "dropped"
		case !durable && wsStatus(fields) == "done":
			wsMerge(l.state, fields)
			l.stateAt, l.closed = at, true
		default:
			wsMerge(l.state, fields)
			l.stateAt = at
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("work_state: rows: %w", err)
	}
	return lists, nil
}

func (l *wsList) dropItem(task string) {
	delete(l.items, task)
	for i, n := range l.order {
		if n == task {
			l.order = append(l.order[:i:i], l.order[i+1:]...)
			return
		}
	}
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

// wsMerge applies fields onto dst: null deletes a key, anything else overwrites it.
func wsMerge(dst, fields map[string]any) {
	for k, v := range fields {
		if v == nil {
			delete(dst, k)
		} else {
			dst[k] = v
		}
	}
}

// ---- work_state_write / work_state_read tools ----
//
// Argument names and reply text are those of the work_state_write and work_state_read tools.

const (
	wsHandoffList     = "handoff"
	wsUserProject     = "__user__" // project key for user-facts rows
	wsMaxFieldsJSON   = 2000
	wsMaxHandoffJSON  = 4000
	wsMaxListName     = 200
	wsReplyBudget     = 1800
	wsMoreLinesSuffix = "work_state_read"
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

// wsFields validates and redacts the fields argument: non-empty keys, string, finite number, bool
// or null values, at least one key.
func wsFields(v any) (map[string]any, string) {
	in, ok := v.(map[string]any)
	if !ok || len(in) == 0 {
		return nil, "Error: fields must be an object that sets at least one key"
	}
	out := make(map[string]any, len(in))
	for k, x := range in {
		if k == "" {
			return nil, "Error: fields keys must not be empty"
		}
		switch t := x.(type) {
		case int:
			x = float64(t)
		case int64:
			x = float64(t)
		}
		name := memdRedactName(k)
		switch t := x.(type) {
		case nil, bool:
			out[name] = t
		case string:
			out[name] = memdRedactPair(k, t)
		case float64:
			if math.IsNaN(t) || math.IsInf(t, 0) || (t == math.Trunc(t) && math.Abs(t) > 1<<53-1) {
				return nil, fmt.Sprintf("Error: fields[%q] must be a safe finite number", k)
			}
			out[name] = t
			if n := strconv.FormatFloat(t, 'f', -1, 64); memdRedactPair(k, n) != n {
				out[name] = memdRedactPair(k, n)
			}
		default:
			return nil, fmt.Sprintf("Error: fields[%q] must be a string, number, boolean or null", k)
		}
	}
	return out, ""
}

// memWorkStateWrite appends one entry to a list and replies with what is still open in it.
func memWorkStateWrite(db *sql.DB, args map[string]any) (string, error) {
	list, _ := args["list"].(string)
	list = strings.TrimSpace(list)
	if list == "" || utf16Len(list) > wsMaxListName {
		return fmt.Sprintf("Error: list must be a non-empty string of at most %d characters", wsMaxListName), nil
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
		return fmt.Sprintf("Error: fields must be at most %d characters as JSON", limit), nil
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
	head := fmt.Sprintf("Entry added to list %q (%s).", list, scope)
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
		return head + " No items are left open.", nil
	}
	return wsTruncate(head+" Still open:", lines, wsReplyBudget), nil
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
		in = fmt.Sprintf(" in %q", list)
	}
	if closed {
		return fmt.Sprintf("No work state recorded%s for %s.", in, project), nil
	}
	return fmt.Sprintf("No open items%s for %s; set includeClosed to include finished ones.", in, project), nil
}

// wsClosedStatus reports whether a status value marks done or dropped work.
func wsClosedStatus(v any) bool {
	if v == nil {
		return false
	}
	s := strings.ToLower(wsStr(v))
	return s == "done" || s == "dropped"
}

// wsStr renders a field value as JavaScript's String() would.
func wsStr(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// wsKV renders "k=v, k=v" over the keys not in skip, sorted by key (rows are stored with sorted keys).
func wsKV(fields map[string]any, skip ...string) string {
	var keys []string
next:
	for k, v := range fields {
		if v == nil {
			continue
		}
		for _, s := range skip {
			if k == s {
				continue next
			}
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + wsStr(fields[k])
	}
	return strings.Join(parts, ", ")
}

// wsAgo renders age: minutes under an hour, then "about N hours", then "about N days".
func wsAgo(d time.Duration) string {
	m := int(math.Max(1, math.Round(d.Minutes())))
	if m < 60 {
		return fmt.Sprintf("%d minute%s", m, plural(m))
	}
	h := int(math.Round(float64(m) / 60))
	if h < 48 {
		return fmt.Sprintf("about %d hour%s", h, plural(h))
	}
	return fmt.Sprintf("about %d days", int(math.Round(float64(h)/24)))
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// wsRenderList renders a list: a "- list: state, updated ..." line then one line per item.
// An open-view read omits a closed list; items marked done or dropped show only with includeClosed.
func wsRenderList(name string, l *wsList, includeClosed bool, now time.Time) []string {
	if l.closed && !includeClosed {
		return nil
	}
	var items []string
	for _, task := range l.order {
		it := l.items[task]
		if !includeClosed && wsClosedStatus(it.fields["status"]) {
			continue
		}
		line := "  - "
		if s := it.fields["status"]; s != nil {
			line += "[" + wsStr(s) + "] "
		}
		line += task
		if extra := wsKV(it.fields, "task", "status"); extra != "" {
			line += " (" + extra + ")"
		}
		line += ", updated " + wsAgo(now.Sub(it.at)) + " ago"
		if it.merged {
			line += prMergedMark
		}
		items = append(items, line)
	}
	// task and status are ordinary keys in the durable lists (R33): shown, and never hiding the line.
	durable := name == wsFactsList || name == wsUserFactsList
	var state string
	if durable {
		state = wsKV(l.state)
	} else {
		state = wsKV(l.state, "task")
	}
	showState := state != "" && (includeClosed || durable || !wsClosedStatus(l.state["status"]))
	if !showState && len(items) == 0 {
		return nil
	}
	head := "- " + name
	if showState {
		head += ": " + state + ", updated " + wsAgo(now.Sub(l.stateAt)) + " ago"
		if l.merged {
			head += prMergedMark
		}
	}
	return append([]string{head}, items...)
}

// wsTruncate keeps the head plus as many lines as fit in max (UTF-16 units), else a
// "...N more lines" pointer.
func wsTruncate(head string, lines []string, max int) string {
	cur := head
	for i, ln := range lines {
		left := len(lines) - i
		more := fmt.Sprintf("\n- ...%d more line%s; %s shows them", left, plural(left), wsMoreLinesSuffix)
		next := cur + "\n" + ln
		extra := 0
		if i < len(lines)-1 {
			extra = utf16Len(more)
		}
		if utf16Len(next)+extra > max {
			return cur + more
		}
		cur = next
	}
	return cur
}
