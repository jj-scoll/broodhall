package main

// What the daemon writes beside its data, and what clients make of it. daemon.json names the
// running daemon (pid, version, socket), so a session whose XDG_RUNTIME_DIR differs still
// finds it; daemon-error.json says why the last start failed. Both are hints: a client only
// uses a recorded socket that is ours and answers, so a stale file or a reused pid costs one
// refused dial and nothing else.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	daemonRecordName = "daemon.json"
	daemonErrorName  = "daemon-error.json"
)

var (
	errDaemonRunning = errors.New("a memory daemon is already running")
	// memdSockCheckEvery is how often the daemon looks whether its socket and record are
	// still there; a var for tests.
	memdSockCheckEvery = 5 * time.Second
	// memContextConnectWait is how long `memory context` waits for a daemon the launcher has
	// only just started to bind its socket, before it says memory cannot be reached.
	memContextConnectWait = 1500 * time.Millisecond
)

type daemonRecord struct {
	PID     int    `json:"pid"`
	Version string `json:"version"`
	Socket  string `json:"socket"`
	Started string `json:"started,omitempty"`
}

type daemonError struct {
	At      string `json:"at"`
	Version string `json:"version"`
	Reason  string `json:"reason"`
}

// writeFileAtomic replaces path with b, mode 0600: a reader sees the old file or the new one.
func writeFileAtomic(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // a no-op once renamed
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func readJSONFile(path string, v any) bool {
	b, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(b, v) == nil
}

func writeDaemonRecord(dir string, r daemonRecord) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, daemonRecordName), b)
}

func readDaemonRecord(dir string) (r daemonRecord, ok bool) {
	ok = readJSONFile(filepath.Join(dir, daemonRecordName), &r) && r.Socket != ""
	return r, ok
}

// removeDaemonRecord removes the record only while it still names this process.
func removeDaemonRecord(dir string) {
	if r, ok := readDaemonRecord(dir); ok && r.PID == os.Getpid() {
		os.Remove(filepath.Join(dir, daemonRecordName))
	}
}

// writeDaemonError records why the daemon could not start. The time of the first failure with
// the same reason is kept, so the notice can say since when.
func writeDaemonError(dir string, cause error) {
	reason := capText(memdRedact(cause.Error()), 300)
	e := daemonError{At: time.Now().UTC().Format(time.RFC3339), Version: memdOwnVersion(), Reason: reason}
	var old daemonError
	if readJSONFile(filepath.Join(dir, daemonErrorName), &old) && old.Reason == reason {
		e.At = old.At
	}
	b, err := json.Marshal(e)
	if err == nil {
		err = writeFileAtomic(filepath.Join(dir, daemonErrorName), b)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("memory: record start failure: %v", err)
	}
}

// ourSocket reports whether path is a unix socket owned by this user. The fallback runtime
// dir is under /tmp, where another user could have made the path first.
func ourSocket(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// memdDial connects to the daemon. For the default socket path it first tries the socket the
// daemon of this state dir recorded; any other path is dialled as given.
func memdDial(ctx context.Context, sock string) (net.Conn, error) {
	var d net.Dialer
	if sock == memdSockPath() {
		if r, ok := readDaemonRecord(memdDir()); ok && r.Socket != sock && ourSocket(r.Socket) {
			if c, err := d.DialContext(ctx, "unix", r.Socket); err == nil {
				return c, nil
			}
		}
	}
	return d.DialContext(ctx, "unix", sock)
}

func sameDir(a, b string) bool {
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(x, y)
}

// daemonAlreadyServing reports the recorded daemon of dir when it answers on its socket.
func daemonAlreadyServing(dir string) (daemonRecord, bool) {
	r, ok := readDaemonRecord(dir)
	if !ok || !ourSocket(r.Socket) {
		return r, false
	}
	// Dialled as given: memdDial's redirect is for clients.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	cl := &http.Client{Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", r.Socket)
		}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://memory/version", nil)
	if err != nil {
		return r, false
	}
	resp, err := cl.Do(req)
	if err != nil {
		return r, false
	}
	defer resp.Body.Close()
	var info memdInfo
	if json.NewDecoder(resp.Body).Decode(&info) != nil {
		return r, false
	}
	return r, info.Dir != "" && sameDir(info.Dir, dir)
}

// lockLoser reports the daemon that holds the database lock which made err, once it serves.
func lockLoser(dir string, err error) (daemonRecord, bool) {
	if !strings.Contains(err.Error(), "Conflicting lock") {
		return daemonRecord{}, false
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if r, ok := daemonAlreadyServing(dir); ok || time.Now().After(deadline) {
			return r, ok
		}
	}
}

// memdPidIsDaemon reports whether pid is alive and, where /proc can tell, still a memory
// process rather than one that reused the number.
func memdPidIsDaemon(pid int) bool {
	if pid <= 0 || !memdPidAlive(pid) {
		return false
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	return err != nil || strings.HasPrefix(string(comm), "memory")
}

// memdDiagnose says from the files in dir why the daemon cannot be reached and when the
// database was last written. ran is false where memory never ran: there is nothing to report.
func memdDiagnose(dir string) (why string, lastWrite time.Time, ran bool) {
	for _, name := range []string{"memory.duckdb", "memory.duckdb.wal"} {
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && fi.ModTime().After(lastWrite) {
			lastWrite, ran = fi.ModTime(), true
		}
	}
	rec, hasRec := readDaemonRecord(dir)
	var de daemonError
	hasErr := readJSONFile(filepath.Join(dir, daemonErrorName), &de)
	ran = ran || hasRec || hasErr
	// A failure newer than the running record says more than the record does.
	errNewer := hasErr && (!hasRec || de.At >= rec.Started)
	switch {
	case hasRec && !errNewer && memdPidIsDaemon(rec.PID):
		why = fmt.Sprintf("daemon %s (pid %d) is running but its socket %s does not answer", rec.Version, rec.PID, rec.Socket)
	case hasErr:
		why = fmt.Sprintf("the daemon could not start at %s: %s", de.At, de.Reason)
	case hasRec:
		why = fmt.Sprintf("the daemon (pid %d) is no longer running", rec.PID)
	default:
		why = "the daemon is not running"
	}
	return why + " (log: " + filepath.Join(dir, "memory.log") + ")", lastWrite, ran
}

// memdDownNotice is the one line a session gets when the daemon cannot be reached, "" where
// memory never ran.
func memdDownNotice(dir string, now time.Time) string {
	why, last, ran := memdDiagnose(dir)
	if !ran {
		return ""
	}
	s := "memory is not recording, or this session cannot reach it: " + why + "."
	if !last.IsZero() {
		s += " Last write to its database: " + wsAgo(now.Sub(last)) + " ago."
	}
	return s
}

// keepDaemonReachable puts the socket and the record back when something removes them (a
// cleaned runtime dir): the daemon still holds the database, so no other can take over.
func keepDaemonReachable(ctx context.Context, srv *http.Server, first *socketListener, dir string, rec daemonRecord) {
	cur, warned := first, ""
	t := time.NewTicker(memdSockCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if _, err := os.Lstat(cur.path); errors.Is(err, fs.ErrNotExist) {
			// The old listener stays open until the server stops, but no longer owns the path.
			cur.replaced.Store(true)
			err = os.MkdirAll(filepath.Dir(cur.path), 0o700)
			var ln *socketListener
			if err == nil {
				ln, err = bindSocket(cur.path)
			}
			if err != nil {
				if err.Error() != warned {
					warned = err.Error()
					log.Printf("memory: socket %s is gone and cannot be re-created: %v", cur.path, err)
				}
			} else {
				cur, warned = ln, ""
				log.Printf("memory: socket %s had vanished; re-created it", cur.path)
				go func() {
					if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
						log.Printf("memory: serve on re-created socket: %v", err)
					}
				}()
			}
		}
		if r, ok := readDaemonRecord(dir); !ok || r.PID != rec.PID {
			if _, err := os.Stat(dir); err == nil {
				writeDaemonRecord(dir, rec)
			}
		}
	}
}
