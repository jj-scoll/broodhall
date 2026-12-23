package main

// TestMemoryThreatModelDoc keeps docs/memory/threat-model.md honest: every threat row names a
// test, every test it names exists, and every OWASP or ATLAS ID it uses is one that
// THREAT_MODEL.md uses too (cmd/guardrails checks that file's IDs against the published lists).

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestMemoryThreatModelDoc(t *testing.T) {
	page := readDoc(t, "../../docs/memory/threat-model.md")
	guardrailsModel := readDoc(t, "../../THREAT_MODEL.md")

	tests := map[string]bool{}
	files, _ := filepath.Glob("*_test.go")
	reFunc := regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)`)
	for _, f := range files {
		for _, m := range reFunc.FindAllStringSubmatch(readDoc(t, f), -1) {
			tests[m[1]] = true
		}
	}

	reRow := regexp.MustCompile(`^\| (M\d\d)\*? \|`)
	reGoTest := regexp.MustCompile("`(Test\\w+)(?:/\\w+)?`")
	reScript := regexp.MustCompile("`([\\w./-]+_test\\.sh)`")
	rows := 0
	for _, line := range strings.Split(page, "\n") {
		m := reRow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		rows++
		if !reGoTest.MatchString(line) && !reScript.MatchString(line) {
			t.Errorf("%s: the row names no test", m[1])
		}
	}
	if rows == 0 {
		t.Fatal("no threat rows found in docs/memory/threat-model.md")
	}
	for _, m := range reGoTest.FindAllStringSubmatch(page, -1) {
		if !tests[m[1]] {
			t.Errorf("the page cites %s, which is not a test in cmd/memory", m[1])
		}
	}
	for _, m := range reScript.FindAllStringSubmatch(page, -1) {
		if _, err := os.Stat(filepath.Join("../..", m[1])); err != nil {
			t.Errorf("the page cites %s: %v", m[1], err)
		}
	}
	for _, id := range regexp.MustCompile(`LLM\d\d:2025|AML\.(?:T|M|CS)\d{4}(?:\.\d{3})?`).FindAllString(page, -1) {
		if !strings.Contains(guardrailsModel, id) {
			t.Errorf("%s is not used in THREAT_MODEL.md, so nothing checks that it is real", id)
		}
	}
}

func readDoc(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
