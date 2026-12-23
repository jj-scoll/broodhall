package main

import (
	"database/sql"
	"log"
	"os"
	"syscall"
)

// privateFiles makes the database, its log and every file DuckDB creates from here on
// readable by their owner only. The umask is process-wide on purpose: the log is created
// anew after each checkpoint, and nothing memory writes is meant for other users.
func privateFiles(db string) {
	syscall.Umask(0o077)
	for _, f := range []string{db, db + ".wal"} {
		if err := os.Chmod(f, 0o600); err != nil && !os.IsNotExist(err) {
			log.Printf("memory: %v", err)
		}
	}
}

// lockDownDB stops SQL from reaching other files and URLs, which Quack's read-only check does
// not fully prevent. Extensions are loaded by now, and it cannot be switched back on.
func lockDownDB(db *sql.DB) {
	if _, err := db.Exec("SET enable_external_access=false"); err != nil {
		log.Printf("memory: external access stays on: %v", err)
	}
}
