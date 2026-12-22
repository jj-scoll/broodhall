package main

// redact --secrets: mask credentials in command output (secret files read through cat, head,
// grep, ...) so Claude can use a file's shape without seeing its values. The masker is
// internal/secretmask, shared with memory; its tags are the --pii keyed hash, so equal values
// keep equal tags.

import (
	"path"
	"regexp"
	"strings"

	"github.com/jj-scoll/broodhall/cmd/guardrails/secretfiles"
	"github.com/jj-scoll/broodhall/internal/secretmask"
)

type (
	secretMatch = secretmask.Match
	secretSpan  = secretmask.Span
)

var (
	secretSpans = secretmask.Spans
	scanSecrets = secretmask.Scan
)

func (x *redactor) maskSecrets(s string) string { return secretmask.New(x.key).Mask(s) }

// secretSourceRE finds the "-N-" of a grep context line (path-12-text); path:N:text and
// path:text need no pattern, the colon ends the path.
var secretSourceRE = regexp.MustCompile(`-[0-9]+-`)

// secretSourceLine reports whether a recursive-search output line (grep -rn, rg, git grep:
// path:line:text, path-line-text for context, rev:path:line:text) comes from a file that
// secretfiles.Named protects by name. The path is read off the front of the line: every
// ":" and "-N-" is tried as its end, and a candidate counts from its last ":" (so "HEAD:.env"
// is .env, and ".env.example:1" is a template, not .env.*).
func secretSourceLine(l string) bool {
	named := func(p string) bool {
		return secretfiles.Named(path.Base(p[strings.LastIndexByte(p, ':')+1:]))
	}
	for i := 0; i < len(l); i++ {
		if l[i] == ':' && named(l[:i]) {
			return true
		}
	}
	for _, m := range secretSourceRE.FindAllStringIndex(l, -1) {
		if named(l[:m[0]]) {
			return true
		}
	}
	return false
}

// maskSecretFileLines is maskSecrets for recursive search output (redact --by-file): only
// the lines that name a protected file are masked, so ordinary hits (password = os.Getenv in
// source) stay readable. Runs of such lines are masked together, so a block is seen whole.
func (x *redactor) maskSecretFileLines(s string) string {
	lines := strings.Split(s, "\n")
	for i := 0; i < len(lines); {
		if !secretSourceLine(lines[i]) {
			i++
			continue
		}
		j := i + 1
		for j < len(lines) && secretSourceLine(lines[j]) {
			j++
		}
		copy(lines[i:j], strings.Split(x.maskSecrets(strings.Join(lines[i:j], "\n")), "\n"))
		i = j
	}
	return strings.Join(lines, "\n")
}
