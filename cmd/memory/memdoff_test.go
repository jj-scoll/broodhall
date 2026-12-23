package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// offFiles writes a config dir's settings and installed-plugin list; "" leaves a file out.
func offFiles(t *testing.T, cfg, settings, installed string) {
	t.Helper()
	for name, body := range map[string]string{"settings.json": settings, "plugins/installed_plugins.json": installed} {
		if body == "" {
			continue
		}
		p := filepath.Join(cfg, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMemdPluginOff(t *testing.T) {
	const (
		on        = `{"enabledPlugins":{"memory@broodhall":true}}`
		off       = `{"enabledPlugins":{"memory@broodhall":false}}`
		none      = `{"model":"x"}`
		installed = `{"version":2,"plugins":{"memory@broodhall":[{}]}}`
		removed   = `{"version":2,"plugins":{"other@broodhall":[{}]}}`
	)
	type files struct{ settings, installed string }
	for _, tt := range []struct {
		name           string
		primary, other files
		project        string // a recent session's .claude/settings.json
		want           bool
	}{
		{"enabled", files{on, installed}, files{}, "", false},
		{"disabled", files{off, installed}, files{}, "", true},
		{"uninstalled", files{none, removed}, files{}, "", true},
		{"disabled here, enabled in another account", files{off, installed}, files{on, installed}, "", false},
		{"disabled for the user, enabled by a project", files{off, installed}, files{}, on, false},
		{"installed for a project only", files{none, installed}, files{}, "", false},
		{"settings unreadable", files{`{"enabledPlugins":`, removed}, files{}, "", false},
		{"no settings file", files{"", removed}, files{}, "", false},
		{"no installed list", files{none, ""}, files{}, "", false},
		{"unknown installed format", files{none, `{"version":9}`}, files{}, "", false},
		{"disabled here, the other account half written", files{off, installed}, files{`{"enabledPlugins":`, ""}, "", false},
		{"disabled here, a project file does not parse", files{off, installed}, files{}, `{"enabledPlugins":`, false},
		{"one of two markets still on", files{`{"enabledPlugins":{"memory@broodhall":false,"memory@fork":true}}`, installed}, files{}, "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			primary, other, proj := t.TempDir(), t.TempDir(), t.TempDir()
			offFiles(t, primary, tt.primary.settings, tt.primary.installed)
			offFiles(t, other, tt.other.settings, tt.other.installed)
			if tt.project != "" {
				offFiles(t, filepath.Join(proj, ".claude"), tt.project, "")
			}
			why := memdPluginOff(primary, []string{other}, []string{proj})
			if (why != "") != tt.want {
				t.Errorf("off = %q, want off=%v", why, tt.want)
			}
		})
	}
}

func TestMemdPluginConfigDir(t *testing.T) {
	for _, tt := range []struct{ exe, want string }{
		{"/h/.claude/plugins/data/memory-broodhall/bin/1.2.3/memory", "/h/.claude"},
		{"/h/.claude-work/plugins/data/memory/bin/1.2.3/memory", "/h/.claude-work"},
		{"/src/broodhall/memory", ""}, // a local build is never turned off
		{"/tmp/go-build/memory.test", ""},
		{"/h/.claude/plugins/data/memory-inline/bin/1.2.3/memory", ""},
	} {
		if got := pluginConfigDir(tt.exe); got != tt.want {
			t.Errorf("pluginConfigDir(%q) = %q, want %q", tt.exe, got, tt.want)
		}
	}
}

func TestMemdWatchPluginOffStopsOnlyWhenQuiet(t *testing.T) {
	oldEvery, oldQuiet := memdOffCheckEvery, memdOffQuiet
	memdOffCheckEvery, memdOffQuiet = 10*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { memdOffCheckEvery, memdOffQuiet = oldEvery, oldQuiet })
	cfg := t.TempDir()
	offFiles(t, cfg, `{"enabledPlugins":{"memory@broodhall":false}}`, "")

	start := time.Now()
	stopped := make(chan time.Duration, 1)
	noteHookCall()
	ctx := t.Context()
	go watchPluginOff(ctx, cfg, nil, func() []string { return nil }, func() { stopped <- time.Since(start) })
	// Hook calls keep arriving: a session still runs the plugin's hooks.
	for time.Since(start) < 500*time.Millisecond {
		noteHookCall()
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case d := <-stopped:
		t.Fatalf("stopped after %v while hooks were calling", d)
	default:
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("never stopped")
	}
}

func TestMemdRecentProjectDirs(t *testing.T) {
	db, _ := openTestMemd(t)
	if _, err := db.Exec(`INSERT INTO sessions (session_id, cwd, last_seen_at) VALUES
		('a', '/w/new', current_timestamp), ('b', '/w/old', TIMESTAMP '2001-01-01'), ('c', '', current_timestamp)`); err != nil {
		t.Fatal(err)
	}
	if got := recentProjectDirs(db); len(got) != 1 || got[0] != "/w/new" {
		t.Errorf("recentProjectDirs = %v", got)
	}
}

// The organisation's file counts like any other: unread means not known.
func TestMemdPluginOffWithAnUnreadableManagedFile(t *testing.T) {
	old := memdManagedSettings
	memdManagedSettings = filepath.Join(t.TempDir(), "managed-settings.json")
	t.Cleanup(func() { memdManagedSettings = old })
	if err := os.WriteFile(memdManagedSettings, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := t.TempDir()
	offFiles(t, cfg, `{"enabledPlugins":{"memory@broodhall":false}}`, "")
	if why := memdPluginOff(cfg, nil, nil); why != "" {
		t.Errorf("off = %q with the managed settings unread", why)
	}
}
