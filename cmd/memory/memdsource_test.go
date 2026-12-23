package main

import (
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"
)

// A work_state row records the session, the tool call and the project it was written from,
// also when the row itself is for every project.
func TestMemdWorkStateRowsRecordTheirOrigin(t *testing.T) {
	db, _ := openTestMemd(t)
	sock := filepath.Join(shortSockDir(t), "o.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var args map[string]any
		json.NewDecoder(r.Body).Decode(&args)
		text, err := memWorkStateWrite(db, args)
		if err != nil {
			t.Error(err)
		}
		w.Write([]byte(text))
	})}
	go srv.Serve(ln)
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("CLAUDE_PROJECT_DIR", dir)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-1")
	mcpRun(t, sock, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"work_state_write","_meta":{"claudecode/toolUseId":"toolu_1"},"arguments":{"list":"user-facts","fields":{"k":"v"},"_session_id":"forged","_tool_use_id":"forged"}}}`)
	var session, tool, origin, project string
	err = db.QueryRow(`SELECT session_id, tool_use_id, origin_project, project FROM work_state`).Scan(&session, &tool, &origin, &project)
	if err != nil {
		t.Fatal(err)
	}
	if session != "sess-1" || tool != "toolu_1" || origin != projectKey(dir) || project != wsUserProject {
		t.Errorf("row = session %q tool %q origin %q project %q", session, tool, origin, project)
	}
}
