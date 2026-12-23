package main

// Backups hold copies of notes and to-dos, so `memory forget` rewrites every kept one.

import (
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// forgetFilter splits the rows of one backup into those that survive the forget and those
// that go.
func forgetFilter(p *forgetPlan, rows []backupRow) (keep, gone []backupRow) {
	removed := map[string]bool{}
	for _, id := range p.Removed {
		removed[id] = true
	}
	goneObs, goneSum := map[string]bool{}, map[string]bool{}
	hit := func(r backupRow) bool {
		if r.Table == "forgotten_sessions" || r.Table == "forgotten_rows" {
			return false
		}
		if removed[r.Table+"\x00"+identityOf(r.Table, r.Row)] {
			return true
		}
		sid := str(r.Row["session_id"])
		if p.Spec.Project != "" {
			for _, k := range p.Keys {
				if r.Row["project"] == k || r.Row["old_key"] == k || r.Row["new_key"] == k {
					return true
				}
			}
			return str(r.Row["project"]) == "" && slices.Contains(p.Scope, sid)
		}
		if slices.Contains(p.Sessions, sid) {
			return true
		}
		for column, v := range r.Row {
			if p.Spec.Match != "" && !forgetMetadata[column] && holdsText(valueText(v), p.Spec.Match) {
				return true
			}
		}
		return false
	}
	// Parents come first in a backup (backupTables), so their ids are known in time.
	for _, r := range rows {
		drop := hit(r) ||
			r.Table == "observation_files" && goneObs[str(r.Row["observation_id"])] ||
			r.Table == "compactions" && goneSum[str(r.Row["summary_id"])]
		if !drop {
			keep = append(keep, r)
			continue
		}
		gone = append(gone, r)
		switch r.Table {
		case "observations":
			goneObs[str(r.Row["id"])] = true
		case "summaries":
			goneSum[str(r.Row["id"])] = true
		}
	}
	return keep, gone
}

// valueText is a backup value as it can be searched.
func valueText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// partialBackups are the files a killed backup left. They are never restored from.
func partialBackups(dir string) []string {
	m, _ := filepath.Glob(filepath.Join(dir, backupDirName, "tmp-*"))
	return m
}

// planBackups finds what each kept backup gives up. One that cannot be read cannot be
// cleaned; it may be the only copy of older notes, so it is left and named.
func planBackups(dir string, p *forgetPlan) {
	p.Partial = partialBackups(dir)
	for _, f := range listBackups(dir) {
		rows, err := readBackup(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			p.BadBackups = append(p.BadBackups, f)
			continue
		}
		keep, gone := forgetFilter(p, rows)
		for _, r := range keep {
			for column, v := range r.Row {
				if p.Spec.Match != "" && forgetMetadata[column] && holdsText(valueText(v), p.Spec.Match) {
					p.Left = append(p.Left, fmt.Sprintf("the saved backup %s (%s.%s)", f, r.Table, column))
				}
			}
		}
		if len(gone) > 0 {
			p.Backups = append(p.Backups, f)
			p.BackupRows += len(gone)
			for _, r := range gone {
				p.Rows = append(p.Rows, fmt.Sprintf("backup %x", md5.Sum([]byte(r.Table+"\x00"+identityOf(r.Table, r.Row)+"\x00"+valueText(r.Row)))))
			}
		}
	}
}

// rewriteBackups runs before the database is swapped: if the forget stops here, the database
// still holds everything, the next daily backup brings it back, and the command can be rerun.
func rewriteBackups(p *forgetPlan) error {
	for _, f := range p.Backups {
		rows, err := readBackup(f)
		if err != nil {
			return err
		}
		keep, _ := forgetFilter(p, rows)
		// The forgotten ids go along, so that a database restored from this file does not
		// import them again.
		err = writeBackupFile(f, func(put func(backupRow) error) error {
			for _, id := range p.Sessions {
				if err := put(backupRow{"forgotten_sessions", map[string]any{"session_id": id}}); err != nil {
					return err
				}
			}
			for _, k := range p.keys {
				if err := put(backupRow{"forgotten_rows", map[string]any{"kind": k.Kind, "key": k.Key}}); err != nil {
					return err
				}
			}
			for _, r := range keep {
				if err := put(r); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	for _, f := range p.Partial {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
