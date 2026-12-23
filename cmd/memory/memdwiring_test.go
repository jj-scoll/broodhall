package main

// The daemon starts each of these; a test of the part alone does not show that it does.

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// serveRoots runs a daemon that tails roots, on scratch dirs and ports.
func serveRoots(t *testing.T, dir string, roots map[string]string) (done <-chan error) {
	t.Helper()
	fastWorkers(t)
	t.Setenv("MEMORY_DIR", dir)
	t.Setenv("XDG_RUNTIME_DIR", shortSockDir(t))
	oldUI, oldQ := memdUIAddr, memdQuackURI
	memdUIAddr = freeLoopbackAddr(t)
	freeQuackURI(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan error, 1)
	exited := make(chan struct{})
	go func() { ch <- memdServe(ctx, dir, roots); close(exited) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(20 * time.Second):
			t.Error("memdServe did not stop")
		}
		memdUIAddr, memdQuackURI = oldUI, oldQ
	})
	sock := memdSockPath()
	waitFor(t, "daemon healthz", func() bool {
		_, err := memGet(sock, "/healthz", time.Second)
		return err == nil
	})
	return ch
}

func TestMemdDaemonMakesBackups(t *testing.T) {
	db, dir := openTestMemd(t)
	seedNotes(t, db)
	db.Close()
	serveRoots(t, dir, map[string]string{t.TempDir(): "a"})
	waitFor(t, "a backup", func() bool { return len(listBackups(dir)) == 1 })
}

func TestMemdDaemonChecksWhoAsksTheUI(t *testing.T) {
	serveRoots(t, t.TempDir(), map[string]string{t.TempDir(): "a"})
	if os.Getuid() == 0 || len(memdProcNet) == 0 {
		t.Skip("who connects cannot be told apart here")
	}
	if _, err := os.ReadFile("/proc/net/tcp"); err != nil {
		t.Skip("no /proc/net/tcp")
	}
	own := memdOwnUID
	memdOwnUID = func() int { return own() + 1 } // this test is now "another user"
	t.Cleanup(func() { memdOwnUID = own })
	var status int
	waitFor(t, "the UI", func() bool {
		resp, err := http.Get("http://" + memdUIAddr + "/")
		if err != nil {
			return false
		}
		resp.Body.Close()
		status = resp.StatusCode
		return true
	})
	if status != http.StatusForbidden {
		t.Errorf("the UI answered another user: status %d", status)
	}
}

func TestMemdDaemonRemembersSkippedSessions(t *testing.T) {
	db, dir := openTestMemd(t)
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-w")
	os.MkdirAll(proj, 0o700)
	mustExec(t, db, `INSERT INTO transcript_offsets (path, session_id, updated_at) VALUES (?, 'seen', CAST(? AS TIMESTAMP))`,
		filepath.Join(proj, "seen.jsonl"), memdTS(time.Now().Add(-5*24*time.Hour)))
	db.Close()
	p := filepath.Join(proj, "missed.jsonl")
	os.WriteFile(p, []byte("{}\n"), 0o600)
	at := time.Now().Add(-3 * 24 * time.Hour)
	os.Chtimes(p, at, at)
	serveRoots(t, dir, map[string]string{root: "a"})
	waitFor(t, "the note of a skipped session", func() bool {
		var s skippedSessions
		return readJSONFile(filepath.Join(dir, skippedName), &s) && s.Count == 1
	})
}

func TestMemdDaemonStopsWhenThePluginIsOff(t *testing.T) {
	cfg := t.TempDir()
	offFiles(t, cfg, `{"enabledPlugins":{"memory@broodhall":false}}`, "")
	every, quiet, exe, managed := memdOffCheckEvery, memdOffQuiet, memdExecutable, memdManagedSettings
	memdOffCheckEvery, memdOffQuiet = 10*time.Millisecond, 500*time.Millisecond
	memdExecutable = func() (string, error) {
		return filepath.Join(cfg, "plugins/data/memory-broodhall/bin/1.0.0/memory"), nil
	}
	memdManagedSettings = filepath.Join(cfg, "no-managed.json")
	t.Cleanup(func() {
		memdOffCheckEvery, memdOffQuiet, memdExecutable, memdManagedSettings = every, quiet, exe, managed
	})
	done := serveRoots(t, t.TempDir(), map[string]string{filepath.Join(cfg, "projects"): "a"})
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the daemon kept running")
	}
}
