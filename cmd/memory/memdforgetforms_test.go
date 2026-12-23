package main

// However a text is stored, forget must find it, and what it leaves it must say.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

const hardText = "Kx7&<Qz9>\"\\é😀\n\t\x01\u2028\u2029end"

// asciiJSON is a JSON string with everything outside plain ASCII as \uXXXX.
func asciiJSON(s, hex string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r >= 0x20 && r < 0x7f && r != '&' && r != '<' && r != '>':
			b.WriteRune(r)
		default:
			for _, u := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&b, `\u`+hex, u)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// storedForms are the ways hardText can sit in a column.
func storedForms() map[string]string {
	html, _ := json.Marshal(hardText)
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	enc.Encode(hardText)
	twice, _ := json.Marshal(`{"a":` + string(html) + `}`)
	thrice, _ := json.Marshal(string(twice))
	return map[string]string{
		"raw":    "say " + hardText + " now",
		"html":   `{"a":` + string(html) + `}`,
		"plain":  `{"a":` + strings.TrimSpace(plain.String()) + `}`,
		"lower":  `[` + asciiJSON(hardText, "%04x") + `]`,
		"upper":  `[` + asciiJSON(hardText, "%04X") + `]`,
		"twice":  `{"b":` + string(twice) + `}`,
		"thrice": `{"c":` + string(thrice) + `}`,
	}
}

func TestMemdForgetFindsTextHoweverItIsStored(t *testing.T) {
	dir := seedForget(t)
	db, err := openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range storedForms() {
		mustExec(t, db, `INSERT INTO prompts (session_id, prompt_number, text, created_at) VALUES ('form', 1, ?, ?)`, v, memdTS(time.Now().Add(time.Duration(len(v))*time.Millisecond)))
		mustExec(t, db, `INSERT INTO tool_uses (session_id, tool_use_id, tool_name, input, output) VALUES ('form', ?, 'Read', ?, 'ok')`, "in-"+name, v)
		mustExec(t, db, `INSERT INTO tool_uses (session_id, tool_use_id, tool_name, input, output) VALUES ('form', ?, 'Read', '{}', ?)`, "out-"+name, v)
		mustExec(t, db, `INSERT INTO observations (session_id, project, title, facts, source) VALUES ('form', 'p', ?, ?, 'live')`, "f-"+name, v)
		mustExec(t, db, `INSERT INTO observations (session_id, project, title, concepts, source) VALUES ('form', 'p', ?, ?, 'live')`, "c-"+name, v)
		mustExec(t, db, `INSERT INTO work_state (project, list_name, fields) VALUES ('p', 'form', ?)`, v)
		mustExec(t, db, `INSERT INTO work_state (project, list_name, fields) VALUES ('__user__', 'form', ?)`, v)
	}
	mustExec(t, db, `INSERT INTO work_state (project, list_name, fields) VALUES ('p', 'form', '{"a":"Kx7\u0026 other"}')`)
	if _, err := writeBackup(db, dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	db.Close()

	if code, out := runForget(t, "--match", hardText, "--yes"); code != 0 {
		t.Fatalf("forget:\n%s", out)
	}
	want := map[string]int{
		`SELECT count(*) FROM prompts WHERE session_id = 'form'`:      0,
		`SELECT count(*) FROM tool_uses WHERE session_id = 'form'`:    0,
		`SELECT count(*) FROM observations WHERE session_id = 'form'`: 0,
		`SELECT count(*) FROM work_state WHERE list_name = 'form'`:    1,
	}
	wantCounts(t, dir, want)

	db, err = openMemdDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restoreBackups(db, listBackups(dir)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	wantCounts(t, dir, want)
}

func TestMemdForgetByteCheckReadsEscapes(t *testing.T) {
	dir := seedForget(t)
	atStep(t, "bytes", func() {
		f, err := os.OpenFile(filepath.Join(dir, forgetTmpName, "new", "memory.duckdb"), os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		f.WriteString(storedForms()["upper"])
	})
	editDB(t, dir, `INSERT INTO work_state (project, list_name, fields) VALUES ('p', 'x', '`+strings.ReplaceAll(storedForms()["html"], "'", "''")+`')`)
	if code, out := runForget(t, "--match", hardText, "--yes"); code == 0 {
		t.Errorf("succeeded:\n%s", out)
	}
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

func wantLeft(t *testing.T, out, where string) {
	t.Helper()
	if l := lastLine(out); !strings.HasPrefix(l, "The text is NOT gone:") || !strings.Contains(l, where) {
		t.Errorf("last line does not say it is still in %s:\n%s", where, out)
	}
	if strings.Contains(out, "Nothing recorded matches") || strings.Contains(out, "without it and checked") {
		t.Errorf("claims the text is not there:\n%s", out)
	}
}

func TestMemdForgetSaysWhenTheTextIsNotGone(t *testing.T) {
	t.Run("metadata only", func(t *testing.T) {
		dir := seedForget(t)
		editDB(t, dir, `UPDATE sessions SET git_branch = 'trunkish' WHERE session_id = 's-keep'`)
		_, out := runForget(t, "--match", "trunkish")
		wantLeft(t, strings.ReplaceAll(out, "Nothing was removed.", ""), "sessions.git_branch")
		_, out = runForget(t, "--match", "trunkish", "--yes")
		wantLeft(t, out, "sessions.git_branch")
	})
	t.Run("metadata and content", func(t *testing.T) {
		dir := seedForget(t)
		editDB(t, dir, `UPDATE sessions SET git_branch = '`+secretWord+`' WHERE session_id = 's-keep'`)
		code, out := runForget(t, "--match", secretWord, "--yes")
		if code != 0 || strings.Contains(out, "\nRemoved. ") {
			t.Errorf("forget %d:\n%s", code, out)
		}
		wantLeft(t, out, "sessions.git_branch")
	})
	t.Run("only a backup's metadata", func(t *testing.T) {
		dir := seedForget(t)
		editDB(t, dir, `UPDATE sessions SET git_branch = 'trunkish' WHERE session_id = 's-keep'`)
		db, err := openMemdDB(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writeBackup(db, dir, time.Now()); err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `UPDATE sessions SET git_branch = 'main'`)
		db.Close()
		_, out := runForget(t, "--match", "trunkish", "--yes")
		wantLeft(t, out, "backup")
	})
	t.Run("a saved file copy", func(t *testing.T) {
		dir := seedForget(t)
		f := filepath.Join(dir, "deliverables", "p", "report.md")
		os.MkdirAll(filepath.Dir(f), 0o700)
		os.WriteFile(f, []byte("see "+secretWord), 0o600)
		_, out := runForget(t, "--match", secretWord, "--yes")
		wantLeft(t, out, f)
		if _, err := os.Stat(f); err != nil {
			t.Errorf("the copy was removed: %v", err)
		}
	})
}

// --yes removes what a recent preview of this database showed.
func TestMemdForgetPreviewGoesStale(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, dir string){
		"after an hour": func(t *testing.T, dir string) {
			old := time.Now().Add(-2 * time.Hour)
			if err := os.Chtimes(filepath.Join(dir, forgetShownName), old, old); err != nil {
				t.Fatal(err)
			}
		},
		"a row with the same id holds other text": func(t *testing.T, dir string) {
			editDB(t, dir, `UPDATE observations SET narrative = 'another `+secretWord+`' WHERE title = 'mixed'`)
		},
		"the database was replaced": func(t *testing.T, dir string) {
			db := filepath.Join(dir, "memory.duckdb")
			b, err := os.ReadFile(db)
			if err != nil {
				t.Fatal(err)
			}
			if err := writeFileAtomic(db, b); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := seedForget(t)
			memForgetTo([]string{"--match", secretWord}, io.Discard, io.Discard)
			change(t, dir)
			var out bytes.Buffer
			if code := memForgetTo([]string{"--match", secretWord, "--yes"}, &out, &out); code == 0 {
				t.Errorf("removed on a stale preview:\n%s", out.String())
			}
		})
	}
}

func TestMemdForgetNamesTheLog(t *testing.T) {
	dir := seedForget(t)
	log := filepath.Join(dir, "memory.log")
	os.WriteFile(log, []byte("fine\nfailed on logonlyword\n"), 0o600)
	_, out := runForget(t, "--match", "logonlyword")
	if !strings.Contains(out, "memory.log") {
		t.Errorf("preview does not name memory.log:\n%s", out)
	}
	if code, out := runForget(t, "--match", "logonlyword", "--yes"); code != 0 {
		t.Fatalf("forget:\n%s", out)
	}
	if b, _ := os.ReadFile(log); string(b) != "fine\n" {
		t.Errorf("log = %q", b)
	}
}

func TestMemdForgetSaysASessionIsAlreadyForgotten(t *testing.T) {
	seedForget(t)
	if code, out := runForget(t, "--session", "s-secret", "--yes"); code != 0 {
		t.Fatalf("forget:\n%s", out)
	}
	code, out := runForget(t, "--session", "s-secret")
	if code != 0 || !strings.Contains(out, "already forgotten") || strings.Contains(out, "this removes") {
		t.Errorf("forget %d:\n%s", code, out)
	}
}
