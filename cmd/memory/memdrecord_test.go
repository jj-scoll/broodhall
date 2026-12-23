package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startTestDaemon runs memdServe on a scratch state dir with a scratch runtime dir, the UI
// and Quack on free ports, and returns the state dir, the socket and a stop function.
func startTestDaemon(t *testing.T, dir string) (sock string, stop func()) {
	t.Helper()
	fastWorkers(t)
	t.Setenv("MEMORY_DIR", dir)
	t.Setenv("XDG_RUNTIME_DIR", shortSockDir(t))
	oldUI, oldQ := memdUIAddr, memdQuackURI
	memdUIAddr = freeLoopbackAddr(t)
	freeQuackURI(t)
	sock = memdSockPath()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	root := t.TempDir()
	go func() { done <- memdServe(ctx, dir, map[string]string{root: "acct"}) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("memdServe: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("memdServe did not stop")
		}
		memdUIAddr, memdQuackURI = oldUI, oldQ
	}
	t.Cleanup(stop)
	waitFor(t, "daemon healthz", func() bool {
		_, err := memGet(sock, "/healthz", time.Second)
		return err == nil
	})
	waitFor(t, "daemon record", func() bool {
		r, ok := readDaemonRecord(dir)
		return ok && r.PID == os.Getpid() && r.Socket == sock
	})
	return sock, stop
}

func TestMemdRecordFindsDaemonFromAnotherRuntimeDir(t *testing.T) {
	dir := t.TempDir()
	sock, stop := startTestDaemon(t, dir)
	rec, ok := readDaemonRecord(dir)
	if !ok || rec.Socket != sock || rec.PID != os.Getpid() {
		t.Fatalf("record = %+v, %v; want socket %s and this pid", rec, ok, sock)
	}
	if fi, err := os.Stat(filepath.Join(dir, daemonRecordName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("daemon.json: %v %v, want mode 600", fi, err)
	}

	// A session without the same XDG_RUNTIME_DIR (ssh, cron).
	t.Setenv("XDG_RUNTIME_DIR", shortSockDir(t))
	if _, err := memGet(memdSockPath(), "/healthz", time.Second); err != nil {
		t.Fatalf("client from another runtime dir: %v", err)
	}
	// Its own daemon start leaves the running one alone and says so.
	err := memdServe(context.Background(), dir, nil)
	if !errors.Is(err, errDaemonRunning) {
		t.Fatalf("second daemon: %v, want errDaemonRunning", err)
	}
	if after, _ := readDaemonRecord(dir); after != rec {
		t.Errorf("second daemon changed the record: %+v", after)
	}
	if _, err := os.Stat(filepath.Join(dir, daemonErrorName)); !os.IsNotExist(err) {
		t.Errorf("a second daemon is no failure, but daemon-error exists: %v", err)
	}

	stop()
	if _, ok := readDaemonRecord(dir); ok {
		t.Error("daemon.json left behind by a clean stop")
	}
}

func TestMemdRecreatesVanishedSocket(t *testing.T) {
	old := memdSockCheckEvery
	memdSockCheckEvery = 50 * time.Millisecond
	t.Cleanup(func() { memdSockCheckEvery = old })
	sock, stop := startTestDaemon(t, t.TempDir())
	if err := os.Remove(sock); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "socket back", func() bool {
		_, err := memGet(sock, "/healthz", time.Second)
		return err == nil
	})
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("new socket: %v %v, want mode 600", fi, err)
	}
	stop()
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Errorf("socket left after stop: %v", err)
	}
}

// A record left by a crashed daemon (dead socket, pid since reused by another process) must
// neither steer clients away from a live daemon nor stop a new one from starting.
func TestMemdStaleRecordIsIgnored(t *testing.T) {
	dir := t.TempDir()
	dead := filepath.Join(shortSockDir(t), "dead.sock")
	ln, err := net.Listen("unix", dead)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	stale := daemonRecord{PID: os.Getpid(), Version: "1.0.0", Socket: dead}
	if err := writeDaemonRecord(dir, stale); err != nil {
		t.Fatal(err)
	}
	sock, _ := startTestDaemon(t, dir)
	if rec, _ := readDaemonRecord(dir); rec.Socket != sock {
		t.Fatalf("record still %+v", rec)
	}
	// And a stale record written after the start (a rollback leaves one): own socket wins.
	if err := writeDaemonRecord(dir, stale); err != nil {
		t.Fatal(err)
	}
	if _, err := memGet(memdSockPath(), "/healthz", time.Second); err != nil {
		t.Fatalf("own socket not used past a stale record: %v", err)
	}
}

func TestMemdHandoverReachesRecordedDaemon(t *testing.T) {
	oldV, oldAlive := memdOwnVersion, memdPidAlive
	memdOwnVersion = func() string { return "1.0.0" }
	memdPidAlive = func(int) bool { return false } // the "old daemon" is this test process
	t.Cleanup(func() { memdOwnVersion, memdPidAlive = oldV, oldAlive })
	sock, _ := startTestDaemon(t, t.TempDir())

	t.Setenv("XDG_RUNTIME_DIR", shortSockDir(t))
	got, note := memdHandover(memdSockPath(), "2.0.0", 10*time.Second)
	if got != handoverReplaced {
		t.Fatalf("handover = %v %q, want replaced", got, note)
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Errorf("old daemon's socket still there: %v", err)
	}
}

func contextOutput(t *testing.T, payload string) string {
	t.Helper()
	ir, iw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	or, ow, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(iw, payload)
	iw.Close()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = ir, ow
	defer func() { os.Stdin, os.Stdout = oldIn, oldOut }()
	code := memContext(nil)
	ow.Close()
	b, _ := io.ReadAll(or)
	if code != 0 {
		t.Fatalf("memContext exit %d", code)
	}
	if !json.Valid(b) {
		t.Fatalf("not JSON: %q", b)
	}
	return string(b)
}

func TestMemdContextSaysWhyMemoryIsNotRecording(t *testing.T) {
	old := memdProjectKey
	memdProjectKey = func(string) string { return "p" }
	t.Cleanup(func() { memdProjectKey = old })
	oldWait := memContextConnectWait
	memContextConnectWait = 100 * time.Millisecond
	t.Cleanup(func() { memContextConnectWait = oldWait })

	dbAt := time.Now().Add(-3 * time.Hour)
	withDB := func(t *testing.T) string {
		dir := t.TempDir()
		p := filepath.Join(dir, "memory.duckdb")
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, dbAt, dbAt); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T) string
		want  []string
	}{
		{"socket lost, daemon alive", func(t *testing.T) string {
			dir := withDB(t)
			writeDaemonRecord(dir, daemonRecord{PID: os.Getpid(), Version: "9.9.9", Socket: "/nonexistent/memory.sock"})
			return dir
		}, []string{"not recording", "/nonexistent/memory.sock", "about 3 hours"}},
		{"failed to start", func(t *testing.T) string {
			dir := withDB(t)
			writeDaemonError(dir, errors.New("open memory.duckdb: Corrupt database file"))
			return dir
		}, []string{"not recording", "Corrupt database file", "about 3 hours"}},
		{"gone without a word", withDB, []string{"not recording", "memory.log"}},
		{"never ran", func(t *testing.T) string { return t.TempDir() }, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("MEMORY_DIR", tt.setup(t))
			t.Setenv("XDG_RUNTIME_DIR", shortSockDir(t))
			out := contextOutput(t, `{"cwd":"/work/p"}`)
			if tt.want == nil && strings.Contains(out, "not recording") {
				t.Errorf("notice on a machine where memory never ran: %s", out)
			}
			for _, w := range tt.want {
				if !strings.Contains(out, w) {
					t.Errorf("output lacks %q: %s", w, out)
				}
			}
		})
	}
}

func TestMemdMCPUnreachableDoesNotTellToRunServe(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MEMORY_DIR", dir)
	writeDaemonError(dir, errors.New("open memory.duckdb: Corrupt database file"))
	var out strings.Builder
	in := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","arguments":{"query":"x"}}}` + "\n"
	memMCP(strings.NewReader(in), &out, filepath.Join(shortSockDir(t), "none.sock"))
	if strings.Contains(out.String(), "Start it with") || !strings.Contains(out.String(), "Corrupt database file") {
		t.Errorf("reply = %s", out.String())
	}
}

func TestMemdHealthReportsFailingWrites(t *testing.T) {
	db, _ := openTestMemd(t)
	a := &uiAPI{db: db}
	resetWriteHealth()
	t.Cleanup(resetWriteHealth)
	probeFails := true
	oldProbe := memdWriteProbe
	memdWriteProbe = func(d *uiAPI) error {
		if probeFails {
			return errors.New("IO Error: Could not write file: No space left on device")
		}
		return oldProbe(d)
	}
	t.Cleanup(func() { memdWriteProbe = oldProbe })

	if h := a.healthState(); h.Status != "ok" {
		t.Fatalf("healthy database reports %+v", h)
	}
	withWrite(func() error { return errors.New("IO Error: Could not write file: No space left on device") })
	h := a.healthState()
	if h.Status != "degraded" || len(h.Problems) != 1 || h.Problems[0].ID != "writes_failing" ||
		!strings.Contains(h.Problems[0].Text, "No space left") || h.Problems[0].Since == "" {
		t.Fatalf("health = %+v", h)
	}
	probeFails = false
	if h := a.healthState(); h.Status != "ok" {
		t.Errorf("health after the disk was freed = %+v", h)
	}
}
