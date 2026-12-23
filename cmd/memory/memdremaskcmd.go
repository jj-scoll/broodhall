package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// remaskPlanLimit is how long a preview may take: it masks the whole database.
const remaskPlanLimit = time.Hour

func memRemaskCmd(args []string) int { return memRemaskTo(args, os.Stdout, os.Stderr) }

func memRemaskTo(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("remask", flag.ContinueOnError)
	fs.SetOutput(errOut)
	yes := fs.Bool("yes", false, "rewrite; without it only show how many rows would change")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(errOut, "memory remask:", err)
		return 1
	}
	if fs.NArg() > 0 {
		return fail(fmt.Errorf("unexpected %q", fs.Arg(0)))
	}
	ctx := context.Background()
	dir, sock := memdDir(), memdSockPath()
	if _, err := os.Stat(filepath.Join(dir, "memory.duckdb")); err != nil {
		return fail(fmt.Errorf("no database in %s: %w", dir, err))
	}
	info, running := runningDaemon(sock)
	// Never stop a daemon that does not say it serves this state dir.
	if running && !sameDir(info.Dir, dir) {
		return fail(fmt.Errorf("the daemon on %s (pid %d, version %s) does not serve %s as far as it says; stop it yourself first", sock, info.PID, info.Version, dir))
	}

	if !*yes {
		var p *remaskPlan
		var err error
		if running {
			p, err = fetchRemaskPlan(sock)
		} else {
			p, err = localRemaskPlan(ctx, dir)
		}
		if err != nil {
			return fail(err)
		}
		printRemaskPreview(out, p, dir)
		return 0
	}

	// Everything that can fail is checked while the daemon still records.
	size, err := rewritePrecheck(dir)
	if err == nil {
		err = remaskFreeFor(dir, size)
	}
	if err == nil {
		err = linkable(dir)
	}
	if err != nil {
		return fail(err)
	}
	if running {
		// A daemon too old to answer is stopped all the same.
		if p, err := fetchRemaskPlan(sock); err == nil && p.empty() {
			printRemaskPreview(out, p, dir)
			return 0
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
	removeSelfLinks(dir)
	db, err := openMemdDB(dir)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	p, kept, err := applyRemask(ctx, db, dir)
	if err != nil && kept == "" {
		return fail(fmt.Errorf("the database is unchanged: %w", err))
	}
	if p.empty() {
		printRemaskPreview(out, p, dir)
		return 0
	}
	fmt.Fprintf(out, "Masked again, in %s:\n", dir)
	printRemaskCounts(out, p)
	printRemaskLeft(out, p)
	fmt.Fprintf(out, "The old database is kept as %s\n", kept)
	backups := shellQuote(filepath.Join(dir, backupDirName))
	fmt.Fprintf(out, "It still holds the old text, and so do the %s backups and the copies of earlier runs beside it. Once memory works as you expect, delete them:\n  rm %s/%s*.duckdb %s/%s*%s\n",
		backupPrefix+"*", backups, remaskBackupPrefix, backups, backupPrefix, backupSuffix)
	fmt.Fprintln(out, "Masking finds known shapes of secrets, not every secret, and a second run may still change a few rows.")
	if err != nil {
		return fail(fmt.Errorf("the new database is in place, but the disk did not confirm it: %w", err))
	}
	return 0
}

// linkable finds out whether the old database can be kept as a second name, before the
// daemon is stopped for it.
func linkable(dir string) error {
	live := filepath.Join(dir, "memory.duckdb")
	fi, err := os.Lstat(live)
	if err != nil {
		return err
	}
	// The swap would replace the link, and leave the old text where it points.
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; put the database itself there first", live)
	}
	backups := filepath.Join(dir, backupDirName)
	if err := os.MkdirAll(backups, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".link-*")
	if err != nil {
		return err
	}
	f.Close()
	defer os.Remove(f.Name())
	to := filepath.Join(backups, filepath.Base(f.Name()))
	if err := os.Link(f.Name(), to); err != nil {
		return fmt.Errorf("the old database cannot be kept: %s does not take a hard link: %w", backups, err)
	}
	return os.Remove(to)
}

func printRemaskCounts(out io.Writer, p *remaskPlan) {
	names := make([]string, 0, len(p.Counts))
	for t := range p.Counts {
		names = append(names, t)
	}
	sort.Strings(names)
	for _, t := range names {
		fmt.Fprintf(out, "  %6d rows of %s\n", p.Counts[t], t)
	}
}

// printRemaskLeft says what stays unmasked or out of step.
func printRemaskLeft(out io.Writer, p *remaskPlan) {
	if p.Kept > 0 {
		fmt.Fprintf(out, "%d value(s) not masked in full, as that would have broken their JSON; they may still hold a secret.\n", p.Kept)
	}
	if p.Unkeyed > 0 {
		fmt.Fprintf(out, "%d compaction(s) keep their old key, so one that is captured again could be stored twice.\n", p.Unkeyed)
	}
}

func printRemaskPreview(out io.Writer, p *remaskPlan, dir string) {
	if p.empty() {
		fmt.Fprintln(out, "Masking again would change nothing.")
		printRemaskLeft(out, p)
		return
	}
	fmt.Fprintf(out, "In %s masking again would change:\n", dir)
	printRemaskCounts(out, p)
	printRemaskLeft(out, p)
	free := "unknown"
	if n, ok := memdFreeBytes(dir); ok {
		free = fmt.Sprintf("%d MB", n>>20)
	}
	fmt.Fprintf(out, "Doing it needs about %d MB free (%s free now) and keeps memory stopped while the database is rewritten.\n", remaskNeeds(p.DBBytes)>>20, free)
	fmt.Fprintf(out, "The old database is kept in %s, with the old text, until you delete it.\n", filepath.Join(dir, backupDirName))
	fmt.Fprintln(out, "Nothing was changed. To do it, run the same command with --yes added.")
}

func localRemaskPlan(ctx context.Context, dir string) (*remaskPlan, error) {
	release, err := lockMaintenance(dir, syscall.LOCK_EX)
	if err != nil {
		return nil, err
	}
	defer release()
	db, err := openMemdDB(dir)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return planRemask(ctx, db, dir)
}

func fetchRemaskPlan(sock string) (*remaskPlan, error) {
	status, body, err := memRequest(http.MethodPost, sock, "/remask/plan", remaskPlanLimit)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errors.New(strings.TrimSpace(string(body)) + " (if the daemon is older, run with it stopped)")
	}
	var p remaskPlan
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// registerRemask adds the read-only preview to the daemon's socket. Rewriting is done by the
// command itself with the daemon stopped.
func registerRemask(mux *http.ServeMux, db *sql.DB, dir string) {
	mux.HandleFunc("POST /remask/plan", func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(remaskPlanLimit)); err != nil {
			log.Printf("memory remask: extend the write deadline: %v", err)
		}
		p, err := planRemask(r.Context(), db, dir)
		if err != nil {
			log.Printf("memory remask: %v", err)
			writeText(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(p)
	})
}
