package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type memdCorpusCase struct {
	In      string
	Secrets []string
	Rules   []string
}

// memdCorpus is the corpus that pins guardrails' gitleaks rules (cmd/guardrails/secretrules):
// texts and the secrets the gitleaks library found in them, base64 in the file.
func memdCorpus(t *testing.T) []memdCorpusCase {
	t.Helper()
	gz, err := os.ReadFile("../guardrails/secretrules/testdata/parity.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []struct {
			In   []byte `json:"in"`
			Want []struct {
				Rule   string `json:"rule"`
				Secret []byte `json:"secret"`
			} `json:"want"`
		} `json:"cases"`
	}
	if err := json.NewDecoder(zr).Decode(&f); err != nil {
		t.Fatal(err)
	}
	var out []memdCorpusCase
	for _, c := range f.Cases {
		x := memdCorpusCase{In: string(c.In)}
		for _, w := range c.Want {
			x.Secrets = append(x.Secrets, string(w.Secret))
			x.Rules = append(x.Rules, w.Rule)
		}
		out = append(out, x)
	}
	return out
}

// Memory's masker must find everything guardrails' rules find, so the two cannot drift apart,
// and a second pass (before the model call) must change nothing more.
func TestMemdRedactGuardrailsCorpus(t *testing.T) {
	findings, missed, unstable := 0, map[string]int{}, 0
	for i, c := range memdCorpus(t) {
		got := memdRedact(c.In)
		for j, s := range c.Secrets {
			findings++
			if strings.Contains(got, s) {
				missed[c.Rules[j]]++
			}
		}
		if again := memdRedact(got); again != got {
			if unstable++; unstable <= 3 {
				t.Errorf("case %d not idempotent:\n1: %.200q\n2: %.200q", i, got, again)
			}
		}
	}
	if findings < 1000 {
		t.Fatalf("corpus has %d findings; regenerate with tools/gitleaksrules/regen.sh", findings)
	}
	n := 0
	for _, m := range missed {
		n += m
	}
	if n > 0 {
		t.Errorf("memory's masker misses %d of %d findings, rules: %v", n, findings, missed)
	}
	if unstable > 0 {
		t.Errorf("%d cases change on a second pass", unstable)
	}
}

// The kinds the audit found stored in clear. Values are split so scanners pass this file.
func TestMemdRedactAuditKinds(t *testing.T) {
	urlPass := "s3cretPassw0rd" + "X7q"
	gitlab := "glpat-" + "x7Kq2mVb9TzR4nWc8LpA"
	for name, tc := range map[string]struct{ in, secret string }{
		"url password": {"psql postgres://app:" + urlPass + "@db.internal:5432/app", urlPass},
		"gitlab":       {"remote: use " + gitlab + " to push", gitlab},
		"stripe":       {"charge with " + "sk_live_" + "51H8xQ2KfJz7mNp3RtVw9YcBd", "sk_live_" + "51H8xQ2KfJz7mNp3RtVw9YcBd"},
		"curl -u":      {"curl -u admin:" + urlPass + " https://ci.example.com/api", urlPass},
	} {
		if got := memdRedact(tc.in); strings.Contains(got, tc.secret) {
			t.Errorf("%s survived: %q", name, got)
		}
	}
}

// Ordinary text that capture must keep exactly as written.
func TestMemdRedactKeepsOrdinaryText(t *testing.T) {
	png := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR synthetic pixel data 0123456789"), 400))
	for name, s := range map[string]string{
		"git log":        "30471faefa796cec688144b5d754565980bc1113 release v1.12.10\ncommit 74ceccd0a1b2c3d4e5f60718293a4b5c6d7e8f90",
		"uuid":           `{"session_id":"3f2b9c1e-8a41-4a7d-9e2b-1c4d5e6f7a8b","request":"req_011CSTgqbn1xYvZ9"}`,
		"base64 image":   `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + png + `"}}`,
		"data uri":       "![x](data:image/png;base64," + png + ")",
		"paths":          "/home/dev/src/app/internal/auth/token_store.go\ncmd/server/secrets_test.go\ncmd/server/main.go:12: undefined: handler",
		"plain url":      "https://github.com/jj-scoll/broodhall/pull/91 and git@github.com:jj-scoll/broodhall.git",
		"url with port":  "http://localhost:8080/api/v1/users?page=2 ssh://git@host:22/repo",
		"url with user":  "https://deploy@example.com/path",
		"module version": "github.com/smacker/go-tree-sitter v0.0.0-20240827094217-dd81d9e9be82 h1:6C8qej6f1bStuePVkLSFxoU22XBS165D3klxlzRg8F4=",
		"docker digest":  "alpine@sha256:4bcff63911fcb4448bd4fdacec207030997caf25e9bea4045fa6c8c44de311d1",
		"prose":          "The token is refreshed by the auth middleware; see the key rotation runbook.",
		"code":           "func (s *Store) Get(key string) (string, bool) { v, ok := s.m[key]; return v, ok }",
	} {
		got := memdRedact(s)
		if got != s {
			t.Errorf("%s changed:\n%.200q\n%.200q", name, s, got)
		}
	}
}
