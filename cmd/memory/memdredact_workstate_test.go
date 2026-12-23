package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// work_state_write masks an entry as key and value together, and masks key and list names.
// Values are split so scanners pass this file.
func TestMemdWorkStateMasksPairsKeysAndLists(t *testing.T) {
	db, _ := openTestMemd(t)
	pass := "plainwords" + "99x"
	token := "glpat-" + "x7Kq2mVb9TzR4nWc8LpA"
	write := func(list string, fields map[string]any) {
		t.Helper()
		out, err := memWorkStateWrite(db, map[string]any{"list": list, "fields": fields, "cwd": "/work/demo"})
		if err != nil || strings.HasPrefix(out, "Error") {
			t.Fatalf("write: %q %v", out, err)
		}
		if strings.Contains(out, pass) || strings.Contains(out, token) || strings.Contains(out, "73015592") {
			t.Errorf("reply echoes a secret: %q", out)
		}
	}
	write("facts", map[string]any{"password": pass, "DB_PASSWORD": "correct horse battery " + pass, "api_key": pass, "pin_secret": float64(73015592)})
	write("notes "+token, map[string]any{"key " + token: "x", "PASSWORD=" + pass: "y"})

	ordinary := map[string]any{
		"task":                  "rotate the signing key",
		"status":                "todo",
		"work_product":          "https://github.com/jj-scoll/broodhall/pull/91",
		"commit":                "30471faefa796cec688144b5d754565980bc1113",
		"auth: follow-ups":      "move the login page to the new session store",
		"input_tokens":          float64(1994),
		"secret_scanning_done":  true,
		"owner of the api keys": "the platform team reviews them monthly",
	}
	write("release checklist: v2", ordinary)

	rows, err := db.Query(`SELECT list_name, fields FROM work_state ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all []string
	var lastList, lastFields string
	for rows.Next() {
		if err := rows.Scan(&lastList, &lastFields); err != nil {
			t.Fatal(err)
		}
		all = append(all, lastList, lastFields)
	}
	stored := strings.Join(all, "\n")
	for name, secret := range map[string]string{"password value": pass, "token in a name": token, "numeric secret": "73015592"} {
		if strings.Contains(stored, secret) {
			t.Errorf("%s stored in clear:\n%s", name, stored)
		}
	}
	if strings.Contains(stored, "correct horse") {
		t.Errorf("passphrase stored in clear:\n%s", stored)
	}
	if lastList != "release checklist: v2" {
		t.Errorf("list = %q", lastList)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(lastFields), &got); err != nil {
		t.Fatal(err)
	}
	for k, v := range ordinary {
		if got[k] != v {
			t.Errorf("%q = %#v, want %#v", k, got[k], v)
		}
	}

	// A masked list name and key still match on read and delete.
	out, err := memWorkStateRead(db, map[string]any{"list": "notes " + token, "cwd": "/work/demo"})
	if err != nil || !strings.Contains(out, "notes [") {
		t.Errorf("read by the written list name: %q %v", out, err)
	}
	write("notes "+token, map[string]any{"key " + token: nil, "PASSWORD=" + pass: nil})
	out, err = memWorkStateRead(db, map[string]any{"list": "notes " + token, "cwd": "/work/demo"})
	if err != nil || strings.Contains(out, "key [") {
		t.Errorf("deleted keys still shown: %q %v", out, err)
	}
}

// Rows stored before names were masked can still be read and closed by the name they were
// written under.
func TestMemdWorkStateOldNamesStayReachable(t *testing.T) {
	db, _ := openTestMemd(t)
	cwd := "/work/demo"
	old := "deploy token=" + "Kx9aaQ4Zw" + "7tRmP2vLd"
	for _, list := range []string{"api:v2", "key=prod", old} {
		if err := workStateAppend(db, projectKey(cwd), list, map[string]any{"task": "ship", "status": "todo"}); err != nil {
			t.Fatal(err)
		}
		out, err := memWorkStateRead(db, map[string]any{"list": list, "cwd": cwd})
		if err != nil || !strings.Contains(out, "ship") {
			t.Errorf("read %q: %q %v", list, out, err)
		}
		if _, err := memWorkStateWrite(db, map[string]any{"list": list, "cwd": cwd, "fields": map[string]any{"status": "done"}}); err != nil {
			t.Fatal(err)
		}
		lists, err := workStateFold(db, projectKey(cwd))
		if err != nil || len(lists) != 0 {
			t.Errorf("%q still open: %v %v", list, lists, err)
		}
	}
}
