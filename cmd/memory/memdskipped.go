package main

// The tailer reaches back at most memdBackfillMax. After a longer outage, sessions written
// before that are not read, so the daemon counts them at start and tells the next session.

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const skippedName = "skipped.json"

type skippedSessions struct {
	Count          int       `json:"count"`
	Oldest, Newest time.Time // last change of the skipped transcripts
}

func (s *skippedSessions) add(at time.Time, n int) {
	s.Count += n
	if s.Oldest.IsZero() || at.Before(s.Oldest) {
		s.Oldest = at
	}
	if at.After(s.Newest) {
		s.Newest = at
	}
}

// countSkippedSessions counts the transcripts with no stored offset that were written after
// their root was last tailed and before the tailer's reach. Call it before the tailer runs:
// the first pass moves what is "last tailed".
func countSkippedSessions(db *sql.DB, roots map[string]string, startedAt time.Time) (skippedSessions, error) {
	var out skippedSessions
	rows, err := db.Query(`SELECT path, updated_at FROM transcript_offsets`)
	if err != nil {
		return out, fmt.Errorf("count skipped sessions: %w", err)
	}
	defer rows.Close()
	known := map[string]bool{}
	covered := map[string]time.Time{}
	for rows.Next() {
		var path string
		var at time.Time
		if err := rows.Scan(&path, &at); err != nil {
			return out, fmt.Errorf("count skipped sessions: %w", err)
		}
		known[path] = true
		for root := range roots {
			if strings.HasPrefix(path, filepath.Clean(root)+string(filepath.Separator)) && at.After(covered[root]) {
				covered[root] = at
			}
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("count skipped sessions: %w", err)
	}
	reach := startedAt.Add(-memdBackfillMax - memdSkipMargin)
	for root := range roots {
		since, ok := covered[root]
		if !ok || !since.Before(reach) {
			continue
		}
		filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() == "subagents" || strings.HasSuffix(d.Name(), "observer-cwd") {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".jsonl") || known[path] {
				return nil
			}
			if fi, err := d.Info(); err == nil && fi.ModTime().After(since) && fi.ModTime().Before(reach) {
				out.add(fi.ModTime(), 1)
			}
			return nil
		})
	}
	return out, nil
}

// saveSkipped adds s to what has not been said yet.
func saveSkipped(dir string, s skippedSessions) {
	if s.Count == 0 {
		return
	}
	var old skippedSessions
	if readJSONFile(filepath.Join(dir, skippedName), &old) && old.Count > 0 {
		s.add(old.Oldest, old.Count)
		s.add(old.Newest, 0)
	}
	b, err := json.Marshal(s)
	if err == nil {
		err = writeFileAtomic(filepath.Join(dir, skippedName), b)
	}
	if err != nil {
		log.Printf("memory: remember skipped sessions: %v", err)
	}
}

// skippedNotice returns the line for the user, "" when there is none. It stays until
// skippedSaid: the reply that carries it may never arrive.
func skippedNotice(dir string) string {
	var s skippedSessions
	if !readJSONFile(filepath.Join(dir, skippedName), &s) || s.Count == 0 {
		return ""
	}
	return fmt.Sprintf("memory skipped %d older session(s), last changed %s to %s: they were written while it was not running for more than a day. `%s` records their text; no notes are written for them.",
		s.Count, s.Oldest.Local().Format("2006-01-02"), s.Newest.Local().Format("2006-01-02"), cliCmd("import"))
}

func skippedSaid(dir string) {
	if err := os.Remove(filepath.Join(dir, skippedName)); err != nil && !os.IsNotExist(err) {
		log.Printf("memory: skipped notice: %v", err)
	}
}

// withUserNotice adds note to a SessionStart hook output, for the model and, as
// systemMessage, for the user. The whole stays within contextGuard: the end of the block
// gives way. An output it cannot read is returned as it is.
func withUserNotice(out []byte, note string) []byte {
	if note == "" {
		return out
	}
	var m map[string]any
	if json.Unmarshal(out, &m) != nil {
		return out
	}
	h, ok := m["hookSpecificOutput"].(map[string]any)
	if !ok {
		return out
	}
	block, _ := h["additionalContext"].(string)
	m["systemMessage"] = note
	encode := func(block string) []byte {
		h["additionalContext"] = strings.TrimSpace(block + "\n\n" + note)
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if enc.Encode(m) != nil {
			return nil
		}
		return bytes.TrimRight(buf.Bytes(), "\n")
	}
	full := encode(block)
	for n := len(block); len(full) > contextGuard && n > 0; {
		n -= min(n, len(full)-contextGuard+len(ctxCutMarker))
		full = encode(clipBytes(block, n) + ctxCutMarker)
	}
	if full == nil {
		return out
	}
	return full
}
