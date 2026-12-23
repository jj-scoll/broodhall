package main

// Failing writes (a full disk, an invalidated database) used to show nowhere but the log.
// withWrite reports them here; the health answers and the session-start notice read it.

import (
	"strings"
	"sync"
	"time"
)

var writeHealth struct {
	mu     sync.Mutex
	since  time.Time // first failure of the current run of failures; zero when healthy
	reason string
}

// noteWrite records a failure that is the storage's, not the statement's.
func noteWrite(err error) {
	if err == nil {
		return
	}
	msg := err.Error()
	for _, s := range []string{"IO Error", "FATAL Error", "No space left", "database has been invalidated", "quota exceeded", "Read-only file system"} {
		if strings.Contains(msg, s) {
			writeHealth.mu.Lock()
			defer writeHealth.mu.Unlock()
			if writeHealth.since.IsZero() {
				writeHealth.since = time.Now()
			}
			writeHealth.reason = capText(memdRedact(msg), 200)
			return
		}
	}
}

func resetWriteHealth() {
	writeHealth.mu.Lock()
	defer writeHealth.mu.Unlock()
	writeHealth.since, writeHealth.reason = time.Time{}, ""
}

// memdWriteProbe writes one row; a var for tests.
var memdWriteProbe = func(a *uiAPI) error {
	memdWriteMu.Lock()
	defer memdWriteMu.Unlock()
	_, err := a.db.Exec(`INSERT INTO daemon_probe (id, written_at) VALUES (1, current_timestamp)
		ON CONFLICT (id) DO UPDATE SET written_at = excluded.written_at`)
	return err
}

// writesFailing reports the current failure. After one, each call tries a small write, so the
// report clears as soon as the disk has room again; a healthy daemon writes nothing extra.
func (a *uiAPI) writesFailing() (since time.Time, reason string) {
	writeHealth.mu.Lock()
	since, reason = writeHealth.since, writeHealth.reason
	writeHealth.mu.Unlock()
	if since.IsZero() {
		return since, ""
	}
	if memdWriteProbe(a) == nil {
		resetWriteHealth()
		return time.Time{}, ""
	}
	return since, reason
}
