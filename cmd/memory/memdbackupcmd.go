package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

type backupReply struct {
	Path  string         `json:"path,omitempty"`
	Added map[string]int `json:"added,omitempty"`
}

func registerBackup(mux *http.ServeMux, db *sql.DB, dir string) {
	reply := func(w http.ResponseWriter, v backupReply, err error) {
		if err != nil {
			log.Printf("memory backup: %v", err)
			writeText(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("POST /backup", func(w http.ResponseWriter, r *http.Request) {
		path, err := writeBackup(db, dir, time.Now())
		reply(w, backupReply{Path: path}, err)
	})
	mux.HandleFunc("POST /restore", func(w http.ResponseWriter, r *http.Request) {
		added, err := restoreFrom(db, dir, r.URL.Query().Get("file"))
		reply(w, backupReply{Added: added}, err)
	})
}

// restoreFrom restores file, or every kept backup when file is "".
func restoreFrom(db *sql.DB, dir, file string) (map[string]int, error) {
	files := []string{file}
	if file == "" {
		files = listBackups(dir)
		if len(files) == 0 {
			return nil, fmt.Errorf("no backup in %s", filepath.Join(dir, backupDirName))
		}
	}
	return restoreBackups(db, files)
}

// viaDaemonOrFile runs a backup or restore in the daemon when one serves this state dir, and
// on the database itself, under the maintenance lock, when none runs.
func viaDaemonOrFile(path string, direct func(db *sql.DB, dir string) (backupReply, error)) (backupReply, error) {
	var out backupReply
	dir, sock := memdDir(), memdSockPath()
	if info, running := runningDaemon(sock); running {
		if !sameDir(info.Dir, dir) {
			return out, fmt.Errorf("the daemon on %s (version %s) does not serve %s as far as it says; stop it first", sock, info.Version, dir)
		}
		status, body, err := memRequest(http.MethodPost, sock, path, 10*time.Minute)
		if err != nil {
			return out, err
		}
		if status != http.StatusOK {
			return out, fmt.Errorf("%s", body)
		}
		return out, json.Unmarshal(body, &out)
	}
	release, err := lockMaintenance(dir, syscall.LOCK_EX)
	if err != nil {
		return out, err
	}
	defer release()
	db, err := openMemdDB(dir)
	if err != nil {
		return out, err
	}
	defer db.Close()
	return direct(db, dir)
}

func memBackupCmd(args []string) int { return memBackupTo(args, os.Stdout, os.Stderr) }

func memBackupTo(args []string, out, errOut io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(errOut, "usage: "+cliCmd("backup"))
		return 2
	}
	r, err := viaDaemonOrFile("/backup", func(db *sql.DB, dir string) (backupReply, error) {
		path, err := writeBackup(db, dir, time.Now())
		return backupReply{Path: path}, err
	})
	switch {
	case err != nil:
		fmt.Fprintln(errOut, "memory backup:", err)
		return 1
	case r.Path == "":
		fmt.Fprintln(out, "No notes, summaries or to-dos yet: nothing to back up.")
	default:
		fmt.Fprintln(out, "Backed up notes, summaries, to-dos and saved memories to", r.Path)
		fmt.Fprintf(out, "Prompts, replies and tool calls are not in it; `%s` reads them from Claude Code's transcripts.\n", cliCmd("import"))
		fmt.Fprintf(out, "`%s` rewrites every backup kept here; copies you made elsewhere keep the text.\n", cliCmd("forget"))
	}
	return 0
}

func memRestoreCmd(args []string) int { return memRestoreTo(args, os.Stdout, os.Stderr) }

func memRestoreTo(args []string, out, errOut io.Writer) int {
	if len(args) > 1 {
		fmt.Fprintln(errOut, "usage: "+cliCmd("restore [backup file]"))
		return 2
	}
	file := ""
	if len(args) == 1 {
		abs, err := filepath.Abs(args[0])
		if err != nil {
			fmt.Fprintln(errOut, "memory restore:", err)
			return 1
		}
		file = abs
	}
	r, err := viaDaemonOrFile("/restore?"+url.Values{"file": {file}}.Encode(), func(db *sql.DB, dir string) (backupReply, error) {
		added, err := restoreFrom(db, dir, file)
		return backupReply{Added: added}, err
	})
	if err != nil {
		fmt.Fprintln(errOut, "memory restore: nothing was changed:", err)
		return 1
	}
	if len(r.Added) == 0 {
		fmt.Fprintln(out, "Nothing to add: the database already holds every row of the backup.")
		return 0
	}
	tables := make([]string, 0, len(r.Added))
	for t := range r.Added {
		tables = append(tables, t)
	}
	sort.Strings(tables)
	for _, t := range tables {
		fmt.Fprintf(out, "added %6d rows to %s\n", r.Added[t], t)
	}
	fmt.Fprintf(out, "Restore only adds rows. To read prompts and tool calls back from transcripts, run `%s`.\n", cliCmd("import"))
	return 0
}
