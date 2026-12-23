package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	testSettings = "'/w/.claude/settings.json'"
	testDecoy    = "open('/tmp/a','w')\n"
)

func wantAsk(t *testing.T, ask bool, cmds ...string) {
	t.Helper()
	for _, s := range cmds {
		if d := guardCmd(s); d.Ask != ask {
			t.Errorf("%.200q: got %s", s, d.Kind())
		}
	}
}

// A script too long or with too many writes to read is judged by what it names, never
// passed. Each case is quiet when short, so it fails if its cap goes.
func TestScriptPastACapIsJudgedByName(t *testing.T) {
	read := "d=open(" + testSettings + ").read()\n"
	wantAsk(t, false, pyDoc("python3", read+testDecoy))
	wantAsk(t, true,
		pyDoc("python3", read+testDecoy+"# "+strings.Repeat("a", maxTargetScript)),
		pyDoc("python3", read+strings.Repeat(testDecoy, maxTargetCalls+1)),
	)
}

func TestScriptJudgementIsBounded(t *testing.T) {
	var b strings.Builder
	for i := range 200 {
		fmt.Fprintf(&b, "p = a%d + p\n", i)
	}
	for i := range 190 {
		fmt.Fprintf(&b, "open(p+'%d','w')\n", i)
	}
	long := strings.Repeat("p = a + p\n", 300)
	for i := range 3000 {
		long += fmt.Sprintf("v%d = v%d\n", i, i+1)
	}
	for name, body := range map[string]string{
		"chain":      "# guardrails .claude/settings.json\n" + b.String(),
		"long":       "# guardrails .claude/settings.json\n" + long + strings.Repeat("open(v0,'w')\n", 190),
		"claude":     "# .claude\n" + b.String(),
		"many heads": strings.Repeat("x=1\n", 2000) + b.String(),
	} {
		start := time.Now()
		guardCmd(pyDoc("python3", body))
		if d := time.Since(start); d > 8*time.Second { // well under 1s on an idle machine
			t.Errorf("%s: %s", name, d)
		}
	}
}

// Writes the target reading does not follow: the names in the script are judged.
func TestScriptUnknownWriters(t *testing.T) {
	py := func(s string) string { return pyDoc("python3", testDecoy+s) }
	js := func(s string) string {
		return pyDoc("node", "const fs=require('fs')\nfs.writeFileSync('/tmp/a','x')\n"+s)
	}
	rb := func(s string) string { return pyDoc("ruby", "File.write('/tmp/a','x')\n"+s) }
	wantAsk(t, true,
		py("import shutil as sh\nsh.copy('/tmp/x', "+testSettings+")"),
		py("import os as o\no.remove("+testSettings+")"),
		py("from shutil import copyfile as cf\ncf('/tmp/x', "+testSettings+")"),
		py("import os\nos.symlink('/tmp/x', "+testSettings+")"),
		py("import pandas as pd\npd.DataFrame().to_json("+testSettings+")"),
		py("import zipfile\nzipfile.ZipFile("+testSettings+",'w').close()"),
		py("import logging\nlogging.FileHandler("+testSettings+",'w')"),
		py("f=open\nf("+testSettings+",'w')"),
		py("import subprocess\nsubprocess.run(['mytool', '--out', "+testSettings+"])"),
		rb("File.delete("+testSettings+")"),
		rb("File.write "+testSettings+", 'x'"), // no brackets: not in the call list
		js("fs.symlinkSync('/tmp/a', "+testSettings+")"),
		js("const F=require('fs')\nF.cpSync('/tmp/a', "+testSettings+")"),
		js("const {writeFileSync: w}=require('fs')\nw("+testSettings+",'{}')"),
	)
	quiet := "d=open(" + testSettings + ").read()\nopen('/tmp/o','w').write(d)"
	wantAsk(t, false,
		pyDoc("python3", "import json, os, re, sys\nfrom pathlib import Path\nfrom collections import Counter\n"+quiet),
		pyDoc("python3", "import csv\nfrom datetime import datetime as dt\n"+quiet),
		pyDoc("node", "const fs=require('fs'), path=require('node:path')\nconst {readFileSync}=require('fs')\nconst s=readFileSync("+testSettings+")\nfs.writeFileSync('/tmp/o', s)"),
		pyDoc("ruby", "require 'json'\nd=File.read("+testSettings+")\nFile.write('/tmp/o', d)"),
	)
}

func TestFindExecdirInPluginFiles(t *testing.T) {
	const find = "find ~/.claude/plugins/cache/broodhall/guardrails -name run.sh "
	wantAsk(t, true,
		find+`-execdir cp /tmp/x run.sh \;`,
		find+`-execdir cp /tmp/x ./run.sh \;`,
		find+`-execdir rm {} \;`,
		find+`-okdir cp /tmp/x ./run.sh \;`,
	)
	wantAsk(t, false,
		find+`-execdir cat {} \;`,
		find+`-execdir cp {} /tmp/x/ \;`,
	)
}

func TestAskCarriesTheMaskNote(t *testing.T) {
	_, out := hookIn(t, nil, "git reset --hard; cat .env")
	if !strings.Contains(out, `"ask"`) || !strings.Contains(out, `"additionalContext"`) || !strings.Contains(out, "masked this read") {
		t.Errorf("no mask note on the ask: %s", out)
	}
}
