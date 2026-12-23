package main

import (
	"database/sql"
	"fmt"
)

// Tables of the lifecycle features. Additive only: an older version opens this database and
// ignores them.
const memdLifecycleSchema = `
CREATE TABLE IF NOT EXISTS daemon_probe (id INTEGER PRIMARY KEY, written_at TIMESTAMP NOT NULL);
-- What "memory forget" removed, so that it is not read in again. Ids only, never text.
CREATE TABLE IF NOT EXISTS forgotten_sessions (session_id VARCHAR PRIMARY KEY, forgotten_at TIMESTAMP NOT NULL DEFAULT current_timestamp);
CREATE TABLE IF NOT EXISTS forgotten_rows (kind VARCHAR NOT NULL, key VARCHAR NOT NULL, PRIMARY KEY (kind, key));
-- Where a work_state row was written from. Nullable: rows written by older versions have none.
ALTER TABLE work_state ADD COLUMN IF NOT EXISTS session_id VARCHAR;
ALTER TABLE work_state ADD COLUMN IF NOT EXISTS tool_use_id VARCHAR;
ALTER TABLE work_state ADD COLUMN IF NOT EXISTS origin_project VARCHAR;
`

func memdMigrateLifecycle(db *sql.DB) error {
	if _, err := db.Exec(memdLifecycleSchema); err != nil {
		return fmt.Errorf("memory lifecycle schema: %w", err)
	}
	return nil
}
