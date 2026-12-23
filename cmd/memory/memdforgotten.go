package main

// The ingestion side of `memory forget`: what was forgotten is not recorded again.

import (
	"database/sql"
	"fmt"
)

type forgottenQuerier interface {
	QueryRow(string, ...any) *sql.Row
}

func forgottenSession(q forgottenQuerier, id string) (bool, error) {
	var n int
	if err := q.QueryRow(`SELECT count(*) FROM forgotten_sessions WHERE session_id = ?`, id).Scan(&n); err != nil {
		return false, fmt.Errorf("read forgotten sessions: %w", err)
	}
	return n > 0, nil
}

// dropForgotten removes the events of forgotten sessions, and single forgotten records by id
// (a fork repeats its parent's lines under a new session id). It costs one query per batch
// until something has been forgotten.
func dropForgotten(tx *sql.Tx, events []memdEvent) ([]memdEvent, error) {
	var sessions, rows int
	if err := tx.QueryRow(`SELECT (SELECT count(*) FROM forgotten_sessions), (SELECT count(*) FROM forgotten_rows)`).Scan(&sessions, &rows); err != nil {
		return nil, fmt.Errorf("read forgotten: %w", err)
	}
	if sessions+rows == 0 {
		return events, nil
	}
	gone := map[string]bool{}
	out := events[:0:0]
	for _, e := range events {
		is, seen := gone[e.SessionID]
		if !seen {
			var err error
			if is, err = forgottenSession(tx, e.SessionID); err != nil {
				return nil, err
			}
			gone[e.SessionID] = is
		}
		if is {
			continue
		}
		var kind, key string
		switch e.Kind {
		case "prompt":
			kind, key = "prompt", memdTS(e.At)
		case "tool_use":
			kind, key = "tool_use", e.ToolUseID
		case "reply":
			kind, key = "reply", e.ReplyKey
		}
		if rows > 0 && key != "" {
			var n int
			if err := tx.QueryRow(`SELECT count(*) FROM forgotten_rows WHERE kind = ? AND key = ?`, kind, key).Scan(&n); err != nil {
				return nil, fmt.Errorf("read forgotten rows: %w", err)
			}
			if n > 0 {
				continue
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// dropForgottenUsage is the same for usage rows, which the backfill writes on its own.
func dropForgottenUsage(tx *sql.Tx, rows []memdUsage) ([]memdUsage, error) {
	if len(rows) == 0 {
		return rows, nil
	}
	gone := map[string]bool{}
	out := rows[:0:0]
	for _, r := range rows {
		is, seen := gone[r.SessionID]
		if !seen {
			var err error
			if is, err = forgottenSession(tx, r.SessionID); err != nil {
				return nil, err
			}
			gone[r.SessionID] = is
		}
		if !is {
			out = append(out, r)
		}
	}
	return out, nil
}
