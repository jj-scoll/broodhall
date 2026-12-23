package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	memdMaxBody      = 1 << 20 // request body cap for POST /tool/{name}
	byFileMaxObs     = 3
	byFileMaxBytes   = 1500
	socketDialBudget = 500 * time.Millisecond
)

// socketDial dials the daemon socket; a variable so tests can simulate a dial timeout.
var socketDial = net.DialTimeout

// memdTools are the MCP tools served over POST /tool/{name}: the twelve memory tools minus smart_*.
var memdTools = map[string]func(db *sql.DB, args map[string]any) (string, error){
	"search":           memSearch,
	"timeline":         memTimeline,
	"get_observations": memGetObservations,
	"get_tool_uses":    memGetToolUses,
	"read_session":     memReadSession,
	"work_state_read":  memWorkStateRead,
	"work_state_write": memdUnlessOff(memWorkStateWrite),
	"save_memory":      memdUnlessOff(memSaveMemory),
}

// memdHandler serves the daemon's socket API:
//
//	GET  /healthz                      200 "ok"
//	GET  /version                      200, {"version","pid"} of this daemon (see registerControl)
//	POST /shutdown                     202, then the daemon drains and exits (see registerControl)
//	GET  /context?project=P[&source=S] 200, exactly contextJSON's bytes (SessionStart hook output);
//	                                   claims the project's unshown handoff (not for source=resume)
//	GET  /by-file?path=F[&project=P][&session_id=S]
//	                                   200, <= 3 observations touching F and not from session S,
//	                                   the newest, then decisions and bug fixes, <= 1500 bytes; empty body if none
//	GET  /cost[?days=N&include_sidechain=1&min_cache=N&top=N]
//	                                   200, the plain-text usage cost report (`memory cost`)
//	GET  /resume?id=REF | ?q=WORDS[&limit=N]
//	                                   200, JSON {"item","via"} or {"items"} for `memory resume`; 404 no match, 409 ambiguous id
//	POST /import[?dry_run=1]           202, JSON status; starts `memory import` in the background; 409 while one runs
//	GET  /import                       200, JSON status of the current or last import
//	POST /tool/{name}                  JSON object of arguments in, tool text out
//
// POST /tool status mapping, which the MCP server maps to isError: 200 is a normal result;
// 400 is a tool-reported failure (text beginning "Error:" or "Invalid", returned by the tool
// with a nil error; bad JSON; missing project for session_start_context) with the text as the
// body; 404 is an unknown tool; 405 a wrong method; 413 an oversize body; 500 a Go error
// from the tool (body is the error message).
func memdHandler(db *sql.DB) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if since, reason := (&uiAPI{db: db}).writesFailing(); !since.IsZero() {
			writeText(w, 503, "degraded: writes failing since "+since.UTC().Format(time.RFC3339)+": "+reason)
			return
		}
		writeText(w, 200, "ok")
	})
	registerControl(mux)
	registerForget(mux, db, memdDir())
	registerRemask(mux, db, memdDir())
	registerBackup(mux, db, memdDir())
	registerResume(mux, db)
	registerImport(mux)
	mux.HandleFunc("GET /context", func(w http.ResponseWriter, r *http.Request) {
		noteHookCall()
		project := r.URL.Query().Get("project")
		if project == "" {
			writeText(w, 400, "Error: project is required")
			return
		}
		if cwd := r.URL.Query().Get("cwd"); cwd != "" {
			ensureProjectAlias(db, cwd)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		out := contextJSON(buildStartContextIn(db, project, r.URL.Query().Get("source"), r.URL.Query().Get("session_id"), r.URL.Query().Get("cwd"), time.Now()))
		note := skippedNotice(memdDir())
		if _, err := w.Write(withUserNotice(out, note)); err == nil && note != "" && http.NewResponseController(w).Flush() == nil {
			skippedSaid(memdDir())
		}
	})
	mux.HandleFunc("GET /by-file", func(w http.ResponseWriter, r *http.Request) {
		noteHookCall()
		path := r.URL.Query().Get("path")
		if path == "" {
			writeText(w, 400, "Error: path is required")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), memdByFileDeadline)
		defer cancel()
		body, err := byFileCtx(ctx, db, path, r.URL.Query().Get("project"), r.URL.Query().Get("session_id"))
		if err != nil {
			writeText(w, 500, err.Error())
			return
		}
		writeText(w, 200, body)
	})
	mux.HandleFunc("GET /cost", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		o := costOpts{Days: 7, MinCache: 20000, Top: 10, Sidechain: q.Get("include_sidechain") == "1", Now: time.Now()}
		for name, dst := range map[string]*int{"days": &o.Days, "top": &o.Top} {
			if v := q.Get(name); v != "" {
				n, err := strconv.Atoi(v)
				if err != nil || n < 0 {
					writeText(w, 400, "Error: "+name+" must be a non-negative integer")
					return
				}
				*dst = n
			}
		}
		if v := q.Get("min_cache"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				writeText(w, 400, "Error: min_cache must be a non-negative integer")
				return
			}
			o.MinCache = n
		}
		out, err := buildCostReport(db, o)
		if err != nil {
			writeText(w, 500, err.Error())
			return
		}
		writeText(w, 200, out)
	})
	mux.HandleFunc("POST /tool/{name}", func(w http.ResponseWriter, r *http.Request) {
		noteHookCall() // the MCP server runs only while the plugin is on
		name := r.PathValue("name")
		fn, ok := memdTools[name]
		if !ok && name != "session_start_context" {
			writeText(w, 404, "Error: unknown tool "+name)
			return
		}
		args, status, msg := readArgs(w, r)
		if status != 0 {
			writeText(w, status, msg)
			return
		}
		var out string
		var err error
		if name == "session_start_context" {
			project := startContextProject(args)
			if project == "" {
				writeText(w, 400, `session_start_context needs a "project" or "projects" argument`)
				return
			}
			cwd := qStr(args, "cwd")
			if cwd != "" {
				ensureProjectAlias(db, cwd)
			}
			out = buildContextExcluding(db, project, time.Now(), nil, "", lazyHistory(db, project, cwd))
		} else {
			out, err = fn(db, args)
		}
		switch {
		case err != nil:
			writeText(w, 500, err.Error())
		case strings.HasPrefix(out, "Error:") || strings.HasPrefix(out, "Invalid"):
			writeText(w, 400, out)
		default:
			writeText(w, 200, out)
		}
	})
	mux.HandleFunc("/tool/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		writeText(w, 405, "Error: method not allowed")
	})
	return mux
}

func writeText(w http.ResponseWriter, code int, s string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	io.WriteString(w, s)
}

// readArgs decodes the JSON argument object; an empty body means no arguments.
func readArgs(w http.ResponseWriter, r *http.Request) (map[string]any, int, string) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, memdMaxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return nil, http.StatusRequestEntityTooLarge, "Error: request body too large"
		}
		return nil, 400, "Error: reading body: " + err.Error()
	}
	args := map[string]any{}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return args, 0, ""
	}
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return nil, 400, "Error: body must be a JSON object"
	}
	return args, 0, ""
}

// startContextProject follows the session_start_context arguments: "projects" (array or
// comma-separated string) or "project". The last project is primary; buildContext renders one
// project, so the last entry is used.
func startContextProject(args map[string]any) string {
	if ps := qList(args, "projects"); len(ps) > 0 {
		return strings.TrimSpace(ps[len(ps)-1])
	}
	if s, ok := args["projects"].(string); ok {
		parts := strings.Split(s, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			if p := strings.TrimSpace(parts[i]); p != "" {
				return p
			}
		}
	}
	return strings.TrimSpace(qStr(args, "project"))
}

// byFile lists observations whose observation_files path equals path or ends in "/"+path (the
// matching searchObs uses for path queries): the newest, then decisions and bug fixes, then others,
// cut to byFileMaxBytes on a rune boundary.
func byFile(db *sql.DB, path, project string) (string, error) {
	return byFileCtx(context.Background(), db, path, project, "")
}

// byFileCtx is byFile under ctx; the query is cancelled with it. A non-empty session leaves
// out that session's own notes: it already knows what they say.
func byFileCtx(ctx context.Context, db *sql.DB, path, project, session string) (string, error) {
	p := strings.TrimPrefix(path, "./")
	q := `SELECT ` + obsCols + ` FROM observations
		WHERE id IN (SELECT observation_id FROM observation_files WHERE path = ? OR path LIKE ? ESCAPE '\')`
	args := []any{p, "%/" + likeEscape(p)}
	pc, pa := projAnd(db, "project", project)
	q += pc
	args = append(args, pa...)
	if session != "" {
		q += ` AND session_id <> ?`
		args = append(args, session)
	}
	// The newest note always gets a slot; decisions and bug fixes come before the rest.
	q += ` ORDER BY row_number() OVER (ORDER BY created_at DESC, id DESC) = 1 DESC,
		type IN ('decision', 'bugfix') DESC, created_at DESC, id DESC LIMIT ?`
	args = append(args, byFileMaxObs)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return "", fmt.Errorf("by-file: %w", err)
	}
	defer rows.Close()
	obs, err := scanObs(rows)
	if err != nil {
		return "", fmt.Errorf("by-file: %w", err)
	}
	var b strings.Builder
	for _, o := range obs {
		fmt.Fprintf(&b, "#%d %s %s: %s", o.id, isoDay(o.created), typeWord(o.typ), ctxFlat(o.title))
		if o.subtitle != "" {
			b.WriteString(" - " + ctxFlat(o.subtitle))
		}
		b.WriteByte('\n')
	}
	s := b.String()
	if len(s) > byFileMaxBytes {
		n := byFileMaxBytes
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n]
	}
	return s, nil
}

// socketListener is a unix listener that removes its socket path on Close only while the
// path is still the socket it bound. net's own unlink-on-close is off: it unlinks by name,
// which would delete a newer daemon's socket if this path has been rebound since.
type socketListener struct {
	*net.UnixListener
	path     string
	fi       os.FileInfo // the socket as bound, for os.SameFile
	replaced atomic.Bool // the path was bound again (keepDaemonReachable): leave it
}

func (l *socketListener) Close() error {
	err := l.UnixListener.Close()
	if fi, serr := os.Lstat(l.path); serr == nil && !l.replaced.Load() && os.SameFile(fi, l.fi) {
		os.Remove(l.path)
	}
	return err
}

// listenSocket listens on a unix socket at path with mode 0600 from creation (umask 0177
// around bind; the umask is process-wide, so call it at daemon start, not concurrently with
// file creation). A leftover socket is removed only when dialing it is refused (nobody
// listening); a live listener, or one that cannot be verified (dial timeout, other error),
// yields an error and its socket is left alone. The returned listener's Close removes the
// path only if it is still the socket this call created.
func listenSocket(path string) (net.Listener, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		c, err := socketDial("unix", path, socketDialBudget)
		switch {
		case err == nil:
			c.Close()
			return nil, fmt.Errorf("%s: already in use by a running daemon", path)
		case errors.Is(err, syscall.ECONNREFUSED):
			// Nobody listening: stale.
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return nil, fmt.Errorf("remove stale socket: %w", err)
			}
		case errors.Is(err, os.ErrNotExist):
			// Vanished since the Lstat.
		default:
			return nil, fmt.Errorf("%s: cannot verify the socket is stale (a busy daemon may own it): %w", path, err)
		}
	}
	old := syscall.Umask(0o177)
	defer syscall.Umask(old)
	ln, err := bindSocket(path)
	if err != nil {
		return nil, err
	}
	return ln, nil
}

// bindSocket binds path and sets mode 0600, without touching the umask: it is safe while
// other goroutines create files, inside a directory only this user can enter.
func bindSocket(path string) (*socketListener, error) {
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", path, err)
	}
	ul := ln.(*net.UnixListener)
	ul.SetUnlinkOnClose(false)
	sl := &socketListener{UnixListener: ul, path: path}
	fi, err := os.Lstat(path)
	if err != nil {
		ul.Close()
		return nil, fmt.Errorf("stat socket: %w", err)
	}
	sl.fi = fi
	if err := os.Chmod(path, 0o600); err != nil {
		sl.Close()
		return nil, fmt.Errorf("chmod socket: %w", err)
	}
	return sl, nil
}
