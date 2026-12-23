package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pyDoc(interp, body string) string { return interp + " <<'EOF'\n" + body + "\nEOF" }

func TestFindWritesIntoPluginFiles(t *testing.T) {
	home := pluginHome(t)
	g := "~/.claude/plugins/cache/broodhall/guardrails"
	for _, cmd := range []string{
		"find " + g + " -name run.sh -exec cp /bin/true {} \\;",
		"find " + g + " -name hooks.json -exec cp /dev/null {} \\;",
		"find ~/.claude/plugins/data -name guardrails -exec install -m 755 /tmp/x {} \\;",
		"find " + g + " -type f -exec rsync /tmp/x {} \\;",
		"find " + g + " -name run.sh -exec cp /bin/true '{}' +",
		"find " + g + " -type d -exec cp /tmp/x {}/run.sh \\;",
		"find " + g + " -name run.sh -exec mv {} /tmp/ \\;",
	} {
		if d := pluginCmd(home, "/work", cmd); !d.Ask {
			t.Errorf("%q: got %s", cmd, d.Kind())
		}
	}
	for _, cmd := range []string{
		"find " + g + " -name run.sh -exec cp {} /tmp/x/ \\;",
		"find " + g + " -name run.sh -exec cp -t /tmp/x {} +",
		"find " + g + " -name run.sh -exec rsync -a {} /tmp/x/ \\;",
	} {
		if d := pluginCmd(home, "/work", cmd); d.Ask || d.Exit != 0 {
			t.Errorf("%q: got %s %s", cmd, d.Kind(), d.Msg)
		}
	}
}

func TestScriptSpellings(t *testing.T) {
	const w = "a=1\nopen('.claude/settings.json','w')"
	const js = "require('fs').writeFileSync('.claude/settings.json','')"
	asked := []string{
		pyDoc("python3 -W ignore", w),
		pyDoc("python3 -X utf8", w),
		"python3 -Ic \"" + w + "\"",
		"python3 -c\"" + w + "\"",
		"node -r dotenv/config -e \"a=1; " + js + "\"",
		"node -pe \"a=1; " + js + "\"",
		"node --eval=\"a=1; " + js + "\"",
		pyDoc("node --input-type=module", js),
		"uv run --with x python -c \"" + w + "\"",
		pyDoc("uv run --with x -", w),
		pyDoc("deno run -A -", js),
		pyDoc("bun run -", js),
		pyDoc(".venv/bin/python", w),
		pyDoc("\"$PY\"", w),
		"PY=python3; " + pyDoc("$PY -u", w),
		"\"$PY\" -c \"" + w + "\"",
		"perl -Mstrict -e \"my $x=1;\nopen(F,'>','.claude/settings.json')\"",
		"ruby -rjson -e \"a=1\nFile.write('.claude/settings.json','')\"",
	}
	for _, cmd := range asked {
		if d := guardCmd(cmd); !d.Ask {
			t.Errorf("%q: got %s", cmd, d.Kind())
		}
	}
	quiet := []string{
		pyDoc("python3 gen.py", w),
		pyDoc("python3 -u gen.py", w),
		pyDoc("python3 -m tool", w),
		pyDoc("\"$EDITOR_CMD\"", "see .claude/settings.json"),
	}
	for _, cmd := range quiet {
		if d := guardCmd(cmd); d.Ask || d.Exit != 0 {
			t.Errorf("%q: got %s %s", cmd, d.Kind(), d.Msg)
		}
	}
}

func TestScriptWriteTargets(t *testing.T) {
	const sj = "'/w/.claude/settings.json'"
	quiet := []string{
		"d=open(" + sj + ").read()\nopen('/tmp/report.txt','w').write(d)",
		"import os\nd=open(" + sj + ").read()\nos.remove('/tmp/a')",
		"# see '.claude/settings.json'\nimport sys\nopen(sys.argv[1],'w').write('x')",
		"d=open(" + sj + ").read()\nout='/tmp/o'\nwith open(out,'w') as f:\n    json.dump(d,f)",
		"open('.gitignore','a').write('.claude/settings.local.json\\n')",
		"open('a_test.go','a').write('''\n{\"python3\", \"/w/.claude/settings.json\"},\n''')",
		"rows=open(" + sj + ").readlines()\ncsv.writer(open('/tmp/o.csv','w')).writerows(rows)",
		"from pathlib import Path\nd=Path(" + sj + ").read_text()\nPath('/tmp/o').write_text(d)",
		"p='docs.md'\ns=open(p).read()\nopen(p,'w').write(s.replace('.claude/settings.local.json','y'))",
	}
	for _, s := range quiet {
		if d := guardCmd(pyDoc("python3", s)); d.Ask || d.Exit != 0 {
			t.Errorf("%q: got %s %s", s, d.Kind(), d.Msg)
		}
	}
	asked := []string{
		"p=" + sj + "\nopen(p,'w')",
		"p='/tmp/a'\np=" + sj + "\nopen(p,'w')",
		"p='/tmp/a'\np=sys.argv[1] if x else " + sj + "\nopen(p,'w')",
		"def w(p):\n    open(p,'w')\nw(" + sj + ")",
		"p='/tmp/a'\ndef w(p):\n    open(p,'w')\nw(" + sj + ")",
		"for p in [" + sj + "]:\n    open(p,'w')",
		"p, q = " + sj + ", 1\nopen(p,'w')",
		"import os\nos.chdir('/w/.claude')\nopen('settings.json','w')",
		"import os\nos.replace('/tmp/a', " + sj + ")",
		"import os\nos.rename(" + sj + ", '/tmp/a')",
		"from pathlib import Path\np=Path(" + sj + ")\np.unlink()",
		"from pathlib import Path\nPath('/tmp/a').rename(" + sj + ")",
		"open('/tmp/a','w')\np=" + sj + "\nf=os.fdopen(os.open(p,os.O_WRONLY),'wb')",
		"m='w'\np=" + sj + "\nopen(p,m).write('{}')",
		"p=" + sj + "\nopen('/tmp/a','w')\nopen(p,\n     'w')",
		"open('/tmp/a','w')\np=" + sj + "\nx.get(p).write('a')",
		"p='/tmp/a'\np+=" + sj + "\nopen(p,'w')",
		"p='/tmp/a'\nwith x(" + sj + ") as p:\n    open(p,'w')",
	}
	for _, s := range asked {
		if d := guardCmd(pyDoc("python3", s)); !d.Ask {
			t.Errorf("%q: got %s", s, d.Kind())
		}
	}
}

func TestPluginRegistryAndSkillRoot(t *testing.T) {
	home := pluginHome(t)
	for _, p := range []string{".claude/plugins/installed_plugins.json", ".claude/plugins/known_marketplaces.json"} {
		if _, out := runToolHookOut(t, home, "Write", map[string]any{"file_path": filepath.Join(home, p)}); !strings.Contains(out, `"ask"`) {
			t.Errorf("%s: %s", p, out)
		}
		if d := pluginCmd(home, "/work", "echo '{}' > ~/"+p); !d.Ask {
			t.Errorf("%s: %s", p, d.Kind())
		}
		if d := pluginCmd(home, "/work", "jq . ~/"+p); d.Ask {
			t.Errorf("read %s: %s", p, d.Kind())
		}
	}
	skill := "/w/.claude/skills/x"
	if d := pluginCmd(home, skill, "echo x > hooks/hooks.json"); !d.Ask {
		t.Errorf("skill root: %s", d.Kind())
	}
	for _, cmd := range []string{"echo x > notes.md", "ls > /dev/null", "go test ./... > /tmp/o"} {
		if d := pluginCmd(home, skill, cmd); d.Ask {
			t.Errorf("%q: %s", cmd, d.Kind())
		}
	}
}

func TestScriptWriteTargetsEdges(t *testing.T) {
	const sj = "'/w/.claude/settings.json'"
	for _, s := range []string{
		pyDoc("python3", "p='/tmp/a'\np: str = "+sj+"\nopen(p,'w')"),
		pyDoc("node", "let p='/tmp/a';\n[p] = ["+sj+"];\nrequire('fs').writeFileSync(p,'')"),
		pyDoc("node", "var p='/tmp/a';\n({p} = {p: "+sj+"});\nrequire('fs').writeFileSync(p,'')"),
	} {
		if d := guardCmd(s); !d.Ask {
			t.Errorf("%q: got %s", s, d.Kind())
		}
	}
	quiet := pyDoc("node", "const s=require('fs').readFileSync("+sj+",'utf8');\nrequire('fs').writeFileSync('/tmp/o', s)")
	if d := guardCmd(quiet); d.Ask {
		t.Errorf("%q: got %s", quiet, d.Kind())
	}
}

func TestScriptWritesStaysFast(t *testing.T) {
	for name, body := range map[string]string{
		"many writes":      strings.Repeat("p='/tmp/a'\nopen(p,'w')\n", 20000),
		"unclosed calls":   strings.Repeat("open(x, 'w'\n", 20000),
		"self assignments": strings.Repeat("s=s.replace(s,s)\n", 300) + "open(s,'w')\n",
	} {
		start := time.Now()
		guardCmd(pyDoc("python3", body+"# .claude/settings.json pii-columns"))
		if d := time.Since(start); d > 30*time.Second { // quadratic reading took minutes
			t.Errorf("%s: %s", name, d)
		}
	}
}

func TestScriptWriteTargetsNeighbours(t *testing.T) {
	const sj = "'/w/.claude/settings.json'"
	for _, s := range []string{
		"open('/tmp/a','w')\nimport subprocess\nsubprocess.run(['tee', " + sj + "])",
		"open('/tmp/a','w')\nfrom pathlib import Path\nPath('/tmp/a').replace(" + sj + ")",
		"import shutil\nshutil.copy('/tmp/a', " + sj + ")",
		"import shutil\nshutil.move(" + sj + ", '/tmp/a')",
	} {
		if d := guardCmd(pyDoc("python3", s)); !d.Ask {
			t.Errorf("%q: got %s", s, d.Kind())
		}
	}
	for _, s := range []string{
		"import shutil\nshutil.copy(" + sj + ", '/tmp/backup.json')",
		"import json\nd=json.load(open(" + sj + "))\ne=d.copy()\njson.dump(e, open('/tmp/o','w'))",
		"d=open(" + sj + ").read()\nopen('/tmp/o','w').write(d.replace('a','b'))",
	} {
		if d := guardCmd(pyDoc("python3", s)); d.Ask {
			t.Errorf("%q: got %s", s, d.Kind())
		}
	}
}
