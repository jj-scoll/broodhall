package main

// Turning memory off. Disabling or uninstalling the plugin removes its hooks and leaves the
// daemon running, reading transcripts and sending tool calls. The daemon therefore reads
// Claude Code's settings and stops when they say the plugin is off.
//
// A wrong stop loses capture, so every doubt keeps it running: it stops only when no account,
// no recent project and no managed setting enables a memory plugin, the account that
// installed this binary disables or no longer lists it, and no hook has called for a while.
// A check on recent hook calls alone was rejected: a daemon restarted under running sessions,
// and accounts whose transcripts it tails without the plugin, never call.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

var (
	memdOffCheckEvery = 30 * time.Second
	memdOffQuiet      = 10 * time.Minute
	// memdManagedSettings is the organisation's settings file.
	memdManagedSettings = "/etc/claude-code/managed-settings.json"

	// memdExecutable says where this binary was installed; a variable for tests.
	memdExecutable = os.Executable

	lastHookCall atomic.Int64 // UnixNano of the last hook request, or of the daemon's start
)

// noteHookCall records that a plugin hook reached the daemon.
func noteHookCall() { lastHookCall.Store(time.Now().UnixNano()) }

// pluginConfigDir is the Claude config dir that installed exe as a plugin, "" for any other
// place (a local build): <config>/plugins/data/<plugin>/bin/<version>/memory.
func pluginConfigDir(exe string) string {
	data := filepath.Dir(filepath.Dir(filepath.Dir(exe)))
	plugins := filepath.Dir(filepath.Dir(data))
	if filepath.Base(filepath.Dir(filepath.Dir(exe))) != "bin" || filepath.Base(filepath.Dir(data)) != "data" ||
		filepath.Base(plugins) != "plugins" || !strings.HasPrefix(filepath.Base(data), "memory") ||
		strings.HasSuffix(filepath.Base(data), "-inline") { // --plugin-dir: listed in no settings
		return ""
	}
	return filepath.Dir(plugins)
}

// enabledMemory reads one settings file: the enabledPlugins values of memory@<any market>.
// err is set when the file is there and cannot be read or parsed: what it says is not known.
func enabledMemory(path string) (on, off bool, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, false, err
	}
	var s struct {
		Enabled map[string]any `json:"enabledPlugins"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return false, false, fmt.Errorf("%s: %w", path, err)
	}
	for k, v := range s.Enabled {
		if strings.HasPrefix(k, "memory@") {
			if v == false {
				off = true
			} else {
				on = true
			}
		}
	}
	return on, off, nil
}

// absent reports that there is no file at all, which says nothing either way.
func absent(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) }

// memdPluginOff says why the plugin that primary installed is off, or "" when it is on or
// that cannot be told.
func memdPluginOff(primary string, others, projects []string) string {
	files := []string{memdManagedSettings}
	for _, dir := range append([]string{primary}, others...) {
		files = append(files, filepath.Join(dir, "settings.json"), filepath.Join(dir, "settings.local.json"))
	}
	for _, p := range projects {
		files = append(files, filepath.Join(p, ".claude", "settings.json"), filepath.Join(p, ".claude", "settings.local.json"))
	}
	for _, f := range files {
		on, _, err := enabledMemory(f)
		if on || err != nil && !absent(err) {
			return "" // on, or not known: keep running
		}
	}
	if _, off, err := enabledMemory(filepath.Join(primary, "settings.local.json")); err == nil && off {
		return "disabled in " + filepath.Join(primary, "settings.local.json")
	}
	settings := filepath.Join(primary, "settings.json")
	_, off, err := enabledMemory(settings)
	switch {
	case err != nil:
		return ""
	case off:
		return "disabled in " + settings
	}
	listPath := filepath.Join(primary, "plugins", "installed_plugins.json")
	b, err := os.ReadFile(listPath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("memory: %s: %v", listPath, err)
		}
		return ""
	}
	var list struct {
		Plugins map[string]any `json:"plugins"`
	}
	if json.Unmarshal(b, &list) != nil || list.Plugins == nil {
		return ""
	}
	for k := range list.Plugins {
		if strings.HasPrefix(k, "memory@") {
			return ""
		}
	}
	return "uninstalled: " + listPath + " no longer lists it"
}

// watchPluginOff calls stop once the plugin has read as off twice running and no hook has
// called for memdOffQuiet.
func watchPluginOff(ctx context.Context, primary string, others []string, projects func() []string, stop func()) {
	t := time.NewTicker(memdOffCheckEvery)
	defer t.Stop()
	seen := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if time.Since(time.Unix(0, lastHookCall.Load())) < memdOffQuiet {
			seen = false
			continue
		}
		why := memdPluginOff(primary, others, projects())
		if why == "" || !seen {
			seen = why != ""
			continue
		}
		log.Printf("memory: stopping: the plugin is turned off (%s) and no hook has called for %v; a session with the plugin on starts it again", why, memdOffQuiet)
		stop()
		return
	}
}

// startPluginWatch watches for the plugin being turned off, when this binary is a plugin's.
// The accounts are those whose transcripts are tailed; the projects, those of recent sessions.
func startPluginWatch(ctx context.Context, db *sql.DB, roots map[string]string, stop func()) {
	exe, err := memdExecutable()
	if err != nil {
		return
	}
	primary := pluginConfigDir(exe)
	if primary == "" {
		return
	}
	var others []string
	for root := range roots {
		others = append(others, filepath.Dir(root))
	}
	noteHookCall() // the quiet period starts now
	go watchPluginOff(ctx, primary, others, func() []string { return recentProjectDirs(db) }, stop)
}

// recentProjectDirs are the directories of the last week's sessions: each may enable the
// plugin in its own settings.
func recentProjectDirs(db *sql.DB) []string {
	dirs, err := queryStrings(db, `SELECT DISTINCT cwd FROM sessions WHERE cwd <> ''
		AND last_seen_at > CAST(current_timestamp AS TIMESTAMP) - INTERVAL 7 DAY`)
	if err != nil {
		log.Printf("memory: recent projects: %v", err)
	}
	return dirs
}

// queryStrings returns a one-column query's non-empty values.
func queryStrings(db *sql.DB, q string) ([]string, error) {
	rows, err := db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		if s.String != "" {
			out = append(out, s.String)
		}
	}
	return out, rows.Err()
}
