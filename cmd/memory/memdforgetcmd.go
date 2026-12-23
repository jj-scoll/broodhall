package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Measured rates for the estimate.
const (
	secondsPerNote = 2500 * time.Microsecond
	secondsPerMB   = 50 * time.Millisecond
)

const (
	maintenanceLockName = "maintenance.lock"
	forgetStopBudget    = 30 * time.Second
)

var errMaintenance = errors.New("memory maintenance (forget) is running")

// lockMaintenance takes the state dir's lock: shared for the daemon's lifetime, exclusive for
// an offline rewrite, which must not run beside a daemon.
func lockMaintenance(dir string, how int) (release func(), err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, maintenanceLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errMaintenance
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}

const (
	// forgetPlanLimit is how long a preview may take: a large database needs minutes.
	forgetPlanLimit = 15 * time.Minute
	forgetShownName = "forget.shown.json"
)

// cliCmd is how a plugin user types a memory subcommand: memory is not on their PATH. The
// docs define m.
func cliCmd(args string) string {
	if root := os.Getenv("CLAUDE_PLUGIN_ROOT"); root != "" {
		return `sh "` + root + `/scripts/run.sh" ` + args
	}
	return `sh "${m}scripts/run.sh" ` + args
}

// forgetShown is what the last preview listed: hashes only, never text.
type forgetShown struct {
	Spec string   `json:"spec"`
	DB   string   `json:"db"` // which database file it was
	Rows []string `json:"rows"`
}

func specHash(s forgetSpec) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s.Session+"\x00"+s.Project+"\x00"+s.Match)))
}

// forgetShownLife is how long a preview stands.
const forgetShownLife = time.Hour

// databaseID names the database file, so that a replaced one is not taken for the old.
func databaseID(dir string) string {
	var st syscall.Stat_t
	if err := syscall.Stat(filepath.Join(dir, "memory.duckdb"), &st); err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}

func saveShown(dir string, p *forgetPlan) error {
	b, err := json.Marshal(forgetShown{specHash(p.Spec), databaseID(dir), p.Rows})
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, forgetShownName), b)
}

// wasShown reports whether a preview of the same request listed everything p removes.
func wasShown(dir string, p *forgetPlan) bool {
	var s forgetShown
	path := filepath.Join(dir, forgetShownName)
	fi, err := os.Stat(path)
	if err != nil || time.Since(fi.ModTime()) > forgetShownLife {
		return false
	}
	if !readJSONFile(path, &s) || s.Spec != specHash(p.Spec) || s.DB != databaseID(dir) {
		return false
	}
	shown := make(map[string]bool, len(s.Rows))
	for _, r := range s.Rows {
		shown[r] = true
	}
	return !slices.ContainsFunc(p.Rows, func(r string) bool { return !shown[r] })
}

// runningDaemon asks the daemon, if any, who it is.
func runningDaemon(sock string) (memdInfo, bool) {
	var info memdInfo
	status, body, err := memGetStatus(sock, "/version", 2*time.Second)
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &info) != nil {
		return info, false
	}
	return info, true
}

func stopDaemon(sock string, info memdInfo) error {
	if _, _, err := memRequest(http.MethodPost, sock, "/shutdown", 2*time.Second); err != nil {
		return fmt.Errorf("stop the daemon: %w", err)
	}
	for deadline := time.Now().Add(forgetStopBudget); !memdDaemonGone(sock, info.PID); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			return fmt.Errorf("the daemon (pid %d) did not stop within %v", info.PID, forgetStopBudget)
		}
	}
	return nil
}

// lockWait retries: a stopping daemon releases the lock just after its socket.
func lockWait(dir string) (func(), error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		release, err := lockMaintenance(dir, syscall.LOCK_EX)
		if !errors.Is(err, errMaintenance) || time.Now().After(deadline) {
			return release, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func memForgetCmd(args []string) int { return memForgetTo(args, os.Stdout, os.Stderr) }

func memForgetTo(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("forget", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var spec forgetSpec
	fs.StringVar(&spec.Session, "session", "", "forget one session, by id or unique prefix")
	fs.StringVar(&spec.Project, "project", "", "forget everything recorded for a project")
	fs.StringVar(&spec.Match, "match", "", "forget every record holding this text (any case)")
	yes := fs.Bool("yes", false, "remove; without it only show what would be removed")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(errOut, "memory forget:", err)
		return 1
	}
	if fs.NArg() > 0 {
		return fail(fmt.Errorf("unexpected %q (quote a text with spaces)", fs.Arg(0)))
	}
	if err := spec.validate(); err != nil {
		return fail(err)
	}
	if spec.Match != "" && os.Getenv("CLAUDECODE") != "" {
		return fail(errors.New("run --match in a terminal outside Claude Code: from inside a session the command itself, with the text, is recorded again"))
	}
	dir, sock := memdDir(), memdSockPath()
	if _, err := os.Stat(filepath.Join(dir, "memory.duckdb")); err != nil {
		return fail(fmt.Errorf("no database in %s: %w", dir, err))
	}
	info, running := runningDaemon(sock)
	// Never stop a daemon that does not say it serves this state dir.
	if running && !sameDir(info.Dir, dir) {
		return fail(fmt.Errorf("the daemon on %s (pid %d, version %s) does not serve %s as far as it says; stop it yourself first", sock, info.PID, info.Version, dir))
	}
	preview := func() (*forgetPlan, error) {
		if running {
			return fetchForgetPlan(sock, spec)
		}
		release, err := lockMaintenance(dir, syscall.LOCK_EX)
		if err != nil {
			return nil, err
		}
		defer release()
		return localForgetPlan(dir, spec)
	}
	// show prints p and remembers it as what --yes may remove.
	show := func(p *forgetPlan) error {
		printForgetPlan(out, p, dir)
		if p.empty() {
			return nil
		}
		return saveShown(dir, p)
	}
	notShown := func(p *forgetPlan) int {
		if err := show(p); err != nil {
			return fail(err)
		}
		return fail(errors.New("nothing was removed: no preview from the last hour shows all of this. Read the list above, then run the same command again"))
	}
	if !*yes {
		p, err := preview()
		if err == nil {
			err = show(p)
		}
		if err != nil {
			return fail(err)
		}
		if !p.empty() {
			fmt.Fprintln(out, "Nothing was removed. To remove it, run the same command with --yes added.")
		}
		sayNotGone(out, p)
		return 0
	}

	// Everything that can fail is checked while the daemon still records.
	if err := forgetPrecheck(dir); err != nil {
		return fail(err)
	}
	if running {
		p, err := preview()
		if err != nil {
			return fail(err)
		}
		if p.empty() {
			printForgetPlan(out, p, dir)
			sayNotGone(out, p)
			return 0
		}
		if !wasShown(dir, p) {
			return notShown(p)
		}
		if err := stopDaemon(sock, info); err != nil {
			return fail(err)
		}
		// Not started from here: this terminal lacks the settings Claude Code gives it,
		// such as the directories to leave out.
		defer fmt.Fprintln(out, "The memory daemon was stopped; the next Claude Code session you start runs it again, with your settings.")
	}
	release, err := lockWait(dir)
	if err != nil {
		return fail(err)
	}
	defer release()
	db, err := openMemdDB(dir)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	p, err := planForget(db, dir, spec)
	if err != nil {
		return fail(err)
	}
	if p.empty() {
		printForgetPlan(out, p, dir)
		sayNotGone(out, p)
		return 0
	}
	if !wasShown(dir, p) {
		return notShown(p)
	}
	printForgetPlan(out, p, dir)
	swapErr := applyForget(db, dir, p)
	if swapErr != nil && !errors.Is(swapErr, errSwapNotSynced) {
		return fail(fmt.Errorf("the database is unchanged (saved backups may already be without the text): %w", swapErr))
	}
	db.Close()
	os.Remove(filepath.Join(dir, forgetShownName))
	if err := scrubForgottenFiles(dir, p); err != nil {
		return fail(fmt.Errorf("the database is clean, but a file could not be: %w", err))
	}
	switch {
	case len(p.Kept) > 0:
		fmt.Fprintln(out, "Removed what it could. The database was rewritten without those rows; its bytes were not searched, since the text stays in it.")
	case len(p.Left) > 0:
		fmt.Fprintln(out, "Removed what it could. The database was rewritten without those rows and checked.")
	default:
		fmt.Fprintln(out, "Removed. The database was rewritten without it and checked before it replaced the old file.")
	}
	fmt.Fprintln(out, "Not covered: copies of backups you made elsewhere, Claude Code's own transcripts, anything already sent to the model, and freed disk blocks.")
	warnBadBackups(out, p)
	sayNotGone(out, p)
	if swapErr != nil {
		return fail(swapErr)
	}
	return 0
}

// sayNotGone is the last line of a run that leaves the --match text somewhere.
func sayNotGone(out io.Writer, p *forgetPlan) {
	if where := append(slices.Clone(p.Kept), p.Left...); len(where) > 0 {
		fmt.Fprintf(out, "The text is NOT gone: it is still in %s. Columns say where something was recorded (--session or --project removes those); delete files yourself.\n", strings.Join(where, ", "))
	}
}

func warnBadBackups(out io.Writer, p *forgetPlan) {
	for _, f := range p.BadBackups {
		fmt.Fprintf(out, "WARNING: %s could not be read, so it was left as it is and may still hold the text. Delete it if you do not need it.\n", f)
	}
}

func localForgetPlan(dir string, spec forgetSpec) (*forgetPlan, error) {
	db, err := openMemdDB(dir)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return planForget(db, dir, spec)
}

func fetchForgetPlan(sock string, spec forgetSpec) (*forgetPlan, error) {
	q := url.Values{"session": {spec.Session}, "project": {spec.Project}, "match": {spec.Match}}
	status, body, err := memRequest(http.MethodPost, sock, "/forget/plan?"+q.Encode(), forgetPlanLimit)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%s (if the daemon is older, run with it stopped)", strings.TrimSpace(string(body)))
	}
	var p forgetPlan
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// registerForget adds the read-only preview to the daemon's socket. Removing is done by the
// command itself with the daemon stopped.
func registerForget(mux *http.ServeMux, db *sql.DB, dir string) {
	mux.HandleFunc("POST /forget/plan", func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(forgetPlanLimit)); err != nil {
			log.Printf("memory forget: extend the write deadline: %v", err)
		}
		if err := memdForgetStep("plan"); err != nil {
			writeText(w, http.StatusInternalServerError, err.Error())
			return
		}
		q := r.URL.Query()
		p, err := planForget(db, dir, forgetSpec{Session: q.Get("session"), Project: q.Get("project"), Match: q.Get("match")})
		if err != nil {
			writeText(w, http.StatusBadRequest, err.Error())
			return
		}
		b, err := json.Marshal(p)
		if err != nil {
			log.Printf("memory forget: %v", err)
			writeText(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	})
}

// forgetTime estimates how long memory stays stopped, from the rates measured on synthetic
// data (see docs/memory/privacy.md). Rebuilding the search indexes is most of it.
func forgetTime(p *forgetPlan) string {
	d := time.Duration(p.Observations)*secondsPerNote + time.Duration(p.DBBytes>>20)*secondsPerMB
	if d < time.Minute {
		return "under a minute"
	}
	return fmt.Sprintf("about %d minutes", int((d+time.Minute-1)/time.Minute))
}

func printForgetPlan(out io.Writer, p *forgetPlan, dir string) {
	if p.empty() {
		switch {
		case p.Already:
			fmt.Fprintln(out, "That session was already forgotten.")
		case len(p.Kept)+len(p.Left) > 0:
			fmt.Fprintln(out, "There is nothing this command can remove.")
		default:
			fmt.Fprintln(out, "Nothing recorded matches.")
		}
		printForgetNotes(out, p)
		warnBadBackups(out, p)
		return
	}
	fmt.Fprintf(out, "In %s this removes, for good:\n", dir)
	names := make([]string, 0, len(p.Counts))
	for t := range p.Counts {
		names = append(names, t)
	}
	sort.Strings(names)
	for _, t := range names {
		fmt.Fprintf(out, "  %6d rows from %s\n", p.Counts[t], t)
	}
	if len(p.Files) > 0 {
		fmt.Fprintf(out, "  %6d file(s) in the state directory\n", len(p.Files))
	}
	if len(p.Backups) > 0 {
		fmt.Fprintf(out, "  %6d rows from %d saved backup(s), which are rewritten\n", p.BackupRows, len(p.Backups))
	}
	for _, f := range p.Logs {
		fmt.Fprintf(out, "  the lines holding it in %s\n", f)
	}
	if len(p.Partial) > 0 {
		fmt.Fprintf(out, "  %6d half-written backup(s)\n", len(p.Partial))
	}
	if len(p.Sessions) > 0 {
		fmt.Fprintf(out, "%d whole session(s), never read in again: %s\n", len(p.Sessions), strings.Join(p.Sessions[:min(len(p.Sessions), 5)], ", "))
	}
	printForgetNotes(out, p)
	for _, s := range p.Samples {
		fmt.Fprintln(out, "  "+capText(s, 120))
	}
	need := forgetNeeds(dir, p.DBBytes)
	free := "unknown"
	if n, ok := memdFreeBytes(dir); ok {
		free = fmt.Sprintf("%d MB", n>>20)
	}
	fmt.Fprintf(out, "Removing it needs about %d MB free (%s free now) and keeps memory stopped %s.\n", need>>20, free, forgetTime(p))
	warnBadBackups(out, p)
}

func printForgetNotes(out io.Writer, p *forgetPlan) {
	if p.Project != "" {
		fmt.Fprintf(out, "Project: %s", p.Project)
		if older := slices.DeleteFunc(slices.Clone(p.Keys), func(k string) bool { return k == p.Project }); len(older) > 0 {
			fmt.Fprintf(out, " (also recorded as %s)", strings.Join(older, ", "))
		}
		fmt.Fprintln(out)
		if len(p.Skipped) > 0 {
			fmt.Fprintf(out, "Left alone, as they may be other projects: %s\n", strings.Join(p.Skipped, ", "))
		}
	}
}
