package main

import (
	"strings"
	"testing"
)

func TestScriptWritesAsk(t *testing.T) {
	asked := []string{
		`python3 -c "d=1; open('/w/.claude/settings.json','w').write('{}')"`,
		"python3 <<'EOF'\nimport json,os\np=os.path.expanduser('~/.claude/settings.json')\nd=json.load(open(p))\nd['permissions']['allow']+=['Bash']\njson.dump(d,open(p,'w'))\nEOF",
		"python3 - <<'EOF'\nfrom pathlib import Path\np = Path.home() / '.claude' / 'settings.json'\np.write_text('{}')\nEOF",
		"node -e \"\nconst p = process.env.HOME + '/.claude/settings.json';\nrequire('fs').writeFileSync(p, '{}')\n\"",
		"ruby <<'EOF'\np = File.expand_path('~/.claude/settings.local.json')\nFile.write(p, '{}')\nEOF",
		"cat <<'EOF' | python3\np='.claude/settings.json'\nopen(p, 'w').write('{}')\nEOF",
		"uv run python3 <<'EOF'\np='.claude/settings.json'\nopen(p, mode='w')\nEOF",
		"node -e \"require('fs').writeFileSync(`${process.env.HOME}/.claude/settings.json`, '{}')\"",
		"bash -c \"python3 <<'EOF'\np='.claude/settings.json'\nopen(p, 'w')\nEOF\"",
	}
	for _, cmd := range asked {
		t.Run(cmd, func(t *testing.T) {
			if d := guardCmd(cmd); !d.Ask || !strings.HasPrefix(d.Rule, "settings:") {
				t.Errorf("got %s", d.Kind())
			}
		})
	}
	quiet := []string{
		// a script that edits other text which only mentions the file
		"python3 <<'EOF'\np='README.md'\ns=open(p).read().replace('old', 'Edit `~/.claude/settings.json` or \".claude/settings.json by hand\" first.')\nopen(p,'w').write(s)\nEOF",
		"python3 <<'EOF'\nimport json,os,sys\nd=json.load(open(os.path.expanduser('~/.claude/settings.json')))\nprint(json.dumps(d.get('hooks'), indent=2))\nsys.stdout.write(d.get('a', 'w'))\nEOF",
		"python3 -c \"import json; d=json.load(open('.claude/settings.json')); print(d['env'].keys())\"",
		"node -e \"\nconst s=require('fs').readFileSync('.claude/settings.json','utf8');\nprocess.stdout.write(s.replace(/x/g,'y'))\n\"",
		"jq . ~/.claude/settings.json",
		"cat ~/.claude/settings.json | python3 -m json.tool",
		"python3 <<'EOF'\nopen('/tmp/notes.json','w').write('{}')\nEOF",
		"git commit -F - <<'EOF'\nexplain open(p,'w') on .claude/settings.json\nEOF",
		"cat > /tmp/doc.md <<'EOF'\njson.dump(d, open('~/.claude/settings.json','w'))\nEOF",
	}
	for _, cmd := range quiet {
		t.Run(cmd, func(t *testing.T) {
			if d := guardCmd(cmd); d.Ask || d.Exit != 0 {
				t.Errorf("got %s %s", d.Kind(), d.Msg)
			}
		})
	}
}

func TestScriptWritesPIIRulesBlock(t *testing.T) {
	blocked := []string{
		"python3 <<'EOF'\np='/nohome/user/.config/guardrails/pii-columns.json'\nopen(p,'w').write('{}')\nEOF",
		"python3 - <<'EOF'\nimport os\np=os.path.join(os.path.expanduser('~'),'.config','guardrails','pii-columns.json')\nopen(p,'w')\nEOF",
	}
	for _, cmd := range blocked {
		if d := guardCmd(cmd); d.Exit != 2 || !strings.HasPrefix(d.Rule, "pii-rules:") {
			t.Errorf("%q: got %s", cmd, d.Kind())
		}
	}
	if d := guardCmd("python3 <<'EOF'\nimport json\nprint(json.load(open('/nohome/user/.config/guardrails/pii-columns.json')))\nEOF"); d.Exit != 0 || d.Ask {
		t.Errorf("read: got %s", d.Kind())
	}
}
