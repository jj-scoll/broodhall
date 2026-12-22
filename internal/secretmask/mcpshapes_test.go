package secretmask

import (
	"encoding/json"
	"strings"
	"testing"
)

// Shapes found readable in `cat .mcp.json` output. Values are split so scanners pass this file.
func TestMaskMCPHeaderAndFlagShapes(t *testing.T) {
	m := New([]byte("k"))
	v := "qZ7mN2pL" + "9xR4tW8vK1bD"
	letters := "qZmNpLxR" + "tWvKbDhJsYfG"
	for name, tc := range map[string]struct{ in, secret, keep string }{
		"bearer in a header":         {`{"headers":{"Authorization":"Bearer ` + letters + `"}}`, letters, `"Bearer [`},
		"bearer in an args string":   {`{"args":["--header","Authorization: Bearer ` + letters + `"],"command":"npx"}`, letters, `"command":"npx"`},
		"token, two items":           {`{"args":["--token","` + v + `"],"command":"npx"}`, v, `"command":"npx"`},
		"token, one string":          {`{"args":["--token ` + v + `"],"command":"npx"}`, v, `"],"command":"npx"`},
		"number-like JSON sibling":   {`{"x": 1, "password": "" , "api_key": ` + v + `, "y": 2}`, v, `, "y": 2}`},
		"tag then more text":         {`{"password": [secret:abc123], "token": ` + v + `}`, v, `[secret:abc123], "token": [`},
		"token on a command line":    {"server --token " + v + " --port 8080", v, " --port 8080"},
		"cookie header":              {`{"headers":{"Cookie":"session=` + v + `; theme=dark"},"command":"npx"}`, v, `; theme=dark"},"command":"npx"`},
		"cookie line":                {"Cookie: session=" + v, v, "Cookie: session=["},
		"PAT key":                    {`{"env":{"GITHUB_PAT":"` + v + `"},"command":"npx"}`, v, `"command":"npx"`},
		"bot key":                    {`{"env":{"SLACK_BOT":"` + v + `"}}`, v, `"SLACK_BOT":"[`},
		"query key, one-line JSON":   {`{"url":"https://h.example/mcp?api_key=` + v + `","command":"npx","args":["a"]}`, v, `","command":"npx","args":["a"]}`},
		"query key, more parameters": {"https://h.example/mcp?api_key=" + v + "&region=eu", v, "&region=eu"},
		"flag inside a string":       {`{"args":["run --api-key=` + v + `"],"command":"npx"}`, v, `"],"command":"npx"}`},
		"flag, then another":         {"server --api-key=" + v + " --port=8080", v, " --port=8080"},
		"escaped quote after":        {`{"a":"sh -c \"x --api-key=` + v + `\"","command":"npx"}`, v, `\"","command":"npx"}`},
	} {
		for mode, mask := range map[string]func(string) string{"Mask": m.Mask, "MaskNarrow": m.MaskNarrow} {
			got := mask(tc.in)
			if strings.Contains(got, tc.secret) || !strings.Contains(got, tc.keep) {
				t.Errorf("%s, %s: %q (want the value gone and %q kept)", name, mode, got, tc.keep)
			}
			if json.Valid([]byte(tc.in)) && !json.Valid([]byte(got)) {
				t.Errorf("%s, %s: no longer JSON: %q", name, mode, got)
			}
			if again := mask(got); again != got {
				t.Errorf("%s, %s: second pass changed %q to %q", name, mode, got, again)
			}
		}
	}
}

func TestMaskOrdinaryJSONAndCommandLines(t *testing.T) {
	m := New([]byte("k"))
	commit := "30471faefa796cec688144b5d754565980bc1113"
	for _, s := range []string{
		`{"mcpServers":{"files":{"command":"npx","args":["-y","@scope/server-files@2.1.0","/home/u/src"],"env":{"LOG_LEVEL":"debug"}}}}`,
		`{"url":"https://h.example/search?q=token+bucket&page=2","max_tokens":4000}`,
		"https://h.example/v1?max_tokens=4000&page=2",
		"git log --oneline -5 " + commit,
		"go test ./... -run TestToken -count=1 -timeout 10m",
		"pass --token to the client, or --token <value>",
		"server --token $TOKEN --token-file /run/secrets/t1 --token-limit 4000 --password-stdin",
		"Cookie: none\nSet-Cookie: theme=dark; Path=/; Domain=example.com",
		"Set the cookie: a small file the browser keeps.",
		"make test PAT=Test.*Login2 FILE_PAT=*_test.go",
		"CHAT_BOT=enabled robot: r2d2",
		"https://github.com/o/r/commit/" + commit,
	} {
		for mode, mask := range map[string]func(string) string{"Mask": m.Mask, "MaskNarrow": m.MaskNarrow} {
			if got := mask(s); got != s {
				t.Errorf("%s changed %q to %q", mode, s, got)
			}
		}
	}
}
